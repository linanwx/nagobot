package thread

import (
	"context"
	"fmt"
	"github.com/linanwx/nagobot/prompts"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/thread/msg"
)

const (
	compressKeepAssistants = 3    // protect last N assistant turns
	softTrimHeadRunes      = 1500 // runes kept from start of result
	softTrimTailRunes      = 1500 // runes kept from end of result

	compressExpireAge = 2 * time.Hour // unified age threshold for tier-1 compression
)

// runeHead returns the first n runes of s. If s has fewer than n runes, returns s unchanged.
func runeHead(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// runeTail returns the last n runes of s. If s has fewer than n runes, returns s unchanged.
func runeTail(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[len(runes)-n:])
}

// runeLen returns the number of runes in s.
func runeLen(s string) int {
	return len([]rune(s))
}

// runCompressionScan scans idle threads and applies the appropriate compression tier:
//   - Tier 1 and lossy (idle ≥60min): mechanical rewrites, only once the prompt
//     cache is cold (see tier1IdleMin)
//   - Tier 2 (same idle, >50% tokens after Tier 1): AI-driven silent compression
//     via context-ops skill
//
// Idle is measured from lastActiveAt — the thread's own last turn (user OR
// system) — not lastUserActiveAt. So the scan only fires once a session has
// genuinely been quiet for a while, and system-only sessions (pre-think/
// media-preview) get a real "quiet for N min" clock instead of one frozen at thread
// creation (which used to wipe them on the next tick). Sessions that stay busy
// with system turns never go idle here; their token pressure is handled at
// turn-end by Tier 3 instead.
func (m *Manager) runCompressionScan() {
	cfg := m.cfg
	if cfg.Sessions == nil || cfg.ContextWindowTokens <= 0 {
		return
	}

	type candidate struct {
		key  string
		idle time.Duration
	}

	m.mu.Lock()
	var candidates []candidate
	now := time.Now()
	for key, t := range m.threads {
		idle := now.Sub(t.lastActiveAt)
		if t.state == threadIdle && idle >= tier1IdleMin {
			candidates = append(candidates, candidate{key: key, idle: idle})
		}
	}
	m.mu.Unlock()

	if len(candidates) == 0 {
		return
	}

	for _, c := range candidates {
		// Tier 1 runs first (mechanical, idempotent, cheap).
		m.tryTier1Compress(c.key)
		// Tier-lossy runs next for agents that opt into slide_window — hard-deletes
		// old history to keep simple writing models off Tier 2/3. (stateless is
		// handled at turn-start, not here.)
		m.tryTierLossyCompress(c.key)
		// Tier 2 runs additionally when idle long enough and tokens exceed threshold.
		if c.idle >= tier2IdleMin {
			m.tryTier2Compress(c.key)
		}
	}
}

// tryTier1Compress performs mechanical compression on an idle session.
// No token threshold — runs once the session has been idle for tier1IdleMin.
func (m *Manager) tryTier1Compress(sessionKey string) {
	cfg := m.cfg
	sess, err := cfg.Sessions.Reload(sessionKey)
	if err != nil {
		logger.Debug("tier1 compress: failed to load session", "sessionKey", sessionKey, "err", err)
		return
	}
	if len(sess.Messages) == 0 {
		return
	}

	modified, newMessages := compressTier1(sess.Messages, compressKeepAssistants)
	if !modified {
		return
	}

	sess.Messages = newMessages
	if err := cfg.Sessions.Save(sess); err != nil {
		logger.Warn("tier1 compress: save failed", "sessionKey", sessionKey, "err", err)
		return
	}

	logger.Info("tier1 compress: compression applied",
		"sessionKey", sessionKey,
		"messageCount", len(newMessages),
	)
}

// tryTier2Compress wakes an idle session to run AI-driven compression once it
// exceeds the Tier 2 token threshold. Scan-driven (idle ≥ tier2IdleMin).
func (m *Manager) tryTier2Compress(sessionKey string) { m.tryAICompress(sessionKey, false) }

// tryTier3Compress wakes a session to run AI-driven compression once it exceeds
// the higher Tier 3 threshold. Called at turn-end so an actively growing session
// compacts in a separate background turn instead of injecting a compression
// reminder into the user's next turn.
func (m *Manager) tryTier3Compress(sessionKey string) { m.tryAICompress(sessionKey, true) }

