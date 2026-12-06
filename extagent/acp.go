package extagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linanwx/nagobot/logger"
)

// acpProtocolVersion is the ACP major version this client speaks.
const acpProtocolVersion = 1

// cancelGrace is how long a cancelled prompt may take to come back with
// stopReason=cancelled before the process is killed.
const cancelGrace = 30 * time.Second

// ACPOptions configures one ACP agent session.
type ACPOptions struct {
	Name    string // executor name, for logs
	Command string
	Args    []string
	Env     map[string]string
	// Cwd is the agent session's working directory (absolute).
	Cwd string
	// ResumeSessionID, when set, is restored with session/load if the agent
	// supports it. On failure a fresh session is created and Resumed() is false.
	ResumeSessionID string
	// Model is selected after the session opens, if the agent offers model
	// selection. Empty keeps the agent's default.
	Model string
	// ReadRoots are directories the agent may read through fs/read_text_file
	// (in addition to WriteRoots).
	ReadRoots []string
	// WriteRoots are directories the agent may write through
	// fs/write_text_file and edit/delete/move tool permissions.
	WriteRoots []string
}

// ACPConn is a Conn over the Agent Client Protocol: newline-delimited
// JSON-RPC 2.0 on the agent process's stdin/stdout.
type ACPConn struct {
	opts ACPOptions
	peer *rpcPeer

	handlerMu sync.Mutex
	handler   Handler
	textBuf   strings.Builder

	sessionID string
	resumed   bool
	loadable  bool

	// steerMu guards the steering state of the prompt in flight.
	steerMu   sync.Mutex
	prompting bool
	steers    []string // input waiting for the cancelled step to stop
}

// DialACP starts the agent process, initializes the protocol, and opens (or
// resumes) a session.
func DialACP(ctx context.Context, opts ACPOptions) (*ACPConn, error) {
	if !filepath.IsAbs(opts.Cwd) {
		return nil, fmt.Errorf("acp %s: cwd %q is not absolute", opts.Name, opts.Cwd)
	}
	c := &ACPConn{opts: opts}
	peer, err := startPeer("acp "+opts.Name, opts.Command, opts.Args, opts.Env, opts.Cwd, false, c.handleRequest, c.handleNotification)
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

func (c *ACPConn) handshake(ctx context.Context) error {
	var init struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			LoadSession bool `json:"loadSession"`
		} `json:"agentCapabilities"`
	}
	err := c.peer.call(ctx, "initialize", map[string]any{
		"protocolVersion": acpProtocolVersion,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": true, "writeTextFile": true},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "nagobot", "version": "1"},
	}, &init)
	if err != nil {
		return fmt.Errorf("acp %s: initialize: %w", c.opts.Name, err)
	}
	c.loadable = init.AgentCapabilities.LoadSession

	if id := c.opts.ResumeSessionID; id != "" && c.loadable {
		// session/load replays the conversation as session/update
		// notifications. No handler is installed yet, so the replay is
		// discarded: the thread already has the history on disk.
		err := c.peer.call(ctx, "session/load", map[string]any{
			"sessionId":  id,
			"cwd":        c.opts.Cwd,
			"mcpServers": []any{},
		}, nil)
		if err == nil {
			c.sessionID, c.resumed = id, true
		} else {
			logger.Warn("acp session/load failed, starting a fresh session", "executor", c.opts.Name, "sessionId", id, "err", err)
		}
	}
	if c.sessionID == "" {
		var ns struct {
			SessionID string `json:"sessionId"`
		}
		if err := c.peer.call(ctx, "session/new", map[string]any{
			"cwd":        c.opts.Cwd,
			"mcpServers": []any{},
		}, &ns); err != nil {
			return fmt.Errorf("acp %s: session/new: %w", c.opts.Name, err)
		}
		if ns.SessionID == "" {
			return fmt.Errorf("acp %s: session/new returned no sessionId", c.opts.Name)
		}
		c.sessionID = ns.SessionID
	}
	if m := c.opts.Model; m != "" {
		if err := c.peer.call(ctx, "session/set_model", map[string]any{"sessionId": c.sessionID, "modelId": m}, nil); err != nil {
			return fmt.Errorf("acp %s: select model %q: %w", c.opts.Name, m, err)
		}
	}
	return nil
}

// SessionID implements Conn.
func (c *ACPConn) SessionID() string { return c.sessionID }

// Resumed implements Conn.
func (c *ACPConn) Resumed() bool { return c.resumed }

// Alive implements Conn.
func (c *ACPConn) Alive() bool { return c.peer.alive() }

