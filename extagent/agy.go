package extagent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// AgyOptions configures an Antigravity session driven through the headless
// CLI: `agy -p=<prompt> --output-format stream-json`.
type AgyOptions struct {
	Name    string
	Command string // usually "agy" or ~/.gemini/bin/agy
	// Args are appended after the flags nagobot sets.
	Args []string
	Env  map[string]string
	Cwd  string
	// ResumeSessionID continues that Antigravity conversation (`-r <id>`).
	ResumeSessionID string
	// Model is passed on every run: a resumed run without --model does not
	// say which model it uses.
	Model string
}

// AgyConn runs one `agy -p` process per prompt and continues the same
// conversation with `-r <conversation_id>`. agy persists the conversation
// itself, so nothing stays alive between turns.
//
// Probed on agy 1.x (2026-12-06):
//   - The conversation id is only known from the `init` event; it cannot be
//     chosen up front.
//   - SIGINT stops a run in ~0.3s (exit 1, result status ERROR,
//     finished_reason "interrupted"). Completed tool steps survive it: a
//     resumed run knows what was asked and which steps already ran; only
//     the half-finished model turn is dropped. That is what Steer relies on.
//   - Headless mode cannot answer permission prompts, so writes are denied
//     unless --dangerously-skip-permissions is given. nagobot does not
//     restrict its native subagents either, so it is always given.
//   - `-p` takes the prompt as its value; `agy -p -r <id> ...` treats "-r"
//     as the prompt. The prompt is therefore passed as `-p=<text>`.
type AgyConn struct {
	opts           AgyOptions
	conversationID string
	resumed        bool

	mu        sync.Mutex
	running   *exec.Cmd
	prompting bool
	steers    []string
}

// DialAgy prepares an Antigravity session. Nothing is started until Prompt.
func DialAgy(_ context.Context, opts AgyOptions) (*AgyConn, error) {
	if !filepath.IsAbs(opts.Cwd) {
		return nil, fmt.Errorf("agy %s: cwd %q is not absolute", opts.Name, opts.Cwd)
	}
	if _, err := exec.LookPath(opts.Command); err != nil {
		return nil, fmt.Errorf("agy %s: %s not found: %w", opts.Name, opts.Command, err)
	}
	c := &AgyConn{opts: opts}
	if opts.ResumeSessionID != "" {
		c.conversationID, c.resumed = opts.ResumeSessionID, true
	}
	return c, nil
}

// SessionID implements Conn. Empty until the first run reported its id.
func (c *AgyConn) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conversationID
}

// Resumed implements Conn.
func (c *AgyConn) Resumed() bool { return c.resumed }

// Alive implements Conn. There is no long-lived process.
func (c *AgyConn) Alive() bool { return true }

// Close implements Conn: it stops a running prompt, if any.
func (c *AgyConn) Close() error {
	c.mu.Lock()
	cmd := c.running
	c.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return nil
}

func (c *AgyConn) args(conversationID, text string) []string {
	var a []string
	if conversationID != "" {
		a = append(a, "-r", conversationID)
	}
	a = append(a, "-p="+text,
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	)
	if c.opts.Model != "" {
		a = append(a, "--model", c.opts.Model)
	}
	return append(a, c.opts.Args...)
}

// agyArgMaxBytes is the largest prompt passed inline as `-p=<text>`. Linux
// refuses any single argv string over MAX_ARG_STRLEN (128 KiB) with E2BIG
// ("argument list too long") before agy even starts, and the first prompt of a
// new agent session carries the agent's whole native system prompt. Seen on a
// deployment: every first run of a search child on agy failed in ~2ms.
const agyArgMaxBytes = 100 * 1024

// agyPromptHint is what agy receives in place of a prompt too large for argv.
const agyPromptHint = "The file %s holds your full instructions for this turn. Read the whole file with your file-reading tool before doing anything else, then follow it exactly as if its text had been this message."

