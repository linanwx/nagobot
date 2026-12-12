package thread

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linanwx/nagobot/agent"
	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/monitor"
	"github.com/linanwx/nagobot/obs"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
	sysmsg "github.com/linanwx/nagobot/thread/msg"
	"github.com/linanwx/nagobot/tools"
)

// run executes one thread turn. Called by RunOnce; callers must not invoke
// this directly.
func (t *Thread) run(ctx context.Context, userMessage, userMessageID string, media []string, sink SinkSet, callerSink SessionSink, msgSink MessageSink, callerKey string, injectFn func() []provider.Message, wakeSource string) (string, error) {
	userMessage = strings.TrimSpace(userMessage)
	if userMessage == "" {
		return "", nil
	}

	// A session bound to an external executor (meta.json, set once at the
	// dispatch that created it) runs its turn in that agent instead of the
	// Runner: no system prompt, history, hooks or provider are involved.
	if meta, external := t.boundExecutor(); external {
		return t.runExternalTurn(ctx, meta, userMessage, userMessageID, sink, callerSink, callerKey, wakeSource, injectFn)
	}

	if err := t.executorRuleConflict(); err != nil {
		return "", err
	}

	cfg := t.cfg()
	fileMode := t.fileContextMode()
	promptParts := t.turnPrompt(fileMode)
	systemPrompt := promptParts.Joined()
	systemPromptTokens := 0
	for _, m := range systemMessages(promptParts) {
		systemPromptTokens += EstimateMessageTokens(m)
	}
	t.mu.Lock()
	t.lastSystemPromptTokens = systemPromptTokens
	t.mu.Unlock()

	// Stateless agents (tier_lossy_mode: stateless) begin every turn with a
	// blank session: clear it before loading so the turn sees no prior history
	// and nothing accumulates across a continuous conversation. The turn's own
	// write-ahead + persistence then leave exactly this one turn on disk.
	t.clearIfStateless(cfg)

	buildCtx, buildSpan := obs.Start(ctx, "prompt.build")
	sess := t.loadSession()

	// Bound context files: list the ones the model does not hold in their
	// current version on this turn's wake, ahead of the message itself. The
	// model's view is seeded from what will actually be sent, after the
	// context-budget trim: a read the trim drops is a read the model no longer
	// has, and with a one-line system prompt that would be its identity.
	var ctxSet *ctxfiles.Set
	var annotate func([]provider.Message, string) string
	if fileMode {
		annotate = t.contextFilesAnnotator(&ctxSet)
	}
	messages, turnUserMessages := t.buildMessageHistory(buildCtx, promptParts, userMessage, userMessageID, media, sess, annotate)
	if fileMode && len(turnUserMessages) > 0 {
		userMessage = turnUserMessages[0].Content
	}
	buildSpan.Set(
		obs.Len("system_prompt", systemPrompt),
		obs.Int("msg_count", len(messages)),
		obs.Int("tools", len(t.toolsForTurn().Defs())),
	)
	buildSpan.End()

	// Write-ahead: persist user messages before LLM call so they survive a crash.
	if sess != nil {
		if wakeSource != "" {
			for i := range turnUserMessages {
				turnUserMessages[i].Source = wakeSource
			}
		}
		// Assign ids here rather than letting Append do it: the ids have to be
		// known to announce them, and Append leaves a non-empty id alone.
		session.EnsureMessageIDs(t.sessionKey, turnUserMessages)
		if err := cfg.Sessions.Append(t.sessionKey, turnUserMessages...); err != nil {
			logger.Warn("write-ahead save failed", "key", t.sessionKey, "err", err)
		}
		// Announce them. This is the moment a client's queued message stops
		// being a guess: it learns the id it minted is now an entry on disk,
		// and where in the conversation it sits. Messages nobody sent from this
		// page (another viewer's, another channel's, a mid-turn injection)
		// arrive by exactly the same route.
		for _, m := range turnUserMessages {
			t.emitStreamMessage(sink, m)
		}
	}

	// Set up execution metrics for observability by other threads. The wake
	// body (frontmatter stripped) is kept so the progress scanner can hand the
	// summarizer the original request alongside the tool trace.
	originBody := userMessage
	if _, body, ok := SplitFrontmatter(userMessage); ok {
		originBody = strings.TrimSpace(body)
	}
	metrics := &ExecMetrics{TurnStart: time.Now(), OriginRequest: truncateStr(originBody, progressOriginCap)}
	metrics.Media = CollectMediaBreakdown(messages)
	t.mu.Lock()
	t.execMetrics = metrics
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.execMetrics = nil
		t.lastTurnMetrics = metrics
		t.mu.Unlock()
	}()

	runCtx := tools.WithRuntimeContext(ctx, tools.RuntimeContext{
		SessionKey:            t.sessionKey,
		Workspace:             cfg.Workspace,
		SessionDir:            t.mgr.SessionDir(t.sessionKey),
		SupportsVision:        t.currentModelSupportsVision(),
		SupportsAudio:         t.currentModelSupportsAudio(),
		ImageReaderConfigured: cfg.Agents != nil && cfg.Agents.Def("imagereader") != nil,
		AudioReaderConfigured: cfg.Agents != nil && cfg.Agents.Def("audioreader") != nil,
		ContextFiles:          ctxSet,
	})
	t.resetHaltLoop()
	t.mu.Lock()
	t.currentSink = sink
	t.currentCallerSink = callerSink
	t.currentCallerKey = callerKey
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.currentSink = SinkSet{}
		t.currentCallerSink = SessionSink{}
		t.currentCallerKey = ""
		t.mu.Unlock()
	}()
	// Incremental persistence: save each message as it arrives during the agentic loop.
	var persistMsg func(m provider.Message)
	if sess != nil {
		persistMsg = func(m provider.Message) {
			if wakeSource != "" {
				m.Source = wakeSource
			}
			if err := cfg.Sessions.Append(t.sessionKey, m); err != nil {
				logger.Warn("incremental save failed", "key", t.sessionKey, "err", err)
			}
		}
	}

	p := t.resolveProvider()
	if p == nil {
		return noProviderMessage(), nil
	}

	response, _, usage, _, providerLabel, modelLabel, err := t.executeRunner(ctx, runCtx, p, metrics, messages, sink, msgSink, injectFn, persistMsg)
	if err != nil {
		t.recordTurn(metrics, "", "", "", wakeSource, usage, true)
		return "", err
	}
	providerName, modelName := providerLabel, modelLabel
	if providerName == "" || modelName == "" {
		providerName, modelName = t.resolvedProviderModel()
	}
	agentName := ""
	t.mu.Lock()
	if t.Agent != nil {
		agentName = t.Agent.Name
	}
	t.mu.Unlock()
	t.recordTurn(metrics, providerName, modelName, agentName, wakeSource, usage, false)
	return response, nil
}