// tryAICompress silently enqueues a WakeCompression turn when the session's
// estimated tokens exceed the selected reserve threshold. tier3 selects the
// higher-usage WarnToken reserve; otherwise the Tier 2 reserve is used.
func (m *Manager) tryAICompress(sessionKey string, tier3 bool) {
	cfg := m.cfg
	// An external agent keeps and compacts its own context; nagobot's copy
	// of the session is a record, and a compression wake would be sent to
	// the agent as a task.
	if m.isExternalSession(sessionKey) {
		return
	}

	sess, err := cfg.Sessions.Reload(sessionKey)
	if err != nil || len(sess.Messages) == 0 {
		return
	}

	// Capture thread state under lock, then release for expensive token estimation.
	m.mu.Lock()
	t, ok := m.threads[sessionKey]
	if !ok || t.state != threadIdle {
		m.mu.Unlock()
		return
	}
	toolDefs := t.tools.Defs()
	m.mu.Unlock()
	t.mu.Lock()
	systemPromptTokens := t.lastSystemPromptTokens
	t.mu.Unlock()

	// Size the request the context trim will see: the system prompt counts.
	// Without it a session with a large prompt (file-track, memory index,
	// USER.md) can sit past the trim line while looking under both Tier 2 and
	// Tier 3, and the trim then flips the request head on and off, missing the
	// prefix cache each time. Zero before the thread has run a turn.
	tokens := RequestTokens(systemPromptTokens, EstimateToolDefsTokens(toolDefs), sess.Messages)
	ct := t.contextBudget()
	effectiveWindow := ct.ContextWindow
	reserve := ct.Tier2Token
	label := "tier2"
	if tier3 {
		reserve = ct.WarnToken
		label = "tier3"
	}
	threshold := effectiveWindow - reserve
	if tokens < threshold {
		return
	}

	// Re-acquire lock for cooldown checks and state mutation.
	m.mu.Lock()
	if t.state != threadIdle {
		m.mu.Unlock()
		return
	}
	// Skip if compression succeeded recently (10 min cooldown).
	if !t.lastCompressedAt.IsZero() && time.Since(t.lastCompressedAt) < 10*time.Minute {
		m.mu.Unlock()
		return
	}
	// Skip if an attempt was enqueued recently (2 min cooldown to avoid duplicate enqueue).
	if !t.lastCompressAttemptAt.IsZero() && time.Since(t.lastCompressAttemptAt) < 2*time.Minute {
		m.mu.Unlock()
		return
	}
	t.lastCompressAttemptAt = time.Now()
	m.mu.Unlock()

	sessionPath := cfg.Sessions.PathForKey(sessionKey)
	instruction := msg.BuildSystemMessage("compression_maintenance", map[string]string{
		"session_key":      sessionKey,
		"session_file":     sessionPath,
		"estimated_tokens": fmt.Sprintf("%d", tokens),
		"context_window":   fmt.Sprintf("%d", effectiveWindow),
		"usage_ratio":      fmt.Sprintf("%.2f", float64(tokens)/float64(effectiveWindow)),
	}, "") // the instructions are the wake's action (wake/compression.md), which Tier 1 strips from old turns

	t.Enqueue(&WakeMessage{
		Source:  WakeCompression,
		Message: instruction,
		Sinks: NewSinks(SessionSink{
			Label: "maintenance task, response will not be delivered to any user",
			Send:  func(_ context.Context, _ string) error { return nil },
		}),
	})

	logger.Info(label+" compress: AI compression wake enqueued",
		"sessionKey", sessionKey,
		"tokens", tokens,
		"threshold", threshold,
	)
}

// CompressTier1 applies Tier 1 with the standard protection window. Used by
// the compress-session command so the tail it keeps is Tier 1 processed.
func CompressTier1(messages []provider.Message) (bool, []provider.Message) {
	return compressTier1(messages, compressKeepAssistants)
}

