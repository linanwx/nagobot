package extagent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linanwx/nagobot/logger"
)

// CodexOptions configures a Codex session driven through `codex app-server`
// (JSON-RPC over stdio, with the "jsonrpc" field omitted on the wire).
type CodexOptions struct {
	Name    string
	Command string // usually "codex"
	// Args are appended after "app-server" (e.g. ["-c", "model_reasoning_effort=high"]).
	Args []string
	Env  map[string]string
	Cwd  string
	// ResumeSessionID is a Codex thread id, restored with thread/resume.
	ResumeSessionID string
	Model           string
	// WriteRoots bound what a fileChange approval may grant. Codex's own
	// sandbox (workspace-write on Cwd) is the primary boundary; reads are
	// unrestricted under that sandbox, which is what lets the agent read the
	// root session's memory.
	WriteRoots []string
}

// CodexConn is one long-lived `codex app-server` process holding one thread.
type CodexConn struct {
	opts CodexOptions
	peer *rpcPeer

	threadID string
	resumed  bool

	mu   sync.Mutex
	turn *codexTurn // the prompt in flight, nil between prompts
	// lastUsage is the thread's cumulative usage as last reported; a turn's
	// usage is the difference across it.
	lastUsage *codexUsage
}

// codexTurn collects one turn's events. All fields are guarded by
// CodexConn.mu.
type codexTurn struct {
	h          Handler
	id         string
	deltas     strings.Builder
	lastReply  string
	msgCount   int
	usageStart codexUsage
	usageNow   codexUsage
	haveStart  bool // usageStart is known
	done       chan codexTurnEnd
	ended      bool
}

type codexTurnEnd struct {
	status string
	err    string
}

type codexUsage struct {
	TotalTokens           int `json:"totalTokens"`
	InputTokens           int `json:"inputTokens"`
	CachedInputTokens     int `json:"cachedInputTokens"`
	OutputTokens          int `json:"outputTokens"`
	ReasoningOutputTokens int `json:"reasoningOutputTokens"`
}

var _ Conn = (*CodexConn)(nil)

// DialCodex starts `codex app-server`, initializes it, and opens (or
// resumes) a thread.
func DialCodex(ctx context.Context, opts CodexOptions) (*CodexConn, error) {
	if !filepath.IsAbs(opts.Cwd) {
		return nil, fmt.Errorf("codex %s: cwd %q is not absolute", opts.Name, opts.Cwd)
	}
	c := &CodexConn{opts: opts}
	args := append([]string{"app-server"}, opts.Args...)
	peer, err := startPeer("codex "+opts.Name, opts.Command, args, opts.Env, opts.Cwd, true, c.handleRequest, c.handleNotification)
	if err != nil {
		return nil, err
	}
	c.peer = peer
	if err := c.handshake(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *CodexConn) handshake(ctx context.Context) error {
	if err := c.peer.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "nagobot", "title": "nagobot", "version": "1"},
	}, nil); err != nil {
		return fmt.Errorf("codex %s: initialize: %w", c.opts.Name, err)
	}
	if err := c.peer.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("codex %s: initialized: %w", c.opts.Name, err)
	}
	// Unattended: nobody can answer an approval, so none are asked for, and
	// the OS sandbox confines writes to the working directory.
	settings := map[string]any{
		"cwd":            c.opts.Cwd,
		"approvalPolicy": "never",
		"sandbox":        "workspace-write",
	}
	if c.opts.Model != "" {
		settings["model"] = c.opts.Model
	}
	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if id := c.opts.ResumeSessionID; id != "" {
		p := map[string]any{"threadId": id, "excludeTurns": true}
		for k, v := range settings {
			p[k] = v
		}
		if err := c.peer.call(ctx, "thread/resume", p, &resp); err == nil && resp.Thread.ID != "" {
			c.threadID, c.resumed = resp.Thread.ID, true
			return nil
		} else if err != nil {
			logger.Warn("codex thread/resume failed, starting a fresh thread", "executor", c.opts.Name, "threadId", id, "err", err)
		}
	}
	if err := c.peer.call(ctx, "thread/start", settings, &resp); err != nil {
		return fmt.Errorf("codex %s: thread/start: %w", c.opts.Name, err)
	}
	if resp.Thread.ID == "" {
		return fmt.Errorf("codex %s: thread/start returned no thread id", c.opts.Name)
	}
	c.threadID = resp.Thread.ID
	return nil
}

