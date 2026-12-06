// Package extagent drives external coding agents (Antigravity, Claude Code,
// Codex, any ACP agent) as subagent executors. It knows nothing about threads
// or sessions: a Conn takes a prompt and reports what the agent does through
// Events, and the thread package maps those onto its own progress metrics,
// web stream and session file.
package extagent

import (
	"context"
	"errors"
)

// EventKind classifies an Event.
type EventKind string

const (
	EventText       EventKind = "text"        // agent message chunk (Text is the delta)
	EventThought    EventKind = "thought"     // agent reasoning chunk (Text is the delta)
	EventToolCall   EventKind = "tool_call"   // a tool call started
	EventToolUpdate EventKind = "tool_update" // a tool call changed status / produced output
	EventPlan       EventKind = "plan"        // the agent's plan was (re)published
	EventSession    EventKind = "session"     // the agent's session id became known mid-run (Text is the id)
)

// Event is one thing the agent did during a prompt.
type Event struct {
	Kind EventKind
	Text string

	ToolCallID string
	Title      string // human-readable tool title, e.g. "Read hello.txt"
	ToolKind   string // read|edit|delete|move|search|execute|think|fetch|other
	Status     string // pending|in_progress|completed|failed
	Input      string // raw input, JSON, may be truncated by the caller
	Output     string // text output, may be truncated by the caller

	Plan []PlanEntry
}

// PlanEntry is one line of an agent plan.
type PlanEntry struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// Handler receives events. It is called from the connection's reader
// goroutine, in order; it must not block for long.
type Handler func(Event)

// Result is how a prompt ended.
type Result struct {
	// StopReason is the agent's reason: end_turn, max_tokens,
	// max_turn_requests, refusal, cancelled.
	StopReason string
	// Text is every agent message chunk of this prompt, concatenated: the
	// agent's reply.
	Text string
	// Usage is the token usage the agent reported for this prompt, if any.
	Usage Usage
}

// Usage is an agent's per-prompt token report. Zero when the agent sends none.
type Usage struct {
	InputTokens      int `json:"inputTokens"`
	OutputTokens     int `json:"outputTokens"`
	CachedReadTokens int `json:"cachedReadTokens"`
	ThoughtTokens    int `json:"thoughtTokens"`
	TotalTokens      int `json:"totalTokens"`
}

// Conn is a live agent session.
type Conn interface {
	// SessionID is the agent-side session id, persisted so a later process can
	// resume the same conversation.
	SessionID() string
	// Resumed reports whether the session was restored from SessionID rather
	// than created fresh. A fresh session has none of the earlier context.
	Resumed() bool
	// Prompt sends one user turn and blocks until the agent finishes it.
	// Cancelling ctx asks the agent to stop; Prompt then returns with
	// StopReason "cancelled" (or an error if the agent does not comply).
	Prompt(ctx context.Context, text string, h Handler) (Result, error)
	// Alive reports whether the underlying process is still running.
	Alive() bool
	// Close terminates the agent process.
	Close() error
}

// Steerer is implemented by connections that can take more input while a
// prompt is running. Steer returns once the input is handed to the agent;
// the running Prompt call still returns the turn's single Result.
type Steerer interface {
	Steer(ctx context.Context, text string) error
}

// ErrNoActiveTurn is returned by Steer when no prompt is running.
var ErrNoActiveTurn = errors.New("no prompt is running")