// compressTier1 performs unified mechanical compression on all message types.
// Results are always written to Compressed; Content is never modified.
// Always recomputes from original Content (idempotent — same Content → same Compressed).
func compressTier1(messages []provider.Message, keepLastAssistants int) (bool, []provider.Message) {
	// Find protection boundary: walk backward, count assistant turns.
	protectFrom := len(messages)
	assistantsSeen := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" {
			assistantsSeen++
			if assistantsSeen >= keepLastAssistants {
				protectFrom = i
				break
			}
		}
	}

	modified := false
	result := make([]provider.Message, len(messages))
	copy(result, messages)

	for i := 0; i < protectFrom; i++ {
		m := &result[i]

		// Skip messages marked as no-trim (e.g. compression summary tool results).
		if m.SkipTrim {
			continue
		}
		// Skip messages already marked by the heartbeat/progress trim pass.
		if m.HeartbeatTrim || (m.Role == "user" && (strings.HasPrefix(m.Compressed, "[heartbeat ") || strings.HasPrefix(m.Compressed, "[progress "))) {
			continue
		}

		var newCompressed string

		switch m.Role {
		case "tool":
			newCompressed = computeToolCompressed(m)
		case "user":
			if strings.HasPrefix(m.Content, "---\n") {
				newCompressed = computeWakeCompressed(m)
			}
		case "assistant":
			// Mark old reasoning for send-time exclusion (original data preserved).
			// Uses its own flag (ReasoningTrimmed) instead of Compressed, so skip
			// the newCompressed check below to avoid accidentally clearing Compressed.
			if !m.ReasoningTrimmed &&
				(m.ReasoningContent != "" || len(m.ReasoningDetails) > 0) &&
				!m.Timestamp.IsZero() && time.Since(m.Timestamp) > compressExpireAge {
				m.ReasoningTrimmed = true
				modified = true
			}
			continue
		}

		if newCompressed != m.Compressed {
			m.Compressed = newCompressed
			modified = true
		}
	}

	// Mark entire silent heartbeat/progress turns for send-time removal.
	// Independent of protectFrom — heartbeat noise is never worth protecting.
	// Not time-gated inside markHeartbeatTurns; it runs whenever Tier 1 does.
	if markHeartbeatTurns(result) {
		modified = true
	}

	return modified, result
}

// markHeartbeatTurns scans for heartbeat turns that can be collapsed to markers.
// A "turn" = user message + all subsequent assistant/tool messages until next user msg.
// No protectFrom boundary and no age gate of its own: every qualifying turn is
// trimmed on the next Tier 1 run, since users never see them and leaving them
// risks the AI treating user messages as responses to heartbeat actions. Tier 1
// itself only runs after tier1IdleMin of idleness, so during a live
// conversation these turns stay in the request; trimming them earlier would
// rewrite sent history and cost a prompt-cache miss.
// Returns true if any messages were newly marked.
func markHeartbeatTurns(messages []provider.Message) bool {
	modified := false
	i := 0
	for i < len(messages) {
		if messages[i].Role != "user" {
			i++
			continue
		}

		// Both heartbeat and progress turns are user-invisible system noise
		// and are trimmed immediately (no protectFrom boundary, no time gate)
		// when they carried no value.
		source := messages[i].Source
		trimType := ""
		switch {
		case strings.HasPrefix(source, "heartbeat"):
			trimType = "heartbeat"
		case strings.HasPrefix(source, "progress"):
			trimType = "progress"
		default:
			i++
			continue
		}

		// Find turn boundary: next user message or end of slice.
		turnEnd := i + 1
		for turnEnd < len(messages) && messages[turnEnd].Role != "user" {
			turnEnd++
		}

		var shouldTrim bool
		if trimType == "progress" {
			shouldTrim = isBareSilentDispatchTurn(messages[i:turnEnd])
		} else {
			shouldTrim = isHeartbeatSkipTurn(messages[i:turnEnd])
		}

		if !shouldTrim {
			i = turnEnd
			continue
		}

		// User message: set Compressed to a short marker.
		ts := messages[i].Timestamp.Format("15:04")
		marker := fmt.Sprintf("[%s at %s — trimmed]", trimType, ts)
		if marker != messages[i].Compressed {
			messages[i].Compressed = marker
			modified = true
		}

		// Assistant/tool messages: mark for send-time removal.
		for j := i + 1; j < turnEnd; j++ {
			if !messages[j].HeartbeatTrim {
				messages[j].HeartbeatTrim = true
				modified = true
			}
		}

		i = turnEnd
	}
	return modified
}

// dispatchDeliveredRe matches a dispatch tool result whose sends went out. It
// accepts both the YAML frontmatter the tool emits and the JSON shape older
// session entries carry.
var dispatchDeliveredRe = regexp.MustCompile(`"?outcome"?\s*:\s*"?(delivered|partial-failure)\b`)