// clearIfStateless wipes the thread's session to empty when the active agent is
// configured with tier_lossy_mode: stateless, so the agent begins each turn with
// no history. No-op for every other agent. Called at the start of each turn,
// before the session is loaded — this is what makes a stateless agent truly
// per-turn stateless (the idle-driven slide_window path can't do that).
func (t *Thread) clearIfStateless(cfg *ThreadConfig) {
	if cfg == nil || cfg.Agents == nil || cfg.Sessions == nil {
		return
	}
	t.mu.Lock()
	a := t.Agent
	t.mu.Unlock()
	if a == nil {
		return
	}
	def := cfg.Agents.Def(a.Name)
	if def == nil || def.TierLossyMode != "stateless" {
		return
	}
	if err := cfg.Sessions.Save(&session.Session{Key: t.sessionKey}); err != nil {
		logger.Warn("stateless agent: clear session failed", "key", t.sessionKey, "agent", a.Name, "err", err)
	}
}

// buildSystemPrompt assembles the system prompt from the active agent as one
// string (static part first), for readers that show or forward it whole: the
// web prompt viewer and an external executor's first prompt.
func (t *Thread) buildSystemPrompt() string {
	return t.buildSystemPromptParts().Joined()
}

// buildSystemPromptParts assembles the system prompt from the active agent,
// split into the part that stays byte-identical across turns and the part
// that changes on its own (see agent.Prompt).
func (t *Thread) buildSystemPromptParts() agent.Prompt {
	fallback := agent.Prompt{Static: "You are a helpful AI assistant."}
	t.mu.Lock()
	activeAgent := t.Agent
	t.mu.Unlock()

	if activeAgent == nil {
		return fallback
	}

	t.prepareAgent(activeAgent)
	activeAgent.Set(agent.SectionUserMemory, t.buildUserSection())
	activeAgent.Set(agent.SectionHeartbeatPrompt, t.buildHeartbeatSection())
	activeAgent.Set(agent.SectionMemoryIndex, t.buildMemoryIndexSection())
	activeAgent.Set(agent.SectionClarify, t.buildClarifySection())
	activeAgent.Set(agent.SectionFileTrack, t.buildFileTrackSection())
	parts := activeAgent.BuildParts()
	if strings.TrimSpace(parts.Joined()) == "" {
		return fallback
	}
	return parts
}

// systemMessages turns a built prompt into the request's leading system
// messages: the static part, then the dynamic part when there is one. Two
// messages rather than one string so a provider that can mark a cache point
// (Responses developer items, Anthropic system blocks) can put it between
// them; providers that want one system message join them back with the same
// separator Joined uses (provider.JoinLeadingSystemMessages).
func systemMessages(p agent.Prompt) []provider.Message {
	msgs := []provider.Message{provider.SystemMessage(p.Static)}
	if strings.TrimSpace(p.Dynamic) != "" {
		msgs = append(msgs, provider.SystemMessage(p.Dynamic))
	}
	return msgs
}

// buildMessageHistory assembles the full message list for the LLM request,
// including system prompt, session history, user message, and hook injections.
// Returns the full messages slice and the turn-specific user messages (for write-ahead).
// annotate, when set, rewrites the wake given the history that will actually
// be sent (after the context-budget trim); see the bound context files.
func (t *Thread) buildMessageHistory(ctx context.Context, prompt agent.Prompt, userMessage, userMessageID string, media []string, sess *session.Session, annotate func(sent []provider.Message, wake string) string) ([]provider.Message, []provider.Message) {
	messages := make([]provider.Message, 0, 3)
	messages = append(messages, systemMessages(prompt)...)

	ct := t.contextBudget()
	contextWindowTokens := ct.ContextWindow
	toolDefsTokens := EstimateToolDefsTokens(t.toolsForTurn().Defs())
	maxCompletionTokens := t.cfg().MaxCompletionTokens

	if sess != nil {
		sessionMessages := ApplyCompressed(provider.SanitizeMessages(sess.Messages))
		messages = append(messages, sessionMessages...)
	}

	turnUserMessages := make([]provider.Message, 0, 4)
	userMsg := provider.UserMessage(userMessage)
	// A sender that named its own message keeps that name on disk:
	// session.EnsureMessageIDs only fills ids that are empty, so this survives
	// the write-ahead untouched. The web client relies on it to hold one id for
	// a message from the moment it is typed to long after it is persisted.
	userMsg.ID = userMessageID
	if kept := t.keepSupportedMedia(media); len(kept) > 0 {
		userMsg.Media = kept
	}
	messages = append(messages, userMsg)
	turnUserMessages = append(turnUserMessages, userMsg)

	// Bound the request to the shared context budget: halve the conversation
	// from the head at user-turn boundaries (system prompt and current turn
	// always kept). Same logic and budget as the in-loop guard; idempotent and
	// ephemeral (the session file is untouched).
	messages = trimMessageGroups(messages, toolDefsTokens, contextLoopBudget(contextWindowTokens, maxCompletionTokens))
	if annotate != nil {
		last := len(messages) - 1
		userMessage = annotate(messages[:last], userMessage)
		messages[last].Content = userMessage
		turnUserMessages[0].Content = userMessage
	}

	requestEstimatedTokens := EstimateMessagesTokens(messages) + toolDefsTokens
	logger.Debug(
		"context estimate",
		"threadID", t.id,
		"sessionKey", t.sessionKey,
		"requestEstimatedTokens", requestEstimatedTokens,
		"contextWindowTokens", contextWindowTokens,
		"warnToken", ct.WarnToken,
	)

	sessionPath, _ := t.sessionFilePath() // ok ignored: empty path is acceptable for hooks
	hookInjections := t.runHooks(ctx, turnContext{
		ThreadID:               t.id,
		SessionKey:             t.sessionKey,
		SessionPath:            sessionPath,
		UserMessage:            userMessage,
		RequestEstimatedTokens: requestEstimatedTokens,
		ContextWindowTokens:    contextWindowTokens,
		WarnToken:              ct.WarnToken,
	})
	for _, injection := range hookInjections {
		trimmed := strings.TrimSpace(injection)
		if trimmed == "" {
			continue
		}
		msg := provider.UserMessage(trimmed)
		messages = append(messages, msg)
		turnUserMessages = append(turnUserMessages, msg)
	}

	return messages, turnUserMessages
}

