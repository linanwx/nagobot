package thread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/extagent"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/prompts"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
	sysmsg "github.com/linanwx/nagobot/thread/msg"
)

// External executors run a subagent's turns in an outside agent (Antigravity,
// Claude Code, Codex) instead of the native Runner. The binding lives in the
// child session's meta.json, written once by the dispatch that creates the
// session; run() consults it before resolving a provider.
//
// What stays the same as a native child: the turn's user message is written
// ahead to session.jsonl, the final reply is persisted as an assistant entry,
// ExecMetrics is fed so the progress scanner reports on it, and the turn end
// notifies the parent through the usual turn-end hook. What differs: the
// agent keeps its own conversation (resumed by session id), so nagobot sends
// only the new message each turn, and nagobot's tools, compression and
// system prompt do not apply.

// boundExecutor returns the session's external executor binding, or ok=false
// for a native session.
func (t *Thread) boundExecutor() (session.Meta, bool) {
	if t.mgr == nil {
		return session.Meta{}, false
	}
	meta := session.ReadMeta(t.mgr.SessionDir(t.sessionKey))
	if meta.Executor == "" || meta.Executor == config.ExecutorNative {
		return meta, false
	}
	return meta, true
}

func (t *Thread) executorsConfig() *config.ExecutorsConfig {
	if fn := t.cfg().ExecutorsFn; fn != nil {
		return fn()
	}
	return nil
}

// externalScratchDir is the default working directory for an external agent
// when dispatch named no cwd: a per-session directory nothing else uses.
func externalScratchDir(sessionDir string) string {
	return filepath.Join(sessionDir, "work")
}