// isBareSilentDispatchTurn reports whether a progress turn's whole response
// was one direct dispatch({}): a single assistant message with no text whose
// only tool call is dispatch, answered by a turn-terminated-silent result.
// Anything more (text, another tool, a read of the child's session, a dispatch
// that spawns or steers more subagents) means the model acted on the event,
// and the turn is kept. A turn_ended notice does not mark the end of the
// model's handling: answering it often means dispatching the next subagent,
// whose own progress wakes follow. So the rule looks at what the model did,
// never at the wake's kind or wording.
func isBareSilentDispatchTurn(turn []provider.Message) bool {
	if len(turn) != 3 {
		return false
	}
	a, r := &turn[1], &turn[2]
	if a.Role != "assistant" || strings.TrimSpace(a.Content) != "" ||
		len(a.ToolCalls) != 1 || a.ToolCalls[0].Function.Name != "dispatch" {
		return false
	}
	return r.Role == "tool" && r.Name == "dispatch" &&
		r.ToolCallID == a.ToolCalls[0].ID &&
		strings.Contains(r.Content, "turn-terminated-silent")
}

// isHeartbeatSkipTurn returns true if a heartbeat turn should be trimmed.
// A turn is trimmed when it ended silently via dispatch({}) (outcome:
// "turn-terminated-silent") and delivered nothing on the way. dispatch no
// longer ends the turn, so a turn can route work with a delivering dispatch
// and then end with dispatch({}); that turn did something and is kept. Silent
// turns are noise: any valuable findings should already be persisted to
// heartbeat.md by the reflect/act skills.
func isHeartbeatSkipTurn(turnMessages []provider.Message) bool {
	silent := false
	for i := range turnMessages {
		m := &turnMessages[i]
		if m.Role != "tool" || m.Name != "dispatch" {
			continue
		}
		switch {
		case strings.Contains(m.Content, "turn-terminated-silent"):
			silent = true
		case dispatchDeliveredRe.MatchString(m.Content):
			return false
		}
	}
	return silent
}

// computeToolCompressed returns the Compressed value for a tool message.
// Returns "" if no compression is needed.
//
// Skill results are trimmed purely on age (2h threshold), NOT on
// "same skill loaded again later". The latter caused deep prefix-cache
// drift: a fresh skill call would retroactively compress an arbitrarily
// old copy, invalidating every prefix hash after that position.
func computeToolCompressed(m *provider.Message) string {
	// A bound context file the model holds is exempt: rewritten, it would
	// still look like a complete read while the model holds only part of it.
	// It leaves the history only with its whole turn (Tier 2/3, the trim).
	if ctxfiles.IsViewResult(m.Content) {
		return ""
	}
	if m.Name == "use_skill" {
		skillName := extractSkillName(m.Content)
		if skillName == "" {
			return ""
		}
		// Expired: older than compressExpireAge → header-only, with reload hint.
		if !m.Timestamp.IsZero() && time.Since(m.Timestamp) > compressExpireAge {
			return marshalCompressed(compressedHeader{
				Compressed: "use_skill", Skill: skillName,
				Original: len(m.Content), Outdated: true,
			}, "[compressed — call use_skill to reload if needed]")
		}
		return ""
	}
	// Expired: stale tool results → header-only after compressExpireAge.
	// read_file content may be outdated; web results are certainly stale.
	if expiredToolHeaderOnly[m.Name] && !m.Timestamp.IsZero() && time.Since(m.Timestamp) > compressExpireAge {
		return marshalCompressed(compressedHeader{
			Compressed: m.Name, Original: len(m.Content), Outdated: true,
		}, "[compressed — call "+m.Name+" again to get fresh content if needed]")
	}
	if runeLen(m.Content) <= softTrimHeadRunes+softTrimTailRunes || strings.Contains(m.Content, "<<media:") {
		return ""
	}
	return softTrimWithHint(m.Content, m.Name, m.ID)
}

// expiredToolHeaderOnly lists tools whose results should be compressed to
// header-only after compressExpireAge (2h). These tools return content that
// becomes stale over time (file may change, web results outdated).
var expiredToolHeaderOnly = map[string]bool{
	"read_file":  true,
	"web_fetch":  true,
	"web_search": true,
	"grep":       true,
	"health":     true,
}