// emitStreamMessage announces a persisted entry on a rich-stream sink. Gated
// exactly like the other stream events: a sink with no Stream func, a heartbeat
// turn, or a suppressed sink means nobody is watching this turn live, and the
// entry is still on disk for the next history read.
func (t *Thread) emitStreamMessage(sink SinkSet, m provider.Message) {
	if !sink.HasStream() || t.IsHeartbeatWake() || t.isSinkSuppressed() {
		return
	}
	sink.Stream(StreamEvent{Type: sysmsg.StreamMessage, MessageID: m.ID, Message: &m})
}

// executeRunner runs the agentic loop with streaming and message callbacks.
func (t *Thread) executeRunner(ctx, runCtx context.Context, p provider.Provider, metrics *ExecMetrics, messages []provider.Message, sink SinkSet, msgSink MessageSink, injectFn func() []provider.Message, persistMsg func(provider.Message)) (response string, intermediates []provider.Message, usage provider.Usage, quota *provider.Quota, providerLabel string, modelLabel string, err error) {
	contextWindowTokens := t.contextBudget().ContextWindow
	maxCompletionTokens := t.cfg().MaxCompletionTokens
	loopBudget := contextLoopBudget(contextWindowTokens, maxCompletionTokens)
	runner := NewRunner(p, t.toolsForTurn(), metrics, loopBudget)
	runner.ShouldHalt(t.isHaltLoop)

	// Persist per-call estimation accuracy ratios into the session's meta.json.
	if cfg := t.cfg(); cfg.Sessions != nil && t.sessionKey != "" {
		sessionDir := filepath.Dir(cfg.Sessions.PathForKey(t.sessionKey))
		runner.OnEstimationSample(func(providerName, modelName string, ratio float64) {
			session.AppendTokenRatioSample(sessionDir, providerName, modelName, ratio)
		})
	}

	// Reaction: connect lifecycle events to the source message's reaction. This
	// is message-specific, not session-wide — it targets the very message that
	// woke us, so it rides the MessageSink and is never broadcast.
	if !msgSink.React.IsZero() && !t.IsHeartbeatWake() {
		runner.OnEvent(func(event RunnerEvent, _ string) {
			if t.isSinkSuppressed() {
				return
			}
			switch event {
			case EventToolCalls:
				msgSink.React.Do(ctx, ReactToolCalls)
			case EventStreaming:
				msgSink.React.Do(ctx, ReactStreaming)
			}
		})
	}

	// Rich streaming: sinks with a Stream func (web) get thinking/text deltas
	// and tool events live. Buffers accumulate per LLM round so every event
	// carries a snapshot the client can self-heal from; OnMessage below emits
	// the tool/round events and resets the buffers at round boundaries.
	var thinkBuf, textBuf strings.Builder
	richStream := sink.HasStream() && !t.IsHeartbeatWake()

	// The id of the assistant message this round is building. It is minted
	// before the first token and announced, so every live frame addresses a
	// message the client already knows about, and the entry that lands on disk
	// at the end of the round carries the same id — no re-keying, and no
	// correspondence for the client to infer. roundClosed defers clearing it:
	// the tool_call and tool_result events of a finished round still belong to
	// that round's message, so the id survives until the NEXT round opens.
	roundMsgID := ""
	roundClosed := false
	ensureRoundMsgID := func() string {
		if roundClosed {
			roundMsgID, roundClosed = "", false
		}
		if roundMsgID == "" {
			roundMsgID = session.NewMessageID(t.sessionKey)
			if richStream && !t.isSinkSuppressed() {
				sink.Stream(StreamEvent{Type: sysmsg.StreamMessageStart, MessageID: roundMsgID})
			}
		}
		return roundMsgID
	}

	if richStream {
		runner.OnDelta(func(d provider.StreamDelta) {
			if ctx.Err() != nil || t.isSinkSuppressed() {
				return
			}
			id := ensureRoundMsgID()
			switch d.Type {
			case provider.DeltaReasoning:
				thinkBuf.WriteString(d.Text)
				sink.Stream(StreamEvent{Type: sysmsg.StreamThinking, Delta: d.Text, Snapshot: thinkBuf.String(), MessageID: id})
			case provider.DeltaText:
				textBuf.WriteString(d.Text)
				sink.Stream(StreamEvent{Type: sysmsg.StreamText, Delta: d.Text, Snapshot: textBuf.String(), MessageID: id})
			}
		})
	}

	// Chunked streaming: register OnStream whenever ANY destination takes
	// chunks. The two live modes are independent — a session can be read on
	// Discord (chunks) and mirrored to a browser (rich frames) at the same
	// time, and each destination gets only what it registered. Gating this on
	// !richStream, as the Chunkable bool did, would silently stop the Discord
	// user's text from streaming the moment someone opened a web page on it.
	var streamer *MarkdownStreamer
	useStreaming := !t.IsHeartbeatWake() && sink.HasChunk()
	if useStreaming {
		streamer = NewMarkdownStreamer(sink, ctx, streamFlushThreshold)
		runner.OnStream(func(streamID, delta string) {
			if ctx.Err() != nil || t.isSinkSuppressed() {
				return
			}
			if delta == "" {
				streamer.Flush() // end-of-stream signal: flush remaining buffer
				return
			}
			streamer.OnDelta(delta)
		})
	}

	// OnMessage: persistence + suppression + delivery for every message.
	runner.OnMessage(func(m provider.Message) {
		// 1. Persist all messages. An assistant message closes the round that
		// has been streaming, so it takes that round's announced id — this is
		// what makes the live message and the persisted entry the same message
		// rather than two the client has to match up. A round that produced no
		// deltas (non-streaming provider) mints its id here.
		if m.Role == "assistant" {
			m.ID = ensureRoundMsgID()
			// The next round must mint a fresh id. This round's tool events,
			// emitted below and while its tools run, still read roundMsgID
			// directly — roundClosed only bites on the next ensure.
			roundClosed = true
		}
		// Tool results and anything else get their id here for the same reason
		// the write-ahead does: it has to be known to be announced.
		withID := []provider.Message{m}
		session.EnsureMessageIDs(t.sessionKey, withID)
		m = withID[0]
		intermediates = append(intermediates, m)
		if persistMsg != nil {
			persistMsg(m)
		}
		t.emitStreamMessage(sink, m)

		// Rich streaming: round boundaries and tool lifecycle. The assistant
		// message arrives when its LLM call finished — close the live text
		// buffers and announce the round's tool calls before they execute;
		// each tool result flips its card to complete as it lands.
		if richStream && !t.isSinkSuppressed() {
			switch m.Role {
			case "assistant":
				sink.Stream(StreamEvent{Type: sysmsg.StreamRoundEnd, MessageID: roundMsgID})
				thinkBuf.Reset()
				textBuf.Reset()
				for _, tc := range m.ToolCalls {
					sink.Stream(StreamEvent{
						Type:       sysmsg.StreamToolCall,
						Tool:       tc.Function.Name,
						ToolCallID: tc.ID,
						Args:       truncateStr(tc.Function.Arguments, streamToolFieldRunes),
						MessageID:  roundMsgID,
					})
				}
			case "tool":
				sink.Stream(StreamEvent{
					Type:       sysmsg.StreamToolResult,
					Tool:       m.Name,
					ToolCallID: m.ToolCallID,
					Args:       truncateStr(m.Content, streamToolFieldRunes),
					IsError:    tools.IsToolError(m.Content),
					MessageID:  roundMsgID,
				})
			}
		}

		if m.Role != "assistant" {
			return
		}

		// 2. Delivery (non-streaming path). Content is speech to this session's
		// own human, so the destination comes from the wake source (see
		// contentSink) rather than from the model — a heartbeat turn cannot
		// reach the user however it phrases itself, and a cron or peer-session
		// turn no longer needs dispatch(to=user) to be heard.
		out, proactive := t.contentSink(sink)
		if out.IsZero() || t.isSinkSuppressed() || !isUserFacingContent(m.Content) {
			return
		}
		// The chunk streamer already pushed this text to the destinations that
		// take chunks — but only to those. Drop them from the set rather than
		// returning: a session mirrored to a browser must still get the
		// authoritative message (that is what raises a push), and before the
		// set existed there was only one destination, so returning was the same
		// thing.
		if streamer != nil && streamer.DidSend() {
			out = out.WithoutChunkSinks()
			if out.IsZero() {
				return
			}
		}
		if len(m.ToolCalls) > 0 {
			// Intermediate: only destinations that registered for chunks get it.
			// Chunk is a no-op on a set where none did.
			if !out.HasChunk() {
				return
			}
			if err := out.Chunk(ctx, m.Content); err != nil {
				logger.Warn("intermediate delivery failed", "key", t.sessionKey, "sink", out.Label(), "err", err)
			} else if proactive {
				t.recordProactiveChat(m.Content)
			}
		} else {
			// Final response: deliver with retry.
			if err := out.WithRetry(3).Send(ctx, m.Content); err != nil {
				logger.Warn("final delivery failed", "key", t.sessionKey, "sink", out.Label(), "err", err)
			} else if proactive {
				t.recordProactiveChat(m.Content)
			}
		}
	})

	runner.OnIterationEnd(injectFn)

	// OnNoToolCalls: enforce explicit dispatch on wake sources where naive
	// text routing is ambiguous (currently WakeSession, a peer asking us
	// something). Only sessions that are neither user-facing nor a dispatched
	// child are held to it. The hook suppresses the about-to-fire sink
	// delivery and returns a system reminder; the runner persists the
	// rejected text, appends the reminder, and iterates again until the
	// model emits dispatch (or maxIterations aborts).
	runner.OnNoToolCalls(func(_ string) []provider.Message {
		t.mu.Lock()
		src := t.lastWakeSource
		peerKey := t.currentCallerKey
		t.mu.Unlock()

		// WakeProgress needs no enforcement: on a user-facing ancestor the note
		// is plain content and contentSink delivers it to the human, while
		// dispatch({}) still ends the turn silently. This used to require an
		// explicit dispatch(to=user) — the progress sink dropped plain text —
		// and carried a capped nudge loop to correct models that wrote prose
		// instead.
		if !src.RequiresExplicitDispatch() {
			return nil
		}
		// A user-facing session always has somewhere for plain content to go:
		// its own human (see contentSink). Naive text is therefore a legitimate
		// way to end the turn, and replying to the peer is what
		// dispatch(to=caller:session) is for. Only sessions with no human of
		// their own and no parent reading their result (cron and internal
		// sessions) must answer a peer with a dispatch, since their content
		// would otherwise go nowhere.
		if t.IsUserFacing() {
			return nil
		}
		// A dispatched child ends its turn with plain text by design: that text
		// IS its result. Nothing forwards it; the progress scanner reports the
		// end of the turn to the session that dispatched it, which reads the
		// result from the child's session file.
		if _, isChild := session.ImmediateParentKey(t.sessionKey); isChild {
			return nil
		}
		if peerKey == "" {
			return nil
		}
		// dispatch no longer ends the turn, so a session that already answered
		// with a dispatch still gets one more LLM call and ends it with text.
		// Rejecting that text would loop until maxIterations.
		if t.hasDispatched() {
			return nil
		}
		t.SetSuppressSink()
		payload := buildCrossThreadDispatchRequiredPayload(peerKey, time.Now().In(t.location()))
		return []provider.Message{{
			Role:    "user",
			Content: payload,
			Source:  sourceCrossThreadDispatchRequired,
		}}
	})
	runCtx = provider.WithSessionKey(runCtx, t.sessionKey)
	response, err = runner.RunWithMessages(runCtx, messages)
	if richStream {
		// Turn over — even on error, so the client closes its live state.
		sink.Stream(StreamEvent{Type: sysmsg.StreamTurnEnd})
	}
	usage = runner.TotalUsage()
	providerLabel = runner.ProviderLabel()
	modelLabel = runner.ModelLabel()
	if err != nil {
		return "", nil, usage, nil, "", "", err
	}

	return response, intermediates, usage, runner.LastQuota(), providerLabel, modelLabel, nil
}