// agyPromptArg returns the text to pass as -p. A prompt over agyArgMaxBytes is
// written to a private temp file and agy is told to read it; cleanup removes
// the file once the run is over (agy has read it by then, or the run failed).
// agy-cli has no stdin prompt input to fall back on.
func agyPromptArg(text string) (string, func(), error) {
	if len(text) <= agyArgMaxBytes {
		return text, func() {}, nil
	}
	f, err := os.CreateTemp("", "nagobot-agy-prompt-*.md")
	if err != nil {
		return "", nil, fmt.Errorf("prompt file: %w", err)
	}
	name := f.Name()
	_, werr := f.WriteString(text)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return "", nil, fmt.Errorf("prompt file: %v", errors.Join(werr, cerr))
	}
	return fmt.Sprintf(agyPromptHint, name), func() { _ = os.Remove(name) }, nil
}

// Prompt implements Conn. A Steer during the run interrupts it and the
// correction runs next in the same conversation, all inside this call.
func (c *AgyConn) Prompt(ctx context.Context, text string, h Handler) (Result, error) {
	c.mu.Lock()
	c.prompting, c.steers = true, nil
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.prompting, c.steers = false, nil
		c.mu.Unlock()
	}()

	var total Usage
	for {
		res, interrupted, err := c.runOnce(ctx, text, h)
		total = addUsage(total, res.Usage)
		res.Usage = total
		if ctx.Err() != nil {
			res.StopReason = "cancelled"
			return res, nil
		}
		c.mu.Lock()
		steers := c.steers
		c.steers = nil
		if len(steers) == 0 {
			// Closing the window under the lock: a Steer from now on gets
			// ErrNoActiveTurn and is sent by the caller as the next prompt.
			c.prompting = false
		}
		id := c.conversationID
		c.mu.Unlock()
		if len(steers) == 0 {
			if interrupted {
				return res, fmt.Errorf("agy %s: run was interrupted", c.opts.Name)
			}
			return res, err
		}
		correction := strings.Join(steers, "\n\n")
		if id == "" {
			// Interrupted before agy reported a conversation: nothing to
			// resume, so the original task goes again with the correction.
			text = text + "\n\n" + correction
		} else {
			text = correction
		}
		if h != nil {
			h(Event{Kind: EventText, Text: "\n\n"})
		}
	}
}

// Steer implements Steerer: the running step is interrupted and the text is
// sent as the next prompt of the same conversation.
func (c *AgyConn) Steer(_ context.Context, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.prompting {
		return ErrNoActiveTurn
	}
	c.steers = append(c.steers, text)
	if len(c.steers) == 1 && c.running != nil && c.running.Process != nil {
		_ = c.running.Process.Signal(syscall.SIGINT)
	}
	return nil
}

// runOnce runs one agy process. interrupted reports a run stopped by a
// signal (a steer, or ctx), which is not an error by itself.
func (c *AgyConn) runOnce(ctx context.Context, text string, h Handler) (Result, bool, error) {
	c.mu.Lock()
	id := c.conversationID
	c.mu.Unlock()
	argText, cleanup, err := agyPromptArg(text)
	if err != nil {
		return Result{}, false, fmt.Errorf("agy %s: %w", c.opts.Name, err)
	}
	defer cleanup()
	cmd := exec.Command(c.opts.Command, c.args(id, argText)...)
	cmd.Dir = c.opts.Cwd
	cmd.Env = os.Environ()
	for k, v := range c.opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, false, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{b: &stderr, max: 4096}
	c.mu.Lock()
	if err := cmd.Start(); err != nil {
		c.mu.Unlock()
		return Result{}, false, fmt.Errorf("agy %s: start: %w", c.opts.Name, err)
	}
	c.running = cmd
	// A steer that arrived between two runs interrupts this one at once.
	if len(c.steers) > 0 {
		_ = cmd.Process.Signal(syscall.SIGINT)
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = nil
		c.mu.Unlock()
	}()

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGINT)
			select {
			case <-done:
			case <-time.After(cancelGrace):
				_ = cmd.Process.Kill()
			}
		case <-done:
		}
	}()

	p := &agyParser{h: h, tools: map[int]bool{}, onID: func(id string) {
		c.mu.Lock()
		c.conversationID = id
		c.mu.Unlock()
	}}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		p.line(sc.Bytes())
	}
	waitErr := cmd.Wait()
	close(done)

	if p.conversationID != "" {
		c.mu.Lock()
		c.conversationID = p.conversationID
		c.mu.Unlock()
	}
	res := Result{StopReason: p.stopReason(), Text: p.reply(), Usage: p.usage}
	if p.finished == "interrupted" {
		return res, true, nil
	}
	if !p.sawResult {
		msg := strings.TrimSpace(stderr.String())
		if waitErr != nil {
			msg = firstNonEmpty(msg, waitErr.Error())
		}
		return res, false, fmt.Errorf("agy %s: exited without a result: %s", c.opts.Name, truncate(msg, 500))
	}
	if p.status != "SUCCESS" {
		return res, false, fmt.Errorf("agy %s: %s", c.opts.Name, firstNonEmpty(p.errText, strings.TrimSpace(stderr.String()), strings.ToLower(p.status)))
	}
	if strings.TrimSpace(res.Text) == "" && len(p.denied) > 0 {
		return res, false, fmt.Errorf("agy %s: denied %s (headless mode cannot ask for permission)", c.opts.Name, strings.Join(p.denied, ", "))
	}
	return res, false, nil
}

