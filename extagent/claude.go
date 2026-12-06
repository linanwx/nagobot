package extagent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/linanwx/nagobot/logger"
)

// ClaudeOptions configures a Claude Code session driven through
// `claude -p --output-format stream-json`.
type ClaudeOptions struct {
	Name    string
	Command string // usually "claude"
	// Args are appended after the flags nagobot sets, so a deployment can
	// add rules (e.g. --allowedTools "Bash(go test:*)") or override a mode.
	Args []string
	Env  map[string]string
	Cwd  string
	// ResumeSessionID continues that Claude Code session if its transcript
	// still exists; otherwise a fresh session is started.
	ResumeSessionID string
	Model           string
	// ReadRoots are directories outside Cwd the agent may read (the root
	// session's memory). Writes stay inside Cwd.
	ReadRoots []string
}

// ClaudeConn runs one `claude -p` process per prompt, resuming the same
// session id each time. Claude Code persists the conversation itself, so
// there is no process to keep alive between turns.
type ClaudeConn struct {
	opts      ClaudeOptions
	sessionID string
	resumed   bool
	started   bool // the session exists on Claude's side (first prompt ran)

	mu      sync.Mutex
	running *exec.Cmd
}

// DialClaude prepares a Claude Code session. Nothing is started until Prompt.
func DialClaude(_ context.Context, opts ClaudeOptions) (*ClaudeConn, error) {
	if !filepath.IsAbs(opts.Cwd) {
		return nil, fmt.Errorf("claude %s: cwd %q is not absolute", opts.Name, opts.Cwd)
	}
	if _, err := exec.LookPath(opts.Command); err != nil {
		return nil, fmt.Errorf("claude %s: %s not found: %w", opts.Name, opts.Command, err)
	}
	c := &ClaudeConn{opts: opts}
	if id := opts.ResumeSessionID; id != "" && claudeTranscriptExists(id, opts.Env) {
		c.sessionID, c.resumed, c.started = id, true, true
	} else {
		if id != "" {
			logger.Warn("claude session transcript not found, starting a fresh session", "executor", opts.Name, "sessionId", id)
		}
		c.sessionID = uuid.NewString()
	}
	return c, nil
}

// claudeTranscriptExists reports whether Claude Code still has the session's
// transcript (~/.claude/projects/<cwd-slug>/<id>.jsonl). Resuming a missing
// one fails the turn, so it is checked up front.
func claudeTranscriptExists(id string, env map[string]string) bool {
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, ".claude")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl"))
	return len(matches) > 0
}

// SessionID implements Conn.
func (c *ClaudeConn) SessionID() string { return c.sessionID }

// Resumed implements Conn.
func (c *ClaudeConn) Resumed() bool { return c.resumed }

// Alive implements Conn. There is no long-lived process.
func (c *ClaudeConn) Alive() bool { return true }

// Close implements Conn: it stops a running prompt, if any.
func (c *ClaudeConn) Close() error {
	c.mu.Lock()
	cmd := c.running
	c.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return nil
}

func (c *ClaudeConn) args() []string {
	a := []string{"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		// Unattended: edits inside the working directory are accepted, and
		// anything that would need a person to approve it is denied.
		"--permission-mode", "acceptEdits",
		"--permission-prompts", "none",
	}
	if c.started {
		a = append(a, "--resume", c.sessionID)
	} else {
		a = append(a, "--session-id", c.sessionID)
	}
	if c.opts.Model != "" {
		a = append(a, "--model", c.opts.Model)
	}
	for _, r := range c.opts.ReadRoots {
		// Absolute paths in permission rules take a leading "//".
		a = append(a, "--allowedTools", "Read(/"+filepath.Clean(r)+"/**)")
	}
	return append(a, c.opts.Args...)
}

// Prompt implements Conn.
func (c *ClaudeConn) Prompt(ctx context.Context, text string, h Handler) (Result, error) {
	cmd := exec.Command(c.opts.Command, c.args()...)
	cmd.Dir = c.opts.Cwd
	cmd.Env = os.Environ()
	for k, v := range c.opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = strings.NewReader(text)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{b: &stderr, max: 4096}
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("claude %s: start: %w", c.opts.Name, err)
	}
	c.mu.Lock()
	c.running = cmd
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = nil
		c.mu.Unlock()
	}()

	// Cancellation: SIGINT lets Claude Code stop the turn and save the
	// transcript; a process that has not exited after the grace is killed.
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

	p := newClaudeParser(h)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		p.line(sc.Bytes())
	}
	waitErr := cmd.Wait()
	close(done)

	if p.sessionID != "" {
		c.sessionID = p.sessionID
	}
	if p.sawInit {
		c.started = true
	}
	res := Result{StopReason: p.stopReason(), Text: p.reply(), Usage: p.usage}
	if ctx.Err() != nil {
		res.StopReason = "cancelled"
		return res, nil
	}
	if p.isError {
		return res, fmt.Errorf("claude %s: %s", c.opts.Name, firstNonEmpty(p.resultText, p.terminal, strings.TrimSpace(stderr.String()), "error"))
	}
	if !p.sawResult {
		msg := strings.TrimSpace(stderr.String())
		if waitErr != nil {
			msg = firstNonEmpty(msg, waitErr.Error())
		}
		return res, fmt.Errorf("claude %s: exited without a result: %s", c.opts.Name, truncate(msg, 500))
	}
	return res, nil
}