// parentSessionKey strips known sibling/fork markers from a session key.
// Returns the input unchanged if no marker matches.
func parentSessionKey(key string) string {
	if strings.HasSuffix(key, session.AudioPreviewSessionSuffix) {
		return strings.TrimSuffix(key, session.AudioPreviewSessionSuffix)
	}
	if strings.HasSuffix(key, session.ImagePreviewSessionSuffix) {
		return strings.TrimSuffix(key, session.ImagePreviewSessionSuffix)
	}
	if strings.HasSuffix(key, session.ProgressSummarySessionSuffix) {
		// Recurse: a child thread's progress sibling ({p}:threads:{id}:progresssummary)
		// must still resolve through the :threads: strip below.
		return parentSessionKey(strings.TrimSuffix(key, session.ProgressSummarySessionSuffix))
	}
	if idx := strings.Index(key, session.ForkSessionInfix); idx > 0 {
		return key[:idx]
	}
	// Subagent children ({parent}:threads:{taskID}, e.g. the delegated search
	// agent) inherit the root session's USER.md / memory/ — strip to the part
	// before the first :threads: so their memory sections resolve to the main
	// session.
	if idx := strings.Index(key, session.ThreadsSessionInfix); idx > 0 {
		return key[:idx]
	}
	return key
}