// runExternal runs one turn of a session bound to an external executor.
func (t *Thread) runExternal(ctx context.Context, meta session.Meta, userMessage string, metrics *ExecMetrics, sink SinkSet, wakeSource string, persistMsg func(provider.Message), injectFn func() []provider.Message) (string, provider.Usage, error) {
	ecfg := t.executorsConfig()
	spec, ok := ecfg.Spec(meta.Executor)
	if !ok {
		return "", provider.Usage{}, fmt.Errorf("session is bound to executor %q, which is no longer configured", meta.Executor)
	}
	root, _ := userFacingAncestor(t.sessionKey)
	if !ecfg.RootAllowed(root) {
		return "", provider.Usage{}, fmt.Errorf("executor %q is not allowed for sessions under %s (executors.allowedRoots)", meta.Executor, root)
	}

	sessionDir := t.mgr.SessionDir(t.sessionKey)
	cwd := meta.ExecutorCwd
	if cwd == "" {
		cwd = externalScratchDir(sessionDir)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return "", provider.Usage{}, fmt.Errorf("executor cwd: %w", err)
	}
	rootDir := t.mgr.SessionDir(root)
	// The first prompt names the workspace's context files by path (GLOBAL.md,
	// world/people knowledge, skills), so the agent must be able to read there.
	readRoots := []string{rootDir, sessionDir}
	if ws := t.cfg().Workspace; ws != "" {
		readRoots = append(readRoots, ws)
	}

	model := meta.ExecutorModel
	if model == "" {
		model = spec.Model
	}

	lease, err := t.mgr.extPool.Acquire(ctx, t.sessionKey, ecfg.MaxConcurrentOrDefault(), func(dctx context.Context) (extagent.Conn, error) {
		switch spec.Driver {
		case config.DriverACP:
			return extagent.DialACP(dctx, extagent.ACPOptions{
				Name:            meta.Executor,
				Command:         spec.Command,
				Args:            spec.Args,
				Env:             spec.Env,
				Cwd:             cwd,
				ResumeSessionID: meta.ExecutorSessionID,
				Model:           model,
				ReadRoots:       readRoots,
				WriteRoots:      []string{cwd},
			})
		case config.DriverAgyCLI:
			return extagent.DialAgy(dctx, extagent.AgyOptions{
				Name:            meta.Executor,
				Command:         spec.Command,
				Args:            spec.Args,
				Env:             spec.Env,
				Cwd:             cwd,
				ResumeSessionID: meta.ExecutorSessionID,
				Model:           model,
			})
		case config.DriverClaudeCLI:
			return extagent.DialClaude(dctx, extagent.ClaudeOptions{
				Name:            meta.Executor,
				Command:         spec.Command,
				Args:            spec.Args,
				Env:             spec.Env,
				Cwd:             cwd,
				ResumeSessionID: meta.ExecutorSessionID,
				Model:           model,
				ReadRoots:       readRoots,
			})
		case config.DriverCodexApp:
			return extagent.DialCodex(dctx, extagent.CodexOptions{
				Name:            meta.Executor,
				Command:         spec.Command,
				Args:            spec.Args,
				Env:             spec.Env,
				Cwd:             cwd,
				ResumeSessionID: meta.ExecutorSessionID,
				Model:           model,
				WriteRoots:      []string{cwd},
			})
		}
		return nil, fmt.Errorf("executor %q: unsupported driver %q", meta.Executor, spec.Driver)
	})
	if err != nil {
		return "", provider.Usage{}, fmt.Errorf("start executor %q: %w", meta.Executor, err)
	}
	conn := lease.Conn

	// A new agent-side session knows nothing of the person or of earlier
	// turns, so its first prompt carries the reading list. A resumed one
	// already has it. Some drivers (agy-cli) learn the id only once the
	// first prompt ran, so "no id recorded yet" also means new.
	newAgentSession := meta.ExecutorSessionID == "" || conn.SessionID() != meta.ExecutorSessionID
	if newAgentSession {
		if meta.ExecutorSessionID != "" {
			logger.Warn("external agent session could not be resumed; starting fresh", "key", t.sessionKey, "executor", meta.Executor, "old", meta.ExecutorSessionID, "new", conn.SessionID())
		}
		if id := conn.SessionID(); id != "" {
			session.UpdateMeta(sessionDir, func(m *session.Meta) { m.ExecutorSessionID = id })
		}
	}

	task := userMessage
	if _, body, ok := SplitFrontmatter(userMessage); ok {
		task = strings.TrimSpace(body)
	}
	prompt := task
	if newAgentSession {
		prompt = promptExternalPreamble.Render(prompts.Vars{
			"READ_FIRST":   t.externalReadingList(root, rootDir),
			"INSTRUCTIONS": t.externalInstructions(),
			"SKILL_DIRS":   t.externalSkillDirs(),
			"WORKSPACE":    t.cfg().Workspace,
			"SESSION_KEY":  t.sessionKey,
			"SESSION_DIR":  sessionDir,
			"TASK":         task,
		})
	}

	turnCtx, cancel := context.WithTimeout(ctx, ecfg.TurnTimeoutOrDefault())
	defer cancel()

	if newAgentSession && persistMsg != nil {
		// The raw record should show what the agent actually received; the
		// write-ahead user message only carries the task. role=system keeps it
		// out of the chat view and read-session.
		pm := provider.Message{Role: "system", Content: prompt, Source: "external_prompt", Timestamp: time.Now()}
		pm.ID = session.NewMessageID(t.sessionKey)
		persistMsg(pm)
	}

	started := time.Now()
	logger.Info("external turn started", "key", t.sessionKey, "executor", meta.Executor, "driver", spec.Driver,
		"model", model, "agentSession", meta.ExecutorSessionID, "newAgentSession", newAgentSession,
		"source", wakeSource, "promptLen", len(prompt))

	richStream := sink.HasStream() && !t.IsHeartbeatWake()
	msgID := session.NewMessageID(t.sessionKey)
	obs := newExternalObserver(t, metrics, sink, richStream, msgID, persistMsg)
	metrics.StartIteration()
	metrics.BeginLLMCall(time.Now())
	stopSteer := t.steerExternal(turnCtx, conn, injectFn, sink, persistMsg)
	res, perr := conn.Prompt(turnCtx, prompt, obs.handle)
	if left := stopSteer(); len(left) > 0 && perr == nil && turnCtx.Err() == nil {
		// Steers that raced the end of the turn were already persisted, so
		// the agent must still see them: one more prompt in the same turn.
		more, err := conn.Prompt(turnCtx, strings.Join(left, "\n\n"), obs.handle)
		more.Usage = addExternalUsage(res.Usage, more.Usage)
		if strings.TrimSpace(more.Text) == "" {
			more.Text = res.Text
		}
		res, perr = more, err
	}
	metrics.EndLLMCall()
	finishedArgs := []any{"key", t.sessionKey, "executor", meta.Executor, "agentSession", conn.SessionID(),
		"elapsed", time.Since(started).Round(time.Millisecond), "stopReason", res.StopReason,
		"replyLen", len(res.Text), "inputTokens", res.Usage.InputTokens, "outputTokens", res.Usage.OutputTokens}
	if perr != nil {
		logger.Warn("external turn failed", append(finishedArgs, "err", perr)...)
	} else {
		logger.Info("external turn finished", finishedArgs...)
	}
	// Some drivers learn the agent's session id only once it ran.
	if id := conn.SessionID(); id != "" && id != session.ReadMeta(sessionDir).ExecutorSessionID {
		session.UpdateMeta(sessionDir, func(m *session.Meta) { m.ExecutorSessionID = id })
	}
	if richStream {
		defer sink.Stream(StreamEvent{Type: sysmsg.StreamTurnEnd})
	}

	if perr != nil {
		lease.Discard()
	} else {
		lease.Release(ecfg.IdleTimeoutOrDefault())
	}

	usage := provider.Usage{
		PromptTokens:     res.Usage.InputTokens + res.Usage.CachedReadTokens,
		CompletionTokens: res.Usage.OutputTokens,
		CachedTokens:     res.Usage.CachedReadTokens,
		ReasoningTokens:  res.Usage.ThoughtTokens,
		TotalTokens:      res.Usage.TotalTokens,
	}
	reply := strings.TrimSpace(res.Text)

	switch {
	case perr != nil:
		t.persistExternalPartial(reply, msgID, sink, persistMsg)
		return "", usage, fmt.Errorf("executor %q: %w", meta.Executor, perr)
	case errors.Is(turnCtx.Err(), context.DeadlineExceeded):
		t.persistExternalPartial(reply, msgID, sink, persistMsg)
		return "", usage, fmt.Errorf("executor %q: turn exceeded %s and was cancelled", meta.Executor, ecfg.TurnTimeoutOrDefault())
	case res.StopReason == "cancelled":
		t.persistExternalPartial(reply, msgID, sink, persistMsg)
		return "", usage, fmt.Errorf("executor %q: turn was cancelled", meta.Executor)
	}
	if reply == "" {
		reply = fmt.Sprintf("(%s finished with stop reason %q and no reply text)", meta.Executor, res.StopReason)
	} else if res.StopReason != "" && res.StopReason != "end_turn" {
		reply += fmt.Sprintf("\n\n(%s stopped early: %s)", meta.Executor, res.StopReason)
	}

	m := provider.AssistantMessage(reply)
	m.ID = msgID
	m.ReasoningContent = obs.remainingThought()
	if persistMsg != nil {
		persistMsg(m)
	}
	t.emitStreamMessage(sink, m)
	t.deliverExternalReply(ctx, sink, reply)
	return reply, usage, nil
}