// SessionID implements Conn: the Codex thread id.
func (c *CodexConn) SessionID() string { return c.threadID }

// Resumed implements Conn.
func (c *CodexConn) Resumed() bool { return c.resumed }

// Alive implements Conn.
func (c *CodexConn) Alive() bool { return c.peer.alive() }

// Close implements Conn.
func (c *CodexConn) Close() error {
	c.peer.close()
	return nil
}

// Prompt implements Conn.
func (c *CodexConn) Prompt(ctx context.Context, text string, h Handler) (Result, error) {
	c.mu.Lock()
	if c.turn != nil {
		c.mu.Unlock()
		return Result{}, fmt.Errorf("codex %s: a turn is already running", c.opts.Name)
	}
	t := &codexTurn{h: h, done: make(chan codexTurnEnd, 1)}
	if prev := lastCodexUsage(c); prev != nil {
		t.usageStart, t.usageNow, t.haveStart = *prev, *prev, true
	}
	c.turn = t
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.turn == t {
			c.turn = nil
		}
		c.mu.Unlock()
	}()

	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := c.peer.call(ctx, "turn/start", map[string]any{
		"threadId": c.threadID,
		"input":    []any{map[string]any{"type": "text", "text": text}},
	}, &started); err != nil {
		if ctx.Err() != nil {
			return Result{StopReason: "cancelled"}, nil
		}
		return Result{}, fmt.Errorf("codex %s: turn/start: %w", c.opts.Name, err)
	}
	c.mu.Lock()
	if t.id == "" {
		t.id = started.Turn.ID
	}
	c.mu.Unlock()

	var end codexTurnEnd
	select {
	case end = <-t.done:
	case <-c.peer.done:
		return c.result(t, ""), c.peer.deadErr()
	case <-ctx.Done():
		ictx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := c.peer.call(ictx, "turn/interrupt", map[string]any{"threadId": c.threadID, "turnId": started.Turn.ID}, nil)
		cancel()
		if err != nil {
			logger.Warn("codex turn/interrupt failed", "executor", c.opts.Name, "err", err)
		}
		select {
		case end = <-t.done:
		case <-c.peer.done:
			return c.result(t, "cancelled"), c.peer.deadErr()
		case <-time.After(cancelGrace):
			_ = c.Close()
			return c.result(t, "cancelled"), fmt.Errorf("codex %s: agent ignored interrupt for %s; process killed", c.opts.Name, cancelGrace)
		}
	}
	switch end.status {
	case "completed":
		return c.result(t, "end_turn"), nil
	case "interrupted":
		return c.result(t, "cancelled"), nil
	default:
		msg := end.err
		if msg == "" {
			msg = "turn " + end.status
		}
		return c.result(t, "error"), fmt.Errorf("codex %s: %s", c.opts.Name, msg)
	}
}

// Steer implements Steerer with turn/steer, which adds input to the running
// turn; Codex reads it at its next step without stopping the current one.
func (c *CodexConn) Steer(ctx context.Context, text string) error {
	c.mu.Lock()
	t := c.turn
	id := ""
	if t != nil && !t.ended {
		id = t.id
	}
	c.mu.Unlock()
	if id == "" {
		return ErrNoActiveTurn
	}
	return c.peer.call(ctx, "turn/steer", map[string]any{
		"threadId":       c.threadID,
		"input":          []any{map[string]any{"type": "text", "text": text}},
		"expectedTurnId": id,
	}, nil)
}