// computeWakeCompressed returns the Compressed value for a user message with
// wake YAML frontmatter. Strips redundant fields (thread/session/delivery/
// action) and compresses large system-sender bodies. Returns "" if no
// compression is needed.
//
// All YAML manipulation goes through msg.* helpers (yaml.Node round-trip).
// Multi-line block scalars (e.g. `action: |-`) and nested frontmatter in the
// body are handled correctly; key order is preserved for prefix-cache
// stability.
func computeWakeCompressed(m *provider.Message) string {
	mapping, body, ok := msg.ParseFrontmatter(m.Content)
	if !ok {
		return ""
	}

	sender := msg.LookupScalar(mapping, "sender")
	msg.DropKeys(mapping, wakeTrimKeys)

	bodyRuneLen := runeLen(body)
	bodyTrimmable := sender == "system" &&
		bodyRuneLen > softTrimHeadRunes+softTrimTailRunes &&
		!strings.Contains(body, "<<media:")

	if bodyTrimmable {
		n := bodyRuneLen
		trimmed := n - softTrimHeadRunes - softTrimTailRunes
		hint := buildRecoveryHint(m.ID)
		compressedBody := runeHead(body, softTrimHeadRunes) + "\n\n" + hint + "\n\n" + runeTail(body, softTrimTailRunes)

		msg.AppendScalarPair(mapping, "compressed", "true")
		msg.AppendScalarPair(mapping, "original", strconv.Itoa(n))
		msg.AppendScalarPair(mapping, "trimmed", strconv.Itoa(trimmed))

		result := msg.BuildFrontmatter(mapping, compressedBody)
		// Accept body-trim only if it actually shrinks by ≥5%.
		if len(result) < int(float64(len(m.Content))*0.95) {
			return result
		}
		// Roll back the appended fields and fall through to wake-trim only.
		mapping.Content = mapping.Content[:len(mapping.Content)-6]
	}

	rebuilt := msg.BuildFrontmatter(mapping, body)
	if rebuilt == m.Content {
		return ""
	}
	return rebuilt
}

// wakeTrimKeys are the wake YAML frontmatter fields stripped from older messages.
var wakeTrimKeys = map[string]bool{
	"thread": true, "session": true, "session_dir": true, "delivery": true, "action": true, "agent": true,
	"supports_vision": true, "supports_audio": true, "supports_pdf": true,
	"context_files": true,
}

// SplitFrontmatter is a re-export of msg.SplitFrontmatter so existing callers
// importing the thread package keep working. New code SHOULD import msg
// directly.
func SplitFrontmatter(content string) (yamlBlock, body string, ok bool) {
	return msg.SplitFrontmatter(content)
}

// ExtractFrontmatterValue is a re-export of msg.ExtractFrontmatterValue.
func ExtractFrontmatterValue(yamlBlock, key string) string {
	return msg.ExtractFrontmatterValue(yamlBlock, key)
}

// buildRecoveryHint builds the hint embedded in every compressed message,
// pointing at the original content (notices/compressed*). It rides along in
// every compressed message, so the text stays short; the session-ops skill
// carries the actual recovery recipes.
func buildRecoveryHint(messageID string) string {
	if messageID == "" {
		return promptCompressed.Text()
	}
	return promptCompressedWithID.Render(prompts.Vars{"MESSAGE_ID": messageID})
}

// softTrimWithHint applies head+hint+tail compression and returns a Compressed value.
// Only compresses when the result is at least 5% smaller than the original.
func softTrimWithHint(content, name, messageID string) string {
	n := runeLen(content)
	if n <= softTrimHeadRunes+softTrimTailRunes {
		return ""
	}
	head := runeHead(content, softTrimHeadRunes)
	tail := runeTail(content, softTrimTailRunes)
	trimmed := n - softTrimHeadRunes - softTrimTailRunes
	hint := buildRecoveryHint(messageID)
	result := marshalCompressed(compressedHeader{
		Compressed: name, Original: n, Trimmed: trimmed,
	}, head+"\n\n"+hint+"\n\n"+tail)
	// Skip if compression didn't shrink by at least 5%.
	if len(result) >= int(float64(len(content))*0.95) {
		return ""
	}
	return result
}

// compressedHeader is the YAML frontmatter for compressed tool results.
type compressedHeader struct {
	Compressed string `yaml:"compressed"`
	Skill      string `yaml:"skill,omitempty"`
	Original   int    `yaml:"original"`
	Trimmed    int    `yaml:"trimmed,omitempty"`
	Outdated   bool   `yaml:"outdated,omitempty"`
}

// marshalCompressed builds a YAML-frontmatter compressed marker with optional body.
// Output format: `---\n<yaml>\n---\n` for empty body, `---\n<yaml>\n---\n\n<body>` otherwise.
func marshalCompressed(h compressedHeader, body string) string {
	mapping, ok := msg.EncodeMapping(h)
	if !ok {
		return ""
	}
	bodyText := ""
	if body != "" {
		bodyText = "\n" + body
	}
	return msg.BuildFrontmatter(mapping, bodyText)
}