// sectionDir returns the directory to look up a per-session section entry
// (e.g. "USER.md", "memory", "heartbeat.md"). Tries own session dir first;
// if the entry is missing there, falls back to the parent session dir computed
// by stripping known sibling markers. Sibling/fork sessions thus inherit the
// parent's USER.md and memory/ without copying.
func (t *Thread) sectionDir(entry string) string {
	sessionPath, ok := t.sessionFilePath()
	if !ok {
		return ""
	}
	ownDir := filepath.Dir(sessionPath)
	if _, err := os.Stat(filepath.Join(ownDir, entry)); err == nil {
		return ownDir
	}
	parentKey := parentSessionKey(t.sessionKey)
	if parentKey == "" || parentKey == t.sessionKey {
		return ownDir
	}
	cfg := t.cfg()
	if cfg.Sessions == nil {
		return ownDir
	}
	parentDir := filepath.Dir(cfg.Sessions.PathForKey(parentKey))
	if _, err := os.Stat(filepath.Join(parentDir, entry)); err == nil {
		return parentDir
	}
	return ownDir
}

// buildUserSection resolves the per-session USER.md into a YAML-frontmattered section.
func (t *Thread) buildUserSection() string {
	dir := t.sectionDir("USER.md")
	if dir == "" {
		return ""
	}
	userPath := filepath.Join(dir, "USER.md")
	absPath, _ := filepath.Abs(userPath)

	content, err := os.ReadFile(userPath)
	if err != nil {
		return fmt.Sprintf("---\ntype: user_preference\nfile_path: %s\nprompt: %s\n---", absPath, promptHeaderUserPreference.Text())
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		return fmt.Sprintf("---\ntype: user_preference\nfile_path: %s\nprompt: %s\n---", absPath, promptHeaderUserPreference.Text())
	}
	prompt := promptHeaderUserPreference.Text()
	lineCount := strings.Count(text, "\n") + 1
	if lineCount > 200 {
		prompt += " " + promptHeaderUserPreferenceOverlong.Text()
	}
	return fmt.Sprintf("---\ntype: user_preference\nfile_path: %s\nprompt: %s\n---\n\n%s", absPath, prompt, text)
}

// buildHeartbeatSection resolves the per-session heartbeat.md into a YAML-frontmattered section.
func (t *Thread) buildHeartbeatSection() string {
	dir := t.sectionDir("heartbeat.md")
	if dir == "" {
		return ""
	}
	hbPath := filepath.Join(dir, "heartbeat.md")
	absPath, _ := filepath.Abs(hbPath)

	var body string
	if data, err := os.ReadFile(hbPath); err == nil {
		body = strings.TrimSpace(string(data))
	}

	header := fmt.Sprintf("---\ntype: heartbeat_information\nfile_path: %s\nprompt: %s\n---", absPath, promptHeaderHeartbeat.Text())
	if body == "" {
		return header
	}
	return header + "\n\n" + body
}

// clarifyMaxRunes caps the injected clarify.md. The list rides in every turn's
// system prompt, so its size is a per-turn cost: the dream skill keeps it to at
// most 5 questions, and this cap is the backstop when it does not.
const clarifyMaxRunes = 1500

// buildClarifySection resolves the per-session clarify.md, the dream's list of
// questions to put to the user when the moment fits, into a YAML-frontmattered
// section. Returns "" when the file is missing or empty. dream.md itself is NOT
// injected: it is a nightly log, and this list is the only part of it a daytime
// turn needs. An overlong file is cut at a line boundary, the header says so,
// and a Warn names the file, so the overrun is visible to both the model and
// the operator rather than silently dropped.
func (t *Thread) buildClarifySection() string {
	dir := t.sectionDir("clarify.md")
	if dir == "" {
		return ""
	}
	clarifyPath := filepath.Join(dir, "clarify.md")
	data, err := os.ReadFile(clarifyPath)
	if err != nil {
		return ""
	}
	body := strings.TrimSpace(string(data))
	if body == "" {
		return ""
	}
	absPath, _ := filepath.Abs(clarifyPath)
	prompt := promptHeaderClarify.Text()
	if total := utf8.RuneCountInString(body); total > clarifyMaxRunes {
		body = truncateAtLine(body, clarifyMaxRunes)
		prompt += " " + promptHeaderClarifyOverlong.Text()
		logger.Warn("clarify.md exceeds its injection cap; truncated", "path", absPath, "runes", total, "cap", clarifyMaxRunes)
	}
	header := fmt.Sprintf("---\ntype: to_clarify\nfile_path: %s\nprompt: %s\n---", absPath, prompt)
	return header + "\n\n" + body
}