// agyParser maps agy stream-json lines to Events.
type agyParser struct {
	h              Handler
	conversationID string
	sawResult      bool
	status         string
	finished       string
	errText        string
	response       string
	text           strings.Builder
	usage          Usage
	denied         []string
	tools          map[int]bool // tool steps already announced
	onID           func(id string)
	stepUsage      map[int]agyUsage // last usage reported per step of this run
}

type agyUsage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ThinkingTokens  int `json:"thinking_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	CachedTokens    int `json:"cached_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

func (u agyUsage) usage() Usage {
	cached := u.CacheReadTokens
	if cached == 0 {
		cached = u.CachedTokens
	}
	out := Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CachedReadTokens: cached,
		ThoughtTokens: u.ThinkingTokens, TotalTokens: u.TotalTokens}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.InputTokens + out.OutputTokens
	}
	return out
}

func (p *agyParser) emit(e Event) {
	if e.Kind == EventText {
		p.text.WriteString(e.Text)
	}
	if p.h != nil {
		p.h(e)
	}
}

func (p *agyParser) line(b []byte) {
	if len(b) == 0 || b[0] != '{' {
		return
	}
	var m struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		Step           struct {
			ConversationID string    `json:"conversation_id"`
			StepIndex      int       `json:"step_index"`
			State          string    `json:"state"`
			StepType       string    `json:"step_type"`
			ToolName       string    `json:"tool_name"`
			TextDelta      string    `json:"text_delta"`
			ThinkingDelta  string    `json:"thinking_delta"`
			Usage          *agyUsage `json:"usage"`
			ToolInfo       struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
				Output     json.RawMessage `json:"output"`
				Error      json.RawMessage `json:"error"`
			} `json:"tool_info"`
		} `json:"step_update"`
		Result struct {
			ConversationID string   `json:"conversation_id"`
			Status         string   `json:"status"`
			Response       string   `json:"response"`
			Error          string   `json:"error"`
			FinishedReason string   `json:"finished_reason"`
			Usage          agyUsage `json:"usage"`
			Denied         []struct {
				Action      string `json:"action"`
				DisplayName string `json:"display_name"`
			} `json:"denied_actions"`
		} `json:"result"`
	}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	for _, id := range []string{m.ConversationID, m.Step.ConversationID, m.Result.ConversationID} {
		if id != "" && id != p.conversationID {
			p.conversationID = id
			// Announced at once, not after the run: a restart mid-turn must
			// still be able to resume this conversation.
			if p.onID != nil {
				p.onID(id)
			}
			p.emit(Event{Kind: EventSession, Text: id})
		}
	}
	switch m.Event {
	case "step_update":
		s := m.Step
		if s.Usage != nil {
			if p.stepUsage == nil {
				p.stepUsage = map[int]agyUsage{}
			}
			p.stepUsage[s.StepIndex] = *s.Usage
		}
		switch s.StepType {
		case "agent_response":
			if s.ThinkingDelta != "" {
				p.emit(Event{Kind: EventThought, Text: s.ThinkingDelta})
			}
			if s.TextDelta != "" {
				p.emit(Event{Kind: EventText, Text: s.TextDelta})
			}
		case "tool":
			name := firstNonEmpty(s.ToolName, s.ToolInfo.Name)
			id := strconv.Itoa(s.StepIndex)
			if !p.tools[s.StepIndex] {
				p.tools[s.StepIndex] = true
				p.emit(Event{Kind: EventToolCall, ToolCallID: id, Title: name, ToolKind: agyToolKind(name),
					Status: "in_progress", Input: rawString(s.ToolInfo.Parameters)})
			}
			switch s.State {
			case "DONE":
				p.emit(Event{Kind: EventToolUpdate, ToolCallID: id, Title: name, ToolKind: agyToolKind(name),
					Status: "completed", Output: agyDoneOutput(name, s.ToolInfo.Output)})
			case "ERROR":
				p.emit(Event{Kind: EventToolUpdate, ToolCallID: id, Title: name, ToolKind: agyToolKind(name),
					Status: "failed", Output: firstNonEmpty(agyText(s.ToolInfo.Error), agyText(s.ToolInfo.Output))})
			}
		}
	case "result":
		r := m.Result
		p.sawResult = true
		p.status = r.Status
		p.finished = r.FinishedReason
		p.errText = r.Error
		p.response = r.Response
		p.usage = p.runUsage(r.Usage)
		for _, d := range r.Denied {
			p.denied = append(p.denied, firstNonEmpty(d.Action, d.DisplayName))
		}
	}
}