// externalSteerPoll is how often a running external turn checks its inbox
// for messages that should join it.
const externalSteerPoll = 300 * time.Millisecond

// steerExternal forwards messages that would join a running native turn
// (injectFn decides, exactly as for native) to an agent that can take input
// mid-turn. Agents that cannot are not polled, so their messages stay queued
// for the next turn. The returned stop function ends polling and returns
// the bodies whose Steer failed because the turn was already ending.
func (t *Thread) steerExternal(ctx context.Context, conn extagent.Conn, injectFn func() []provider.Message, sink SinkSet, persistMsg func(provider.Message)) func() []string {
	steerer, ok := conn.(extagent.Steerer)
	if !ok || injectFn == nil {
		return func() []string { return nil }
	}
	done := make(chan struct{})
	var mu sync.Mutex
	var left []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(externalSteerPoll)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			for _, m := range injectFn() {
				if persistMsg != nil {
					persistMsg(m)
				}
				t.emitStreamMessage(sink, m)
				body := m.Content
				if _, b, ok := SplitFrontmatter(body); ok {
					body = strings.TrimSpace(b)
				}
				if err := steerer.Steer(ctx, body); err != nil {
					logger.Info("external steer arrived as the turn ended; sending it next", "key", t.sessionKey, "err", err)
					mu.Lock()
					left = append(left, body)
					mu.Unlock()
				} else {
					logger.Info("external steer delivered", "key", t.sessionKey)
				}
			}
		}
	}()
	return func() []string {
		close(done)
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return left
	}
}

func addExternalUsage(a, b extagent.Usage) extagent.Usage {
	return extagent.Usage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CachedReadTokens: a.CachedReadTokens + b.CachedReadTokens,
		ThoughtTokens:    a.ThoughtTokens + b.ThoughtTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
	}
}

// persistExternalPartial keeps whatever the agent said before a failed or
// cancelled turn, marked as partial, so the parent reading the child's
// session sees how far it got.
func (t *Thread) persistExternalPartial(text, msgID string, sink SinkSet, persistMsg func(provider.Message)) {
	if text == "" || persistMsg == nil {
		return
	}
	m := provider.AssistantMessage(text + "\n\n(partial: the turn did not finish)")
	m.ID = msgID
	persistMsg(m)
	t.emitStreamMessage(sink, m)
}