// truncateAtLine returns the longest prefix of s holding at most maxRunes
// runes that ends at a line boundary. A single first line longer than the cap
// is cut mid-line, since returning nothing would hide the whole list.
func truncateAtLine(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	cut := string(runes[:maxRunes])
	if i := strings.LastIndex(cut, "\n"); i > 0 {
		return strings.TrimRight(cut[:i], " \t\n")
	}
	return cut
}

// buildFileTrackSection resolves the per-session file-track.md into a
// YAML-frontmattered section. Returns "" when no file-track.md exists. The
// file-track skill writes this catalog of the session's workspace files (what
// each file is and when to use it); the agent consumes it here so it knows what
// it already has on disk.
func (t *Thread) buildFileTrackSection() string {
	dir := t.sectionDir("file-track.md")
	if dir == "" {
		return ""
	}
	ftPath := filepath.Join(dir, "file-track.md")
	data, err := os.ReadFile(ftPath)
	if err != nil {
		return ""
	}
	body := strings.TrimSpace(string(data))
	if body == "" {
		return ""
	}
	absPath, _ := filepath.Abs(ftPath)
	header := fmt.Sprintf("---\ntype: file_track\nfile_path: %s\nprompt: %s\n---", absPath, promptHeaderFileTrack.Text())
	return header + "\n\n" + body
}

// buildMemoryIndexSection builds a per-session memory recall index from summarized memory files.
func (t *Thread) buildMemoryIndexSection() string {
	dir := t.sectionDir("memory")
	if dir == "" {
		return ""
	}
	memoryDir := filepath.Join(dir, "memory")
	absMemoryDir, _ := filepath.Abs(memoryDir)

	// Modtime guard: skip re-scan if directory hasn't changed since last build.
	info, err := os.Stat(memoryDir)
	if err != nil {
		return ""
	}
	t.mu.Lock()
	if t.memoryIndexCache != "" && !info.ModTime().After(t.memoryIndexModTime) {
		cached := t.memoryIndexCache
		t.mu.Unlock()
		return cached
	}
	t.mu.Unlock()

	entries, err := os.ReadDir(memoryDir)
	if err != nil {
		return ""
	}

	var items []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		f, err := os.Open(filepath.Join(memoryDir, e.Name()))
		if err != nil {
			continue
		}
		buf := make([]byte, 512)
		n, _ := f.Read(buf)
		f.Close()
		if n == 0 {
			continue
		}
		yamlBlock, _, ok := SplitFrontmatter(string(buf[:n]))
		if !ok {
			continue
		}
		summary := ExtractFrontmatterValue(yamlBlock, "summary")
		if summary == "" {
			continue
		}
		items = append(items, fmt.Sprintf("- %s: %s", filepath.Join(absMemoryDir, e.Name()), summary))
	}

	// Keep only the most recent 20 entries (filenames are YYYY-MM-DD.md, sorted ascending by ReadDir).
	if len(items) > 20 {
		items = items[len(items)-20:]
	}

	var result string
	if len(items) > 0 {
		header := fmt.Sprintf("---\ntype: memory_index\nfile_path: %s\nprompt: %s\n---", absMemoryDir, promptHeaderMemoryIndex.Text())
		result = header + "\n\n" + strings.Join(items, "\n")
	}

	t.mu.Lock()
	t.memoryIndexCache = result
	t.memoryIndexModTime = info.ModTime()
	t.mu.Unlock()

	return result
}

// isUserFacingContent returns true if the content is meaningful for the user,
// filtering out known provider-injected placeholders.
func isUserFacingContent(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	switch s {
	case "(tool call)", "(empty assistant message)":
		return false
	}
	return true
}

// ApplyCompressed returns a copy of messages with compression applied.
// - HeartbeatTrim: assistant/tool messages removed entirely; user msg passes through Compressed→Content.
// - Compressed field: Content replaced with Compressed value.
// - ReasoningTrimmed: reasoning fields cleared.
// The original session data is not modified.
func ApplyCompressed(msgs []provider.Message) []provider.Message {
	result := make([]provider.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.HeartbeatTrim {
			continue
		}
		if m.Compressed != "" {
			m.Content = m.Compressed
		}
		if m.ReasoningTrimmed {
			m.ReasoningContent = ""
			m.ReasoningDetails = provider.StripReasoningKeepSignatures(m.ReasoningDetails)
		}
		result = append(result, m)
	}
	return result
}

// ApplyCompressedMessage applies compression to a single message (content + reasoning).
func ApplyCompressedMessage(m provider.Message) provider.Message {
	if m.Compressed != "" {
		m.Content = m.Compressed
	}
	if m.ReasoningTrimmed {
		m.ReasoningContent = ""
		m.ReasoningDetails = provider.StripReasoningKeepSignatures(m.ReasoningDetails)
	}
	return m
}

// resolvedModelConfig returns the provider/model for the current turn by walking
// the typed routing rules in fixed precedence:
// session > source-specialty > agent > specialty.
// Source-specialty applies only when the turn's wake source matches a key in the
// agent's source_specialty frontmatter; it cascades (an unconfigured entry falls
// through to the agent rule, then the basic specialties, then the default).
// Returns nil when no rule matches (caller falls back to the default model).
// Uses ModelsFn for hot-reload if available, falling back to the startup snapshot.
func (t *Thread) resolvedModelConfig() *config.ModelConfig {
	// 0. Per-wake model override (dispatch subagent/fork). Highest precedence —
	// a deliberate, scoped pin for this wake only (validated at dispatch time
	// against provider key + whitelist). Bypasses all normal session/agent/
	// specialty routing. Both fields are set together; guard on both.
	if p, m := strings.TrimSpace(t.modelOverrideProvider), strings.TrimSpace(t.modelOverrideModel); p != "" && m != "" {
		return &config.ModelConfig{Provider: p, ModelType: m}
	}
	r := t.matchedModelRule()
	if r == nil || r.Executor != "" {
		// An executor rule has no native model; run() refuses the turn
		// (executorRuleConflict) before anything is sent.
		return nil
	}
	return &config.ModelConfig{Provider: r.Provider, ModelType: r.ModelType}
}