// Prompt implements Conn.
func (c *ACPConn) Prompt(ctx context.Context, text string, h Handler) (Result, error) {
	c.handlerMu.Lock()
	c.handler = h
	c.textBuf.Reset()
	c.handlerMu.Unlock()
	c.steerMu.Lock()
	c.prompting, c.steers = true, nil
	c.steerMu.Unlock()
	defer func() {
		c.handlerMu.Lock()
		c.handler = nil
		c.handlerMu.Unlock()
		c.steerMu.Lock()
		c.prompting, c.steers = false, nil
		c.steerMu.Unlock()
	}()

	var total Usage
	for {
		res, err := c.promptOnce(ctx, text)
		total = addUsage(total, res.Usage)
		res.Usage = total
		if err != nil || ctx.Err() != nil {
			return res, err
		}
		// Input steered in during this step (we cancelled it for that, or it
		// arrived as the step ended) continues the same session as the next
		// prompt: the agent keeps its history, so nothing is redone. Closing
		// the window under the lock makes a later Steer fail instead of
		// being lost.
		c.steerMu.Lock()
		next := strings.Join(c.steers, "\n\n")
		c.steers = nil
		if next == "" {
			c.prompting = false
		}
		c.steerMu.Unlock()
		if next == "" {
			return res, nil
		}
		c.emit(Event{Kind: EventText, Text: "\n\n"})
		text = next
	}
}

// Steer implements Steerer. ACP has no way to add input to a running prompt,
// so the current step is cancelled (agy stops in ~10ms) and the input is
// sent as the next prompt of the same session.
func (c *ACPConn) Steer(_ context.Context, text string) error {
	c.steerMu.Lock()
	defer c.steerMu.Unlock()
	if !c.prompting {
		return ErrNoActiveTurn
	}
	c.steers = append(c.steers, text)
	if len(c.steers) == 1 {
		return c.peer.notify("session/cancel", map[string]any{"sessionId": c.sessionID})
	}
	return nil
}

func addUsage(a, b Usage) Usage {
	return Usage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CachedReadTokens: a.CachedReadTokens + b.CachedReadTokens,
		ThoughtTokens:    a.ThoughtTokens + b.ThoughtTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
	}
}

func (c *ACPConn) promptOnce(ctx context.Context, text string) (Result, error) {
	id, ch := c.peer.send("session/prompt", map[string]any{
		"sessionId": c.sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	})
	var resp rpcResponse
	select {
	case resp = <-ch:
	case <-c.peer.done:
		return Result{}, c.peer.deadErr()
	case <-ctx.Done():
		_ = c.peer.notify("session/cancel", map[string]any{"sessionId": c.sessionID})
		select {
		case resp = <-ch:
		case <-c.peer.done:
			return Result{}, c.peer.deadErr()
		case <-time.After(cancelGrace):
			c.peer.dropPending(id)
			_ = c.Close()
			return Result{StopReason: "cancelled", Text: c.collected()}, fmt.Errorf("acp %s: agent ignored cancel for %s; process killed", c.opts.Name, cancelGrace)
		}
	}
	if resp.err != nil {
		return Result{Text: c.collected()}, resp.err
	}
	var out struct {
		StopReason string `json:"stopReason"`
		Usage      Usage  `json:"usage"`
	}
	_ = json.Unmarshal(resp.result, &out)
	return Result{StopReason: out.StopReason, Text: c.collected(), Usage: out.Usage}, nil
}

func (c *ACPConn) collected() string {
	c.handlerMu.Lock()
	defer c.handlerMu.Unlock()
	return c.textBuf.String()
}

// Close implements Conn.
func (c *ACPConn) Close() error {
	c.peer.close()
	return nil
}

// ---- agent → client ----

func (c *ACPConn) emit(e Event) {
	c.handlerMu.Lock()
	h := c.handler
	if e.Kind == EventText {
		c.textBuf.WriteString(e.Text)
	}
	c.handlerMu.Unlock()
	if h != nil {
		h(e)
	}
}

func (c *ACPConn) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var p struct {
		Update json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}
	if e, ok := parseSessionUpdate(p.Update); ok {
		c.emit(e)
	}
}