// deliverExternalReply mirrors the native final-delivery path. A dispatched
// child's own sink set does not reach a human, so in practice this is a
// no-op; it exists so routing stays decided in one place (contentSink).
func (t *Thread) deliverExternalReply(ctx context.Context, sink SinkSet, reply string) {
	out, proactive := t.contentSink(sink)
	if out.IsZero() || t.isSinkSuppressed() || !isUserFacingContent(reply) {
		return
	}
	if err := out.WithRetry(3).Send(ctx, reply); err != nil {
		logger.Warn("external final delivery failed", "key", t.sessionKey, "sink", out.Label(), "err", err)
	} else if proactive {
		t.recordProactiveChat(reply)
	}
}

// externalReadingList lists the files the agent reads itself instead of
// receiving their text: the agent's bound real files (the person's memory,
// GLOBAL.md, world/people knowledge) that exist, plus the root session's
// USER.md, file-track.md and memory/ directory, one per line.
func (t *Thread) externalReadingList(rootKey, rootDir string) string {
	var lines []string
	seen := map[string]bool{}
	add := func(p string) {
		if seen[p] {
			return
		}
		if _, err := os.Stat(p); err == nil {
			seen[p] = true
			lines = append(lines, "- "+p)
		}
	}
	for _, f := range t.boundContextFiles() {
		if !ctxfiles.IsVirtual(f.Path) {
			add(f.Path)
		}
	}
	add(filepath.Join(rootDir, "USER.md"))
	add(filepath.Join(rootDir, "file-track.md"))
	if fi, err := os.Stat(filepath.Join(rootDir, "memory")); err == nil && fi.IsDir() {
		lines = append(lines, "- "+filepath.Join(rootDir, "memory")+"/ (dated summaries of past conversations; grep it when the task touches the past)")
	}
	if strings.Contains(t.sessionKey, session.ForkSessionInfix) {
		if parent, ok := session.ImmediateParentKey(t.sessionKey); ok {
			bin := filepath.Join(t.cfg().Workspace, "bin", "nagobot")
			lines = append(lines, fmt.Sprintf("- the conversation you were forked from: run `%s read-session %s --tail 20`", bin, parent))
		}
	}
	if len(lines) == 0 {
		return "- (nothing on file yet for " + rootKey + ")"
	}
	return strings.Join(lines, "\n")
}

// externalObserver maps agent events onto the turn's ExecMetrics (what the
// progress scanner reads) and, when someone is watching, onto the same
// stream frames a native turn produces.
type externalObserver struct {
	t       *Thread
	metrics *ExecMetrics
	sink    SinkSet
	rich    bool
	msgID   string

	// persist writes a message to session.jsonl (nil in tests that do not
	// care); completed tool steps are recorded through it in the native
	// assistant tool_call + tool result shape.
	persist func(provider.Message)

	mu        sync.Mutex
	started   bool
	think     strings.Builder
	text      strings.Builder
	textMark  int // text already recorded on a tool-step message
	thinkMark int // reasoning already recorded on a tool-step message
	toolSeen  map[string]*externalTool
	toolSeq   int
}

type externalTool struct {
	name  string // display form for the progress trace
	fn    string // function name recorded in session.jsonl
	args  string
	start time.Time
	done  bool
}

func newExternalObserver(t *Thread, metrics *ExecMetrics, sink SinkSet, rich bool, msgID string, persist func(provider.Message)) *externalObserver {
	return &externalObserver{t: t, metrics: metrics, sink: sink, rich: rich, msgID: msgID, persist: persist, toolSeen: map[string]*externalTool{}}
}

// externalToolOutputCap bounds one recorded tool result; agents can return
// whole files or command dumps.
const externalToolOutputCap = 32 * 1024

// recordToolStep writes one finished agent tool call as a native-shaped pair:
// an assistant message carrying the text and reasoning since the previous
// step plus the tool call, then the tool result. Called with o.mu held.
func (o *externalObserver) recordToolStep(callID string, tool *externalTool, output string, failed bool) {
	if o.persist == nil {
		return
	}
	o.toolSeq++
	// Agent ids are only unique within one agent turn (agy numbers its steps
	// "2", "4", ... afresh), and session.jsonl pairs tool results by id, so
	// the recorded id is scoped to this turn's reply message.
	if callID == "" {
		callID = fmt.Sprintf("%d", o.toolSeq)
	}
	turnTag := o.msgID
	if i := strings.LastIndex(turnTag, ":"); i >= 0 {
		turnTag = turnTag[i+1:]
	}
	callID = "ext_" + turnTag + "_" + callID
	name := tool.fn
	if name == "" {
		name = "tool"
	}
	args := strings.TrimSpace(tool.args)
	if args == "" || !json.Valid([]byte(args)) {
		b, _ := json.Marshal(map[string]string{"input": args})
		args = string(b)
	}
	text := o.text.String()[o.textMark:]
	think := o.think.String()[o.thinkMark:]
	o.textMark, o.thinkMark = o.text.Len(), o.think.Len()

	call := provider.AssistantMessageWithTools(strings.TrimSpace(text), strings.TrimSpace(think), nil, []provider.ToolCall{{
		ID: callID, Type: "function", Function: provider.FunctionCall{Name: name, Arguments: args},
	}})
	call.ID = session.NewMessageID(o.t.sessionKey)
	call.Timestamp = time.Now()
	if len(output) > externalToolOutputCap {
		output = output[:externalToolOutputCap] + fmt.Sprintf("\n…(truncated, %d bytes total)", len(output))
	}
	if failed {
		output = "[failed] " + output
	}
	result := provider.Message{Role: "tool", Content: output, ToolCallID: callID, Name: name}
	result.ID = session.NewMessageID(o.t.sessionKey)
	result.Timestamp = time.Now()
	for _, m := range []provider.Message{call, result} {
		o.persist(m)
		o.t.emitStreamMessage(o.sink, m)
	}
}