// extractSkillName parses the skill name from a use_skill result's YAML frontmatter.
func extractSkillName(content string) string {
	return msg.ExtractFrontmatterValueFromContent(content, "skill")
}

// tryTierLossyCompress hard-trims session history for agents that opted into
// tier_lossy_mode: slide_window. Runs after Tier 1 in the compression scan.
// Unlike Tier 0 (ephemeral) or Tier 1 (sets Compressed field without deletion),
// this physically deletes old messages from disk. The stateless mode is NOT
// handled here — it clears at turn-start (see clearIfStateless in run.go).
func (m *Manager) tryTierLossyCompress(sessionKey string) {
	cfg := m.cfg
	if m.isExternalSession(sessionKey) {
		return
	}
	if cfg.Agents == nil {
		return
	}

	m.mu.Lock()
	t, ok := m.threads[sessionKey]
	if !ok || t.state != threadIdle {
		m.mu.Unlock()
		return
	}
	agentName := ""
	if t.Agent != nil {
		agentName = t.Agent.Name
	}
	m.mu.Unlock()
	if agentName == "" {
		return
	}

	def := cfg.Agents.Def(agentName)
	if def == nil || def.TierLossyMode == "" {
		return
	}

	// stateless is handled at turn-start (clearIfStateless in run.go); the idle
	// scan only applies slide_window trimming.
	if def.TierLossyMode != "slide_window" {
		return
	}

	sess, err := cfg.Sessions.Reload(sessionKey)
	if err != nil || sess == nil || len(sess.Messages) == 0 {
		return
	}

	trimmed := applySlideWindow(sess.Messages, def.TierLossyKeep)
	if len(trimmed) == len(sess.Messages) {
		return
	}

	dropped := len(sess.Messages) - len(trimmed)
	sess.Messages = trimmed
	if err := cfg.Sessions.Save(sess); err != nil {
		logger.Warn("tier-lossy compress: save failed", "sessionKey", sessionKey, "err", err)
		return
	}

	logger.Info("tier-lossy compress applied",
		"sessionKey", sessionKey,
		"agent", agentName,
		"mode", def.TierLossyMode,
		"keep", def.TierLossyKeep,
		"dropped", dropped,
		"remaining", len(trimmed),
	)
}

// applySlideWindow trims history with hysteresis: the cut runs only when the
// session has accumulated at least 2*keepTurns non-injected user turns, and
// when it runs it keeps the most recent keepTurns turns (dropping the older
// half). Between cuts, history is left untouched so the prompt prefix stays
// byte-identical across calls — providers' prefix caches stay hot for
// keepTurns turns at a stretch instead of being invalidated every turn.
//
// The cut always lands on a non-injected user message, so tool_call/tool pairs
// within any retained turn are preserved atomically. Orphan tool messages that
// might precede the cut (from an in-flight turn that was never persisted) are
// scrubbed downstream by provider.SanitizeMessages before the LLM request.
func applySlideWindow(messages []provider.Message, keepTurns int) []provider.Message {
	if keepTurns <= 0 || len(messages) == 0 {
		return messages
	}

	// Single pass from the end: stop as soon as we've counted 2*keepTurns user
	// turns (the hysteresis threshold) — at that point cutIdx is already
	// pinned at the keepTurns-th from the end, so we have everything needed.
	// For long sessions this caps the scan at ~2*keepTurns user turns instead
	// of a full O(len(messages)) walk on every compression run.
	totalUserTurns := 0
	cutIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "user" || IsInjectedUserMessage(messages[i].Content) {
			continue
		}
		totalUserTurns++
		if totalUserTurns == keepTurns {
			cutIdx = i
		}
		if totalUserTurns == 2*keepTurns {
			break
		}
	}

	// Hysteresis: only trim when count is at least 2*keepTurns, otherwise leave
	// the history alone to preserve prefix-cache stability.
	if totalUserTurns < 2*keepTurns {
		return messages
	}
	if cutIdx <= 0 {
		return messages
	}
	return messages[cutIdx:]
}

// IsInjectedUserMessage reports whether a user message was injected mid-turn
// (marked via `injected: true` in YAML frontmatter by markInjected).
func IsInjectedUserMessage(content string) bool {
	return msg.IsInjectedUserMessage(content)
}