// matchedModelRule walks thread.models in precedence order and returns the
// first rule that matches this turn, native or executor, or nil for the
// default model:
//  1. session rule (exact session key)
//  2. source specialty (agent frontmatter source_specialty for this wake source)
//  3. agent rule
//  4. the agent's specialties, left to right
//
// Every step cascades past entries with no rule. An executor rule is a match
// like any other: it stops the walk, it is never skipped.
func (t *Thread) matchedModelRule() *config.ModelRule {
	cfg := t.cfg()
	rules := cfg.Models
	if cfg.ModelsFn != nil {
		rules = cfg.ModelsFn()
	}
	if len(rules) == 0 {
		return nil
	}
	if key := strings.TrimSpace(t.sessionKey); key != "" {
		if r := config.FindModelRule(rules, config.ModelRuleSession, key); r != nil {
			return r
		}
	}
	if t.Agent == nil || cfg.Agents == nil {
		return nil
	}
	def := cfg.Agents.Def(t.Agent.Name)
	if def == nil {
		return nil
	}
	if src := string(t.lastWakeSource); src != "" && len(def.SourceSpecialties) > 0 {
		for _, sp := range def.SourceSpecialties[src] {
			if sp == "" {
				continue
			}
			if r := config.FindModelRule(rules, config.ModelRuleSpecialty, sp); r != nil {
				return r
			}
		}
	}
	if r := config.FindModelRule(rules, config.ModelRuleAgent, def.Name); r != nil {
		return r
	}
	for _, sp := range def.Specialties {
		if sp == "" {
			continue
		}
		if r := config.FindModelRule(rules, config.ModelRuleSpecialty, sp); r != nil {
			return r
		}
	}
	return nil
}

// executorRuleConflict refuses a native turn whose agent thread.models routes
// to an external executor. Only a dispatched subagent/fork is bound to an
// executor; a main session (or any session that runs natively) cannot be,
// because nagobot does not control an external agent's prompt, tools,
// delivery or compaction. There is deliberately no fallback to the next rule.
func (t *Thread) executorRuleConflict() error {
	if p, m := strings.TrimSpace(t.modelOverrideProvider), strings.TrimSpace(t.modelOverrideModel); p != "" && m != "" {
		return nil
	}
	r := t.matchedModelRule()
	if r == nil || r.Executor == "" {
		return nil
	}
	agentName := ""
	if t.Agent != nil {
		agentName = t.Agent.Name
	}
	return fmt.Errorf("agent %q is routed to external executor %q by thread.models rule %s:%s, but session %s runs natively. "+
		"External executors only run dispatched subagents: nagobot cannot control an external agent's prompt, tools, delivery or compaction, so a main session cannot use one. "+
		"Dispatch this agent as a subagent, give this session another agent, or change the rule to a provider",
		agentName, r.Executor, r.Type, r.Name, t.sessionKey)
}

func noProviderMessage() string {
	return `No LLM provider configured. To get started, send:

/init --provider openrouter --model deepseek/deepseek-v4.1-flash --api-key YOUR_KEY

Supported providers: openrouter, deepseek, openai`
}

// resolvedProviderModel returns the provider and model name for the current agent.
func (t *Thread) resolvedProviderModel() (string, string) {
	cfg := t.cfg()
	if mc := t.resolvedModelConfig(); mc != nil {
		return mc.Provider, mc.ModelType
	}
	// Prefer the hot-reload view of the default so a config.yaml edit to
	// thread.provider/modelType is reflected without a restart (mirrors
	// ModelsFn). cfg.ProviderName/ModelName is a startup snapshot fallback.
	if cfg.DefaultModelFn != nil {
		if pn, mn := cfg.DefaultModelFn(); pn != "" {
			return pn, mn
		}
	}
	return cfg.ProviderName, cfg.ModelName
}

// recordTurn writes a TurnRecord to the metrics store if available.
func (t *Thread) recordTurn(metrics *ExecMetrics, providerName, modelName, agentName, source string, usage provider.Usage, isError bool) {
	cfg := t.cfg()
	if cfg.MetricsStore == nil || metrics == nil {
		return
	}
	cfg.MetricsStore.Record(monitor.TurnRecord{
		Timestamp:  metrics.TurnStart,
		DurationMs: time.Since(metrics.TurnStart).Milliseconds(),
		Provider:   providerName,
		Model:      modelName,
		Agent:      agentName,
		SessionKey: t.sessionKey,
		Source:     source,
		Iterations: metrics.Iterations,
		ToolCalls:  metrics.TotalToolCalls,
		Error:      isError,

		LastPromptTokens:     metrics.LastPromptActual,
		LastCompletionTokens: metrics.LastCompletionActual,
		LastTotalTokens:      metrics.LastTotalActual,
		LastCachedTokens:     metrics.LastCachedActual,
		LastCacheWriteTokens: metrics.LastCacheWriteActual,
		LastReasoningTokens:  metrics.LastReasoningActual,

		AccPromptTokens:     usage.PromptTokens,
		AccCompletionTokens: usage.CompletionTokens,
		AccTotalTokens:      usage.TotalTokens,
		AccCachedTokens:     usage.CachedTokens,
		AccCacheWriteTokens: usage.CacheWriteTokens,
		AccReasoningTokens:  usage.ReasoningTokens,

		EstPromptTokens:     metrics.PromptEstimated,
		EstReasoningTokens:  metrics.ReasoningEstimated,
		EstMediaImageCount:  metrics.Media.ImageCount,
		EstMediaImageTokens: metrics.Media.ImageEst,
		EstMediaAudioCount:  metrics.Media.AudioCount,
		EstMediaAudioTokens: metrics.Media.AudioEst,
		EstMediaPDFCount:    metrics.Media.PDFCount,
		EstMediaPDFTokens:   metrics.Media.PDFEst,
	})
}

// currentModelSupportsVision returns whether the current thread's model supports vision.
func (t *Thread) currentModelSupportsVision() bool {
	mc := t.resolvedModelConfig()
	if mc != nil {
		return provider.SupportsVision(mc.Provider, mc.ModelType)
	}
	cfg := t.cfg()
	return provider.SupportsVision(cfg.ProviderName, cfg.ModelName)
}