// parseSessionUpdate maps one ACP session/update payload to an Event.
func parseSessionUpdate(raw json.RawMessage) (Event, bool) {
	var u struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Content       json.RawMessage `json:"content"`
		ToolCallID    string          `json:"toolCallId"`
		Title         string          `json:"title"`
		Kind          string          `json:"kind"`
		Status        string          `json:"status"`
		RawInput      json.RawMessage `json:"rawInput"`
		RawOutput     json.RawMessage `json:"rawOutput"`
		Entries       []PlanEntry     `json:"entries"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return Event{}, false
	}
	switch u.SessionUpdate {
	case "agent_message_chunk":
		return Event{Kind: EventText, Text: contentText(u.Content)}, true
	case "agent_thought_chunk":
		return Event{Kind: EventThought, Text: contentText(u.Content)}, true
	case "tool_call":
		return Event{Kind: EventToolCall, ToolCallID: u.ToolCallID, Title: u.Title, ToolKind: u.Kind,
			Status: u.Status, Input: rawString(u.RawInput), Output: toolContentText(u.Content)}, true
	case "tool_call_update":
		out := toolContentText(u.Content)
		if out == "" {
			out = rawString(u.RawOutput)
		}
		return Event{Kind: EventToolUpdate, ToolCallID: u.ToolCallID, Title: u.Title, ToolKind: u.Kind,
			Status: u.Status, Input: rawString(u.RawInput), Output: out}, true
	case "plan":
		return Event{Kind: EventPlan, Plan: u.Entries}, true
	}
	return Event{}, false
}

// contentText extracts text from a single ContentBlock.
func contentText(raw json.RawMessage) string {
	var b struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &b) == nil && b.Type == "text" {
		return b.Text
	}
	return ""
}

// toolContentText extracts text from a tool call's content array
// ([{type:"content", content:{type:"text",text}} | {type:"diff",path,...}]).
func toolContentText(raw json.RawMessage) string {
	var items []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
		Path    string          `json:"path"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	var parts []string
	for _, it := range items {
		switch it.Type {
		case "content":
			if s := contentText(it.Content); s != "" {
				parts = append(parts, s)
			}
		case "diff":
			parts = append(parts, "diff: "+it.Path)
		}
	}
	return strings.Join(parts, "\n")
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func (c *ACPConn) handleRequest(method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "session/request_permission":
		return c.decidePermission(params), nil
	case "fs/read_text_file":
		var p struct {
			Path  string `json:"path"`
			Line  int    `json:"line"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(params, &p)
		if !c.readable(p.Path) {
			return nil, &rpcError{Code: -32000, Message: "nagobot: read outside allowed directories: " + p.Path}
		}
		data, err := os.ReadFile(p.Path)
		if err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return map[string]any{"content": sliceLines(string(data), p.Line, p.Limit)}, nil
	case "fs/write_text_file":
		var p struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(params, &p)
		if !c.writable(p.Path) {
			return nil, &rpcError{Code: -32000, Message: "nagobot: write outside allowed directories: " + p.Path}
		}
		if err := os.MkdirAll(filepath.Dir(p.Path), 0o755); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		if err := os.WriteFile(p.Path, []byte(p.Content), 0o644); err != nil {
			return nil, &rpcError{Code: -32000, Message: err.Error()}
		}
		return nil, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not supported by nagobot: " + method}
}

// decidePermission answers session/request_permission. The agent runs
// unattended, so nobody can be asked: reads, searches and commands are
// allowed (the working directory was already restricted to allowedDirs at
// dispatch), while edits, deletes and moves are allowed only when every
// location they name is under a write root.
func (c *ACPConn) decidePermission(params json.RawMessage) map[string]any {
	var p struct {
		ToolCall struct {
			Kind      string `json:"kind"`
			Title     string `json:"title"`
			Locations []struct {
				Path string `json:"path"`
			} `json:"locations"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(params, &p)
	allow := true
	switch p.ToolCall.Kind {
	case "edit", "delete", "move":
		for _, l := range p.ToolCall.Locations {
			if !c.writable(l.Path) {
				allow = false
			}
		}
	}
	pick := func(kinds ...string) string {
		for _, k := range kinds {
			for _, o := range p.Options {
				if o.Kind == k {
					return o.OptionID
				}
			}
		}
		return ""
	}
	var id string
	if allow {
		id = pick("allow_once", "allow_always")
	} else {
		id = pick("reject_once", "reject_always")
		logger.Info("acp permission rejected", "executor", c.opts.Name, "tool", p.ToolCall.Title, "kind", p.ToolCall.Kind)
	}
	if id == "" {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	}
	return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": id}}
}

func (c *ACPConn) readable(path string) bool {
	return c.writable(path) || underAny(path, c.opts.ReadRoots)
}

func (c *ACPConn) writable(path string) bool {
	return underAny(path, c.opts.WriteRoots)
}

func underAny(path string, roots []string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	p := filepath.Clean(path)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	} else if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		p = filepath.Join(r, filepath.Base(p))
	}
	for _, root := range roots {
		root = filepath.Clean(root)
		if r, err := filepath.EvalSymlinks(root); err == nil {
			root = r
		}
		if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// sliceLines applies ACP's 1-based line / limit window.
func sliceLines(s string, line, limit int) string {
	if line <= 0 && limit <= 0 {
		return s
	}
	lines := strings.SplitAfter(s, "\n")
	start := 0
	if line > 0 {
		start = line - 1
	}
	if start >= len(lines) {
		return ""
	}
	end := len(lines)
	if limit > 0 && start+limit < end {
		end = start + limit
	}
	return strings.Join(lines[start:end], "")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ErrBusy is returned when the executor's concurrency limit is reached.
var ErrBusy = errors.New("external executor concurrency limit reached")