// remainingThought is the reasoning not yet recorded on a tool step, for the
// final reply.
func (o *externalObserver) remainingThought() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.TrimSpace(o.think.String()[o.thinkMark:])
}

func (o *externalObserver) stream(ev StreamEvent) {
	if !o.rich || o.t.isSinkSuppressed() {
		return
	}
	if !o.started {
		o.started = true
		o.sink.Stream(StreamEvent{Type: sysmsg.StreamMessageStart, MessageID: o.msgID})
	}
	ev.MessageID = o.msgID
	o.sink.Stream(ev)
}

func (o *externalObserver) handle(e extagent.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	switch e.Kind {
	case extagent.EventThought:
		o.metrics.NoteReasoningDelta(now)
		o.think.WriteString(e.Text)
		o.stream(StreamEvent{Type: sysmsg.StreamThinking, Delta: e.Text, Snapshot: o.think.String()})
	case extagent.EventText:
		o.metrics.NoteTextDelta(now, utf8.RuneCountInString(e.Text))
		o.text.WriteString(e.Text)
		o.stream(StreamEvent{Type: sysmsg.StreamText, Delta: e.Text, Snapshot: o.text.String()})
	case extagent.EventToolCall, extagent.EventToolUpdate:
		tool := o.toolSeen[e.ToolCallID]
		if tool == nil {
			tool = &externalTool{start: now}
			o.toolSeen[e.ToolCallID] = tool
			o.metrics.EndLLMCall()
		}
		if name := externalToolName(e); name != "" {
			tool.name = name
		}
		if fn := externalFunctionName(e); fn != "" {
			tool.fn = fn
		}
		if e.Input != "" {
			tool.args = e.Input
		}
		switch e.Status {
		case "completed", "failed":
			if tool.done {
				return
			}
			tool.done = true
			o.recordToolStep(e.ToolCallID, tool, e.Output, e.Status == "failed")
			o.metrics.RecordToolCall(ToolCallRecord{
				Name:          tool.name,
				ArgsSummary:   truncateStr(tool.args, toolTraceFieldRunes),
				ResultPreview: truncateStr(e.Output, toolTraceFieldRunes),
				DurationMs:    now.Sub(tool.start).Milliseconds(),
				Error:         e.Status == "failed",
			})
			// The agent is back to thinking until its next tool or its reply.
			o.metrics.StartIteration()
			o.metrics.BeginLLMCall(now)
		default:
			o.metrics.SetCurrentTool(tool.name)
		}
	case extagent.EventSession:
		// Persisted as soon as the agent names it, so a restart mid-turn can
		// still resume the conversation instead of starting a fresh one.
		if dir := o.t.mgr.SessionDir(o.t.sessionKey); e.Text != "" && session.ReadMeta(dir).ExecutorSessionID != e.Text {
			session.UpdateMeta(dir, func(m *session.Meta) { m.ExecutorSessionID = e.Text })
		}
	case extagent.EventPlan:
		// Plans are visible through the progress tool trace as a pseudo-tool,
		// so the summarizer can say where in its plan the agent is.
		var b strings.Builder
		for _, p := range e.Plan {
			fmt.Fprintf(&b, "[%s] %s\n", p.Status, p.Content)
		}
		o.metrics.RecordToolCall(ToolCallRecord{Name: "plan", ResultPreview: truncateStr(b.String(), toolTraceFieldRunes)})
	}
}