// claudeParser maps Claude Code stream-json lines to Events.
type claudeParser struct {
	h          Handler
	sawInit    bool
	sawResult  bool
	sawDeltas  bool
	sessionID  string
	text       strings.Builder
	resultText string
	isError    bool
	subtype    string
	terminal   string
	usage      Usage
	tools      map[string]string // tool_use id → name
}

func newClaudeParser(h Handler) *claudeParser {
	return &claudeParser{h: h, tools: map[string]string{}}
}

func (p *claudeParser) emit(e Event) {
	if e.Kind == EventText {
		p.text.WriteString(e.Text)
	}
	if p.h != nil {
		p.h(e)
	}
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (p *claudeParser) line(b []byte) {
	if len(b) == 0 || b[0] != '{' {
		return
	}
	var m struct {
		Type            string `json:"type"`
		Subtype         string `json:"subtype"`
		SessionID       string `json:"session_id"`
		ParentToolUseID string `json:"parent_tool_use_id"`
		Event           struct {
			Type  string `json:"type"`
			Delta struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Result         string `json:"result"`
		IsError        bool   `json:"is_error"`
		TerminalReason string `json:"terminal_reason"`
		Usage          struct {
			InputTokens          int `json:"input_tokens"`
			OutputTokens         int `json:"output_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
			CacheCreationTokens  int `json:"cache_creation_input_tokens"`
			OutputTokensDetails  struct {
				ThinkingTokens int `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	if m.SessionID != "" {
		p.sessionID = m.SessionID
	}
	// Events from a Task subagent inside Claude Code belong to that
	// subagent, not to the reply.
	if m.ParentToolUseID != "" {
		return
	}
	switch m.Type {
	case "system":
		if m.Subtype == "init" {
			p.sawInit = true
		}
	case "stream_event":
		if m.Event.Type != "content_block_delta" {
			return
		}
		switch m.Event.Delta.Type {
		case "text_delta":
			p.sawDeltas = true
			p.emit(Event{Kind: EventText, Text: m.Event.Delta.Text})
		case "thinking_delta":
			p.sawDeltas = true
			p.emit(Event{Kind: EventThought, Text: m.Event.Delta.Thinking})
		}
	case "assistant":
		var blocks []claudeBlock
		_ = json.Unmarshal(m.Message.Content, &blocks)
		for _, bl := range blocks {
			switch bl.Type {
			case "text":
				if !p.sawDeltas {
					p.emit(Event{Kind: EventText, Text: bl.Text})
				}
			case "thinking":
				if !p.sawDeltas {
					p.emit(Event{Kind: EventThought, Text: bl.Thinking})
				}
			case "tool_use":
				p.tools[bl.ID] = bl.Name
				p.emit(Event{Kind: EventToolCall, ToolCallID: bl.ID, Title: bl.Name, ToolKind: claudeToolKind(bl.Name),
					Status: "in_progress", Input: rawString(bl.Input)})
			}
		}
	case "user":
		var blocks []claudeBlock
		_ = json.Unmarshal(m.Message.Content, &blocks)
		for _, bl := range blocks {
			if bl.Type != "tool_result" {
				continue
			}
			status := "completed"
			if bl.IsError {
				status = "failed"
			}
			name := p.tools[bl.ToolUseID]
			p.emit(Event{Kind: EventToolUpdate, ToolCallID: bl.ToolUseID, Title: name, ToolKind: claudeToolKind(name),
				Status: status, Output: claudeResultText(bl.Content)})
		}
	case "result":
		p.sawResult = true
		p.resultText = m.Result
		p.isError = m.IsError
		p.subtype = m.Subtype
		p.terminal = m.TerminalReason
		p.usage = Usage{
			InputTokens:      m.Usage.InputTokens + m.Usage.CacheCreationTokens,
			OutputTokens:     m.Usage.OutputTokens,
			CachedReadTokens: m.Usage.CacheReadInputTokens,
			ThoughtTokens:    m.Usage.OutputTokensDetails.ThinkingTokens,
		}
		p.usage.TotalTokens = p.usage.InputTokens + p.usage.CachedReadTokens + p.usage.OutputTokens
	}
}

// reply is the agent's answer: the result text when Claude Code gives one
// (its final message), otherwise every streamed text chunk.
func (p *claudeParser) reply() string {
	if p.resultText != "" && !p.isError {
		return p.resultText
	}
	return p.text.String()
}

func (p *claudeParser) stopReason() string {
	switch {
	case !p.sawResult:
		return ""
	case p.subtype == "error_max_turns":
		return "max_turn_requests"
	case p.isError:
		return "error"
	default:
		return "end_turn"
	}
}

func claudeToolKind(name string) string {
	switch name {
	case "Read", "NotebookRead":
		return "read"
	case "Edit", "Write", "NotebookEdit", "MultiEdit":
		return "edit"
	case "Grep", "Glob", "LS", "WebSearch":
		return "search"
	case "Bash", "BashOutput", "KillShell":
		return "execute"
	case "WebFetch":
		return "fetch"
	case "TodoWrite":
		return "think"
	}
	return "other"
}

// claudeResultText flattens a tool_result content (a string or an array of
// content blocks) into text.
func claudeResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []claudeBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

type limitedWriter struct {
	mu  sync.Mutex
	b   *strings.Builder
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := w.max - w.b.Len(); room > 0 {
		if len(p) > room {
			w.b.Write(p[:room])
		} else {
			w.b.Write(p)
		}
	}
	return len(p), nil
}