// runUsage is this run's usage. result.usage is the conversation's running
// total (probed 2026-12-06: a resumed run's result equals the previous result
// plus its own steps, on every field), so a resumed turn would re-count every
// earlier turn. The steps' own usage covers only this run; result.usage is
// used only when no step reported any.
func (p *agyParser) runUsage(result agyUsage) Usage {
	if len(p.stepUsage) == 0 {
		return result.usage()
	}
	var sum agyUsage
	for _, u := range p.stepUsage {
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.ThinkingTokens += u.ThinkingTokens
		sum.CacheReadTokens += u.CacheReadTokens
		sum.CachedTokens += u.CachedTokens
		sum.TotalTokens += u.TotalTokens
	}
	return sum.usage()
}

// reply is the agent's answer: the result's response when agy gives one,
// otherwise every streamed text chunk.
func (p *agyParser) reply() string {
	if strings.TrimSpace(p.response) != "" {
		return p.response
	}
	return p.text.String()
}

func (p *agyParser) stopReason() string {
	switch {
	case !p.sawResult:
		return ""
	case p.finished == "interrupted":
		return "cancelled"
	case p.status == "SUCCESS":
		return "end_turn"
	default:
		return "error"
	}
}

// agyDoneOutput is a finished tool's output. agy's stream-json leaves some
// tools' results out entirely (probed 2026-12-06, agy 1.5.25: search_web DONE
// carries no tool_info.output at all; read_file only "1 lines, 3 bytes"), so an
// empty one is said out loud rather than recorded as a blank result that reads
// as "the tool found nothing".
func agyDoneOutput(name string, raw json.RawMessage) string {
	if out := agyText(raw); out != "" {
		return out
	}
	return "(agy does not report the output of " + firstNonEmpty(name, "this tool") + "; the agent saw it, the stream did not carry it)"
}

// agyText renders a tool output or error, which may be a string or JSON.
func agyText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func agyToolKind(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "read") || strings.Contains(n, "view") || n == "list_dir":
		return "read"
	case strings.Contains(n, "write") || strings.Contains(n, "edit") || strings.Contains(n, "replace"):
		return "edit"
	case strings.Contains(n, "delete") || strings.Contains(n, "remove"):
		return "delete"
	case strings.Contains(n, "grep") || strings.Contains(n, "find") || strings.Contains(n, "search") || strings.Contains(n, "glob"):
		return "search"
	case strings.Contains(n, "command") || strings.Contains(n, "shell") || strings.Contains(n, "bash") || strings.Contains(n, "exec"):
		return "execute"
	case strings.Contains(n, "fetch") || strings.Contains(n, "url") || strings.Contains(n, "browse"):
		return "fetch"
	}
	return "other"
}