// lastCodexUsage returns the cumulative usage the previous turn ended with.
// Called with c.mu held.
func lastCodexUsage(c *CodexConn) *codexUsage {
	if c.lastUsage == nil {
		return nil
	}
	u := *c.lastUsage
	return &u
}

func (c *CodexConn) result(t *codexTurn, stop string) Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	text := t.lastReply
	if text == "" {
		text = t.deltas.String()
	}
	u := codexUsage{
		InputTokens:           t.usageNow.InputTokens - t.usageStart.InputTokens,
		CachedInputTokens:     t.usageNow.CachedInputTokens - t.usageStart.CachedInputTokens,
		OutputTokens:          t.usageNow.OutputTokens - t.usageStart.OutputTokens,
		ReasoningOutputTokens: t.usageNow.ReasoningOutputTokens - t.usageStart.ReasoningOutputTokens,
	}
	now := t.usageNow
	c.lastUsage = &now
	// OpenAI counts cached input inside inputTokens; Usage keeps them apart.
	return Result{StopReason: stop, Text: text, Usage: Usage{
		InputTokens:      u.InputTokens - u.CachedInputTokens,
		CachedReadTokens: u.CachedInputTokens,
		OutputTokens:     u.OutputTokens,
		ThoughtTokens:    u.ReasoningOutputTokens,
		TotalTokens:      u.InputTokens + u.OutputTokens,
	}}
}

// ---- server → client ----