// externalFunctionName is the tool name as a function identifier, the shape
// every native tool call in session.jsonl has: the agent's own tool name
// (agy-cli, claude-cli report one, e.g. "Bash"), else the ACP kind.
func externalFunctionName(e extagent.Event) string {
	for _, c := range []string{e.Title, e.ToolKind} {
		if c != "" && len(c) <= 64 && strings.IndexFunc(c, func(r rune) bool {
			return !(r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
		}) < 0 {
			return c
		}
	}
	return ""
}

// externalToolName renders an agent tool call for the progress trace, e.g.
// "read: File hello.txt".
func externalToolName(e extagent.Event) string {
	switch {
	case e.ToolKind != "" && e.Title != "":
		return e.ToolKind + ": " + e.Title
	case e.Title != "":
		return e.Title
	default:
		return e.ToolKind
	}
}

// childExecutor is the executor a dispatched child runs under.
type childExecutor struct {
	name  string // "" or config.ExecutorNative for native
	cwd   string
	model string
	bind  bool // a new binding to write into the child's meta.json
}

func (c childExecutor) external() bool {
	return c.name != "" && c.name != config.ExecutorNative
}

// resolveChildExecutor decides which executor the child at key runs under,
// enforcing that a binding, once made, never changes.
func (t *Thread) resolveChildExecutor(key, agentName, executor, cwd, providerName, model string) (childExecutor, error) {
	if t.mgr == nil {
		return childExecutor{}, nil
	}
	ecfg := t.executorsConfig()
	dir := t.mgr.SessionDir(key)
	meta := session.ReadMeta(dir)
	exists := meta.Executor != ""
	if !exists {
		if p, ok := t.sessionFilePathFor(key); ok {
			if _, err := os.Stat(p); err == nil {
				exists = true
			}
		}
	}

	if exists {
		bound := meta.Executor
		if bound == "" {
			bound = config.ExecutorNative
		}
		if executor != "" && executor != bound {
			return childExecutor{}, fmt.Errorf("this task_id already runs on executor %q and cannot switch to %q; use a new task_id for a different executor", bound, executor)
		}
		if bound == config.ExecutorNative {
			if cwd != "" {
				return childExecutor{}, fmt.Errorf("params.cwd applies only to external executors; this task_id runs native")
			}
			return childExecutor{name: bound}, nil
		}
		if providerName != "" {
			return childExecutor{}, fmt.Errorf("params.provider does not apply: this task_id runs on executor %q", bound)
		}
		if cwd != "" && filepath.Clean(cwd) != filepath.Clean(meta.ExecutorCwd) {
			return childExecutor{}, fmt.Errorf("params.cwd cannot change for an existing task_id (it runs in %q); use a new task_id", meta.ExecutorCwd)
		}
		if model != "" && model != meta.ExecutorModel {
			return childExecutor{}, fmt.Errorf("params.model cannot change for an existing task_id on executor %q; use a new task_id", bound)
		}
		return childExecutor{name: bound, cwd: meta.ExecutorCwd, model: meta.ExecutorModel}, nil
	}

	root, _ := userFacingAncestor(key)
	name := executor
	if name == config.ExecutorNative && providerName == "" {
		// Native without a provider would resolve through thread.models,
		// where this agent's executor rule refuses the turn.
		if routed, _, ok, _ := t.routedExecutor(agentName, root, ecfg); ok && routed != config.ExecutorNative {
			return childExecutor{}, fmt.Errorf("agent %q is routed to executor %q by thread.models; executor native needs params.provider and params.model", agentName, routed)
		}
	}
	if name == "" && providerName == "" {
		routed, routedModel, ok, err := t.routedExecutor(agentName, root, ecfg)
		if err != nil {
			return childExecutor{}, err
		}
		if ok {
			name = routed
			if name != config.ExecutorNative && model == "" {
				model = routedModel
			}
		} else if ecfg != nil && ecfg.Default != "" && ecfg.RootAllowed(root) {
			name = ecfg.Default
		}
	}
	if name == "" || name == config.ExecutorNative {
		if cwd != "" {
			return childExecutor{}, fmt.Errorf("params.cwd applies only to external executors; name one with params.executor")
		}
		return childExecutor{name: config.ExecutorNative, bind: executor != ""}, nil
	}
	if _, ok := ecfg.Spec(name); !ok {
		names := append([]string{config.ExecutorNative}, ecfg.Names()...)
		return childExecutor{}, fmt.Errorf("executor %q is not configured (available: %s)", name, strings.Join(names, ", "))
	}
	if !ecfg.RootAllowed(root) {
		return childExecutor{}, fmt.Errorf("external executors are not enabled for this conversation (%s); use executor native or leave it out", root)
	}
	if providerName != "" {
		return childExecutor{}, fmt.Errorf("params.provider applies only to the native executor; for %q set params.model to the agent's own model id, or leave it out", name)
	}
	if cwd != "" {
		if !filepath.IsAbs(cwd) {
			return childExecutor{}, fmt.Errorf("params.cwd must be an absolute path")
		}
		if !ecfg.DirAllowed(cwd) {
			return childExecutor{}, fmt.Errorf("params.cwd %q is outside executors.allowedDirs", cwd)
		}
		if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
			return childExecutor{}, fmt.Errorf("params.cwd %q is not an existing directory", cwd)
		}
	}
	return childExecutor{name: name, cwd: cwd, model: model, bind: true}, nil
}