func (t *Thread) currentModelSupportsAudio() bool {
	mc := t.resolvedModelConfig()
	if mc != nil {
		return provider.SupportsAudio(mc.Provider, mc.ModelType)
	}
	cfg := t.cfg()
	return provider.SupportsAudio(cfg.ProviderName, cfg.ModelName)
}

func (t *Thread) currentModelSupportsPDF() bool {
	mc := t.resolvedModelConfig()
	if mc != nil {
		return provider.SupportsPDF(mc.Provider, mc.ModelType)
	}
	cfg := t.cfg()
	return provider.SupportsPDF(cfg.ProviderName, cfg.ModelName)
}

// keepSupportedMedia filters wake-attached media markers down to those the
// resolved model can actually consume in user content. A marker whose type the
// model does not support would be silently dropped by the provider layer (the
// `!capable` continue in toOpenAIChatMessages / toGeminiContents); we surface
// that with a Warn instead so a mis-routed media wake (e.g. an audio marker
// sent to a non-audio model) is visible, not lost without a trace.
func (t *Thread) keepSupportedMedia(markers []string) []string {
	if len(markers) == 0 {
		return nil
	}
	kept := make([]string, 0, len(markers))
	for _, raw := range markers {
		_, parsed := provider.ParseMediaMarkers(raw)
		if len(parsed) == 0 {
			logger.Warn("wake media marker malformed, dropping", "sessionKey", t.sessionKey, "marker", raw)
			continue
		}
		m := parsed[0]
		supported := true
		switch {
		case strings.HasPrefix(m.MimeType, "image/"):
			supported = t.currentModelSupportsVision()
		case strings.HasPrefix(m.MimeType, "audio/"):
			supported = t.currentModelSupportsAudio()
		case m.MimeType == "application/pdf":
			supported = t.currentModelSupportsPDF()
		default:
			supported = false
		}
		if !supported {
			logger.Warn("wake media dropped: resolved model lacks capability for this media type",
				"sessionKey", t.sessionKey, "mime", m.MimeType, "file", m.FilePath)
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

// resolveProvider returns the provider for the current agent's model type,
// falling back to the default provider via factory (re-reads config each call
// so /init changes take effect immediately).
func (t *Thread) resolveProvider() provider.Provider {
	cfg := t.cfg()

	mc := t.resolvedModelConfig()
	if mc != nil && cfg.ProviderFactory != nil {
		p, err := cfg.ProviderFactory.Create(mc.Provider, mc.ModelType)
		if err == nil {
			return p
		}
		logger.Warn("failed to create provider, using default", "agent", t.Agent.Name, "model", mc.ModelType, "err", err)
	}

	// Always try factory for default provider (picks up config changes).
	if cfg.ProviderFactory != nil {
		p, err := cfg.ProviderFactory.Create("", "")
		if err == nil {
			return p
		}
	}

	return t.provider
}

// toolsForTurn returns the thread's tool registry, or an empty registry when the
// active agent declares disable_tools in its frontmatter (e.g. pre-think,
// media-preview). An empty registry means no tools are sent to the provider, the
// {{TOOLS}} placeholder is empty, and tool-def tokens are zero for this turn.
func (t *Thread) toolsForTurn() *tools.Registry {
	cfg := t.cfg()
	if t.Agent != nil && cfg.Agents != nil {
		if def := cfg.Agents.Def(t.Agent.Name); def != nil && def.DisableTools {
			return tools.NewRegistry()
		}
	}
	return t.tools
}

func (t *Thread) buildTools() *tools.Registry {
	cfg := t.cfg()
	reg := tools.NewRegistry()
	if cfg.Tools != nil {
		reg = cfg.Tools.Clone()
	}

	providerName, modelName := cfg.ProviderName, cfg.ModelName
	if mc := t.resolvedModelConfig(); mc != nil {
		providerName, modelName = mc.Provider, mc.ModelType
	}

	var logsDir string
	if cd, err := config.ConfigDir(); err == nil {
		logsDir = filepath.Join(cd, "logs")
	}

	reg.Register(&tools.HealthTool{
		Workspace:    cfg.Workspace,
		SessionsRoot: cfg.SessionsDir,
		SkillsRoot:   cfg.SkillsDir,
		LogsDir:      logsDir,
		ProviderName: providerName,
		ModelName:    modelName,
		ChannelsFn:   cfg.HealthChannelsFn,
		ThreadsListFn: func() []tools.ThreadInfo {
			return t.mgr.ListThreads()
		},
		CtxFn: func() tools.HealthRuntimeContext {
			sessionPath, _ := t.sessionFilePath() // ok ignored: empty path is acceptable
			t.mu.Lock()
			agentName := ""
			if t.Agent != nil {
				agentName = t.Agent.Name
			}
			t.mu.Unlock()
			pn, mn := t.resolvedProviderModel()
			return tools.HealthRuntimeContext{
				ThreadID:     t.id,
				AgentName:    agentName,
				SessionKey:   t.sessionKey,
				SessionFile:  sessionPath,
				ProviderName: pn,
				ModelName:    mn,
			}
		},
	})

	reg.Register(tools.NewDispatchTool(t))

	return reg
}

func (t *Thread) loadSession() *session.Session {
	cfg := t.cfg()
	if cfg.Sessions == nil || strings.TrimSpace(t.sessionKey) == "" {
		return nil
	}

	loadedSession, err := cfg.Sessions.Reload(t.sessionKey)
	if err != nil {
		logger.Warn("failed to load session", "key", t.sessionKey, "err", err)
		return nil
	}
	return loadedSession
}

func (t *Thread) buildSkillsSection() string {
	cfg := t.cfg()
	if cfg.Skills == nil || strings.TrimSpace(cfg.SkillsDir) == "" {
		return ""
	}

	// Load user first, then built-in (built-in overrides stale user copies on name conflict).
	dirs := []string{cfg.SkillsDir}
	if cfg.BuiltinSkillsDir != "" {
		dirs = append(dirs, cfg.BuiltinSkillsDir)
	}
	if err := cfg.Skills.ReloadFromDirectories(dirs...); err != nil {
		logger.Warn("failed to reload skills", "dirs", dirs, "err", err)
	}
	return cfg.Skills.BuildPromptSection()
}