func (c *CodexConn) handleNotification(method string, params json.RawMessage) {
	c.mu.Lock()
	t := c.turn
	if t == nil || t.ended {
		c.mu.Unlock()
		return
	}
	var events []Event
	switch method {
	case "item/agentMessage/delta":
		var p struct {
			Delta string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta != "" {
			t.deltas.WriteString(p.Delta)
			events = append(events, Event{Kind: EventText, Text: p.Delta})
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct {
			Delta string `json:"delta"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Delta != "" {
			events = append(events, Event{Kind: EventThought, Text: p.Delta})
		}
	case "item/started", "item/completed":
		var p struct {
			Item json.RawMessage `json:"item"`
		}
		_ = json.Unmarshal(params, &p)
		events = append(events, c.itemEvents(t, p.Item, method == "item/completed")...)
	case "turn/plan/updated":
		var p struct {
			Plan []struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		}
		_ = json.Unmarshal(params, &p)
		ev := Event{Kind: EventPlan}
		for _, s := range p.Plan {
			ev.Plan = append(ev.Plan, PlanEntry{Content: s.Step, Status: s.Status})
		}
		events = append(events, ev)
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct {
				Total codexUsage `json:"total"`
				Last  codexUsage `json:"last"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(params, &p) == nil {
			if !t.haveStart {
				// First report of this process (a resumed thread's total
				// includes earlier turns): the turn began where this
				// call's own usage starts.
				tot, last := p.TokenUsage.Total, p.TokenUsage.Last
				t.usageStart = codexUsage{
					InputTokens:           tot.InputTokens - last.InputTokens,
					CachedInputTokens:     tot.CachedInputTokens - last.CachedInputTokens,
					OutputTokens:          tot.OutputTokens - last.OutputTokens,
					ReasoningOutputTokens: tot.ReasoningOutputTokens - last.ReasoningOutputTokens,
				}
				t.haveStart = true
			}
			t.usageNow = p.TokenUsage.Total
		}
	case "turn/started":
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && t.id == "" {
			t.id = p.Turn.ID
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && (t.id == "" || p.Turn.ID == "" || p.Turn.ID == t.id) {
			end := codexTurnEnd{status: p.Turn.Status}
			if p.Turn.Error != nil {
				end.err = p.Turn.Error.Message
			}
			t.ended = true
			t.done <- end
		}
	case "error":
		// A turn-level error notification precedes turn/completed(failed);
		// it is logged, and the completion carries the message.
		logger.Warn("codex error notification", "executor", c.opts.Name, "params", truncate(string(params), 300))
	}
	h := t.h
	c.mu.Unlock()
	if h != nil {
		for _, e := range events {
			h(e)
		}
	}
}

// itemEvents maps a ThreadItem lifecycle notification. Called with c.mu held.
func (c *CodexConn) itemEvents(t *codexTurn, raw json.RawMessage, completed bool) []Event {
	var it struct {
		Type             string  `json:"type"`
		ID               string  `json:"id"`
		Text             string  `json:"text"`
		Command          string  `json:"command"`
		Status           string  `json:"status"`
		AggregatedOutput *string `json:"aggregatedOutput"`
		ExitCode         *int    `json:"exitCode"`
		Changes          []struct {
			Path string `json:"path"`
		} `json:"changes"`
		Server    string          `json:"server"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		Query     string          `json:"query"`
		Path      string          `json:"path"`
	}
	if json.Unmarshal(raw, &it) != nil {
		return nil
	}
	ev := Event{ToolCallID: it.ID, Kind: EventToolCall, Status: "in_progress"}
	if completed {
		ev.Kind = EventToolUpdate
		switch it.Status {
		case "failed", "declined":
			ev.Status = "failed"
		default:
			ev.Status = "completed"
		}
	}
	switch it.Type {
	case "agentMessage":
		if !completed {
			// Separate consecutive messages (commentary, then the answer)
			// in the streamed text.
			t.msgCount++
			if t.msgCount > 1 {
				t.deltas.WriteString("\n\n")
				return []Event{{Kind: EventText, Text: "\n\n"}}
			}
			return nil
		}
		if strings.TrimSpace(it.Text) != "" {
			t.lastReply = it.Text
		}
		return nil
	case "commandExecution":
		ev.ToolKind, ev.Title, ev.Input = "execute", it.Command, it.Command
		if it.AggregatedOutput != nil {
			ev.Output = *it.AggregatedOutput
		}
		if completed && it.ExitCode != nil && *it.ExitCode != 0 {
			ev.Status = "failed"
		}
	case "fileChange":
		paths := make([]string, 0, len(it.Changes))
		for _, ch := range it.Changes {
			paths = append(paths, ch.Path)
		}
		ev.ToolKind, ev.Title = "edit", strings.Join(paths, ", ")
	case "mcpToolCall", "dynamicToolCall":
		ev.ToolKind, ev.Title, ev.Input = "other", strings.TrimPrefix(it.Server+"."+it.Tool, "."), rawString(it.Arguments)
	case "webSearch":
		ev.ToolKind, ev.Title = "fetch", "web search "+it.Query
	case "imageView":
		ev.ToolKind, ev.Title = "read", it.Path
	default:
		// userMessage, reasoning, plan, contextCompaction, review markers…
		return nil
	}
	return []Event{ev}
}

func (c *CodexConn) handleRequest(method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "item/commandExecution/requestApproval":
		// approvalPolicy is "never", so this should not arrive; if it does,
		// there is nobody to ask, and the sandbox already decided what runs
		// without approval.
		logger.Info("codex command approval declined", "executor", c.opts.Name)
		return map[string]any{"decision": "decline"}, nil
	case "item/fileChange/requestApproval":
		var p struct {
			GrantRoot string `json:"grantRoot"`
		}
		_ = json.Unmarshal(params, &p)
		if p.GrantRoot == "" || underAny(p.GrantRoot, c.opts.WriteRoots) {
			return map[string]any{"decision": "accept"}, nil
		}
		logger.Info("codex file change approval declined", "executor", c.opts.Name, "grantRoot", p.GrantRoot)
		return map[string]any{"decision": "decline"}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not supported by nagobot: " + method}
}