// ValidateChildExecutor implements tools.DispatchHost: it reports whether the
// child named by (fork, taskID) would run on an external executor, or why the
// requested executor parameters are refused.
func (t *Thread) ValidateChildExecutor(fork bool, taskID, agentName, executor, cwd, providerName, model string) (bool, error) {
	ce, err := t.resolveChildExecutor(t.childKey(fork, taskID), agentName, executor, cwd, providerName, model)
	if err != nil {
		return false, err
	}
	return ce.external(), nil
}

func (t *Thread) childKey(fork bool, taskID string) string {
	parent := t.sessionKey
	if parent == "" {
		parent = "cli"
	}
	if fork {
		return parent + session.ForkSessionInfix + strings.TrimSpace(taskID)
	}
	return parent + session.ThreadsSessionInfix + strings.TrimSpace(taskID)
}

func (t *Thread) sessionFilePathFor(key string) (string, bool) {
	cfg := t.cfg()
	if cfg.Sessions == nil || key == "" {
		return "", false
	}
	return cfg.Sessions.PathForKey(key), true
}

// externalExecutorsGuide renders the dispatch section's external-executor
// guidance for this session, or "" where no executor may be used, so group
// chats and other agents pay nothing for it.
func (t *Thread) externalExecutorsGuide() string {
	names, _ := t.AvailableExecutors()
	if len(names) == 0 {
		return ""
	}
	ecfg := t.executorsConfig()
	var mid, restart, after []string
	for _, n := range names {
		spec, _ := ecfg.Spec(n)
		switch spec.Driver {
		case config.DriverCodexApp:
			mid = append(mid, n)
		case config.DriverACP, config.DriverAgyCLI:
			restart = append(restart, n)
		default:
			after = append(after, n)
		}
	}
	var parts []string
	if len(mid) > 0 {
		parts = append(parts, strings.Join(mid, ", ")+" takes it mid-turn")
	}
	if len(restart) > 0 {
		parts = append(parts, strings.Join(restart, ", ")+" stops its current step and continues with your correction")
	}
	if len(after) > 0 {
		parts = append(parts, strings.Join(after, ", ")+" receives it after turn_ended")
	}
	return strings.TrimSpace(promptExternalGuide.Render(prompts.Vars{
		"STEERING":       strings.Join(parts, "; ") + ".",
		"MAX_CONCURRENT": strconv.Itoa(ecfg.MaxConcurrentOrDefault()),
	}))
}

// AvailableExecutors implements tools.DispatchHost.
func (t *Thread) AvailableExecutors() ([]string, string) {
	ecfg := t.executorsConfig()
	root, _ := userFacingAncestor(t.sessionKey)
	if ecfg == nil || !ecfg.RootAllowed(root) {
		return nil, ""
	}
	return ecfg.Names(), ecfg.Default
}

// runExternalTurn is run() for a session bound to an external executor. It
// keeps the parts of a native turn that other components rely on (the
// write-ahead of the user message, ExecMetrics for the progress scanner, the
// current-sink bookkeeping, the turn record) and hands the rest to the agent.
func (t *Thread) runExternalTurn(ctx context.Context, meta session.Meta, userMessage, userMessageID string, sink SinkSet, callerSink SessionSink, callerKey, wakeSource string, injectFn func() []provider.Message) (string, error) {
	cfg := t.cfg()

	var persistMsg func(m provider.Message)
	if cfg.Sessions != nil {
		persistMsg = func(m provider.Message) {
			if wakeSource != "" {
				m.Source = wakeSource
			}
			if err := cfg.Sessions.Append(t.sessionKey, m); err != nil {
				logger.Warn("external turn save failed", "key", t.sessionKey, "err", err)
			}
		}
		um := provider.UserMessage(userMessage)
		um.ID = userMessageID
		withID := []provider.Message{um}
		session.EnsureMessageIDs(t.sessionKey, withID)
		persistMsg(withID[0])
		t.emitStreamMessage(sink, withID[0])
	}

	originBody := userMessage
	if _, body, ok := SplitFrontmatter(userMessage); ok {
		originBody = strings.TrimSpace(body)
	}
	metrics := &ExecMetrics{TurnStart: time.Now(), OriginRequest: truncateStr(originBody, progressOriginCap)}
	t.mu.Lock()
	t.execMetrics = metrics
	t.currentSink = sink
	t.currentCallerSink = callerSink
	t.currentCallerKey = callerKey
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.execMetrics = nil
		t.lastTurnMetrics = metrics
		t.currentSink = SinkSet{}
		t.currentCallerSink = SessionSink{}
		t.currentCallerKey = ""
		t.mu.Unlock()
	}()
	t.resetHaltLoop()

	response, usage, err := t.runExternal(ctx, meta, userMessage, metrics, sink, wakeSource, persistMsg, injectFn)

	agentName := ""
	t.mu.Lock()
	if t.Agent != nil {
		agentName = t.Agent.Name
	}
	t.mu.Unlock()
	model := meta.ExecutorModel
	if model == "" {
		model = "default"
	}
	t.recordTurn(metrics, "executor:"+meta.Executor, model, agentName, wakeSource, usage, err != nil)
	if err != nil {
		return "", err
	}
	return response, nil
}

// isExternalSession reports whether sessionKey is bound to an external
// executor.
func (m *Manager) isExternalSession(sessionKey string) bool {
	meta := session.ReadMeta(m.SessionDir(sessionKey))
	return meta.Executor != "" && meta.Executor != config.ExecutorNative
}

// routedExecutor applies thread.models to a new child of agentName: the agent
// rule, then the agent's specialties left to right, native and executor rules
// in that one order. The first matching rule decides; an executor rule that
// cannot apply here (executor not configured, conversation outside
// allowedRoots) is an error, not a reason to try the next rule. ok is false
// when no rule matched, so the caller falls back to executors.default. Only
// an explicitly named agent is routed.
func (t *Thread) routedExecutor(agentName, root string, ecfg *config.ExecutorsConfig) (name, model string, ok bool, err error) {
	cfg := t.cfg()
	if agentName == "" || cfg.Agents == nil {
		return "", "", false, nil
	}
	def := cfg.Agents.Def(agentName)
	if def == nil {
		return "", "", false, nil
	}
	rules := cfg.Models
	if cfg.ModelsFn != nil {
		rules = cfg.ModelsFn()
	}
	r := config.FindModelRule(rules, config.ModelRuleAgent, def.Name)
	for _, sp := range def.Specialties {
		if r != nil {
			break
		}
		if sp != "" {
			r = config.FindModelRule(rules, config.ModelRuleSpecialty, sp)
		}
	}
	switch {
	case r == nil:
		return "", "", false, nil
	case r.Executor == "":
		return config.ExecutorNative, "", true, nil
	}
	if _, exists := ecfg.Spec(r.Executor); !exists {
		return "", "", false, fmt.Errorf("agent %q is routed to executor %q (thread.models %s:%s), which is not configured", agentName, r.Executor, r.Type, r.Name)
	}
	if !ecfg.RootAllowed(root) {
		return "", "", false, fmt.Errorf("agent %q is routed to executor %q (thread.models %s:%s), but external executors are not enabled for this conversation (%s); pass params.provider to run it natively", agentName, r.Executor, r.Type, r.Name, root)
	}
	return r.Executor, r.ModelType, true, nil
}

// externalSkillDirs lists where skill files live, builtin first (it wins on
// a name conflict, as in the registry).
func (t *Thread) externalSkillDirs() string {
	cfg := t.cfg()
	var dirs []string
	for _, d := range []string{cfg.BuiltinSkillsDir, cfg.SkillsDir} {
		if d != "" {
			dirs = append(dirs, d+"/<name>/SKILL.md")
		}
	}
	if len(dirs) == 0 {
		return "(no skills directory configured)"
	}
	return strings.Join(dirs, " or ")
}

// externalInstructions is what nagobot would give this agent natively, sent
// once in the first prompt of a new agent session: the virtual context files
// (template, core sections, skills, calendar, sessions, memory index) as text. Real
// files are not inlined; externalReadingList names them for the agent to read.
// It names nagobot tools the external agent does not have; the preamble tells
// it to use its own equivalents.
func (t *Thread) externalInstructions() string {
	t.mu.Lock()
	a := t.Agent
	t.mu.Unlock()
	if a == nil {
		return "(none)"
	}
	var blocks []string
	for _, f := range t.boundContextFiles() {
		switch f.Path {
		case vfGuide:
			// Wake-source handling is for a native turn; external agents never
			// got it.
			blocks = append(blocks, a.CoreBlock())
		case vfSession:
			// The preamble states the session's facts.
		default:
			if f.Gen != nil {
				blocks = append(blocks, f.Gen())
			}
		}
	}
	return joinBlocks(blocks...)
}
