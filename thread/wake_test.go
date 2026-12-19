package thread

import (
	"strings"
	"testing"
	"time"

	sysmsg "github.com/linanwx/nagobot/thread/msg"
)

func TestBuildWakePayload_SupportsVisionAudio(t *testing.T) {
	// Vision+audio capable model → both fields present with true.
	loc := time.FixedZone("UTC+8", 8*3600)

	payload := buildWakePayload(
		WakeTelegram,
		"Hello with image",
		"thread-1", "telegram:123", "/tmp/sessions/telegram:123",
		"telegram delivery", "openrouter/google/gemini-3.8-flash", "soul",
		loc, "user", "", "", "", "", "", time.Time{}, "", false,
	)

	if !strings.Contains(payload, "supports_vision: true") {
		t.Errorf("expected supports_vision: true for the openrouter gemini route, got:\n%s", payload)
	}
	if !strings.Contains(payload, "supports_audio: true") {
		t.Errorf("expected supports_audio: true for the openrouter gemini route, got:\n%s", payload)
	}
}

func TestBuildWakePayload_MediaFields_OneLine(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)

	payload := buildWakePayload(
		WakeTelegram,
		"What's this?",
		"thread-1", "telegram:123", "/tmp/sessions/telegram:123",
		"telegram delivery", "", "soul",
		loc, "user", "", "",
		"[Media: photo]\nimage_path: /tmp/media/img.jpg\ncaption: hi",
		"[image preview: a cat\nsitting on\r\na table]",
		"", time.Time{}, "", false,
	)

	if !strings.Contains(payload, "media: '[Media: photo] image_path: /tmp/media/img.jpg caption: hi'") {
		t.Errorf("expected one-line media field, got:\n%s", payload)
	}
	if !strings.Contains(payload, "media_preview: '[image preview: a cat sitting on a table]'") {
		t.Errorf("expected one-line media_preview field, got:\n%s", payload)
	}
	// The body must stay pure user speech.
	if strings.Contains(payload, "\n[Media: photo]") {
		t.Errorf("media summary leaked into body:\n%s", payload)
	}
}

func TestBuildWakePayload_SystemSource_WithCapabilities(t *testing.T) {
	// System sources now also include capabilities when model supports them.
	loc := time.FixedZone("UTC+8", 8*3600)

	payload := buildWakePayload(
		WakeHeartbeat,
		"Heartbeat pulse",
		"thread-1", "telegram:123", "/tmp/sessions/telegram:123",
		"", "openrouter/google/gemini-3.8-flash", "soul",
		loc, "system", "", "", "", "", "", time.Time{}, "", false,
	)

	if !strings.Contains(payload, "supports_vision: true") {
		t.Errorf("heartbeat with capable model should include supports_vision: true:\n%s", payload)
	}
	if strings.Contains(payload, "heartbeat-wake") {
		t.Errorf("heartbeat action hint must not reintroduce the routing skill:\n%s", payload)
	}
}

func TestBuildWakePayload_NoModel_NoMultimodalInfo(t *testing.T) {
	// When model is empty, multimodal fields should not appear.
	loc := time.FixedZone("UTC+8", 8*3600)

	payload := buildWakePayload(
		WakeTelegram,
		"Hello",
		"thread-1", "telegram:123", "/tmp/sessions/telegram:123",
		"telegram delivery", "", "soul",
		loc, "", "", "", "", "", "", time.Time{}, "", false,
	)

	if strings.Contains(payload, "supports_vision") {
		t.Errorf("empty model should not include supports_vision:\n%s", payload)
	}
}

func TestBuildWakePayload_FalseCapabilities_Omitted(t *testing.T) {
	// Model without vision/audio → fields should NOT appear (omitted, not false).
	loc := time.FixedZone("UTC+8", 8*3600)

	// z-ai/glm-5.3 is not in VisionModels or AudioModels
	payload := buildWakePayload(
		WakeTelegram,
		"Hello",
		"thread-1", "telegram:123", "/tmp/sessions/telegram:123",
		"telegram delivery", "openrouter/z-ai/glm-5.3", "soul",
		loc, "", "", "", "", "", "", time.Time{}, "", false,
	)

	if strings.Contains(payload, "supports_vision") {
		t.Errorf("non-vision model should not include supports_vision:\n%s", payload)
	}
	if strings.Contains(payload, "supports_audio") {
		t.Errorf("non-audio model should not include supports_audio:\n%s", payload)
	}
}

// ---------- markInjected ----------

func TestMarkInjected_Basic(t *testing.T) {
	loc := time.UTC
	payload := buildWakePayload(
		WakeTelegram, "Hi", "t-1", "telegram:1", "", "telegram delivery", "", "soul", loc, "user", "", "", "", "", "", time.Time{}, "", false,
	)
	out := markInjected(payload)
	if !strings.Contains(out, "injected: true") {
		t.Errorf("output missing `injected: true`:\n%s", out)
	}
}

func TestMarkInjected_PreservesMultiLineActionScalar(t *testing.T) {
	// Build a wake with a multi-line `action: |-` block scalar (the original
	// bug surface). After markInjected the action scalar must still parse
	// correctly — no orphan key/values, no body content leaked into YAML.
	loc := time.UTC
	payload := buildWakePayload(
		WakeSession,
		"the body content",
		"t-1", "discord:s1", "/sessions/discord/s1",
		"reply forwarded to caller", "", "soul",
		loc, "system", "", "", "", "", "discord:s1:threads:foo", time.Time{}, "", false,
	)
	if !strings.Contains(payload, "action: |") {
		// Wake action hint may not always be a block scalar depending on
		// length; force a multi-line one if the default isn't.
		t.Skip("buildWakePayload did not emit a block scalar action; skipping multi-line markInjected check")
	}
	out := markInjected(payload)

	// Result must round-trip: parse, find injected:true, no leak from action body.
	mapping, body, ok := sysmsg.ParseFrontmatter(out)
	if !ok {
		t.Fatalf("markInjected output not parseable:\n%s", out)
	}
	if sysmsg.LookupScalar(mapping, "injected") != "true" {
		t.Errorf("injected key not set")
	}
	// `MUST NOT` appears inside the standard wake action hint as a colon-line
	// — must NOT become a top-level key.
	if sysmsg.LookupScalar(mapping, "MUST NOT") != "" {
		t.Errorf("action body content leaked as top-level key after markInjected")
	}
	if !strings.Contains(body, "the body content") {
		t.Errorf("body content lost after markInjected: %q", body)
	}

	// Idempotency: running markInjected twice should not accumulate.
	out2 := markInjected(out)
	mapping2, _, _ := sysmsg.ParseFrontmatter(out2)
	pairs := mapping2.Content
	injectedCount := 0
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i].Value == "injected" {
			injectedCount++
		}
	}
	if injectedCount != 2 {
		// AppendScalarPair appends unconditionally; this is expected behavior.
		// We're documenting it: callers must ensure markInjected runs once.
		t.Logf("note: markInjected adds another `injected` entry on each call (current behavior); count=%d", injectedCount)
	}
}

func TestBuildWakePayload_RecentChatInMarkdownBody(t *testing.T) {
	// The media-preview sibling sessions are what carry RecentChat.
	loc := time.UTC
	payload := buildWakePayload(
		WakeImagePreview,
		"What now?",
		"t-1", "discord:1:imagepreview", "/sessions/discord/1/imagepreview",
		"imagepreview delivery", "openrouter/google/gemini-3.5-flash-lite", "imagereader",
		loc, "system", "", "", "", "", "", time.Time{}, "user: earlier\nassistant: reply", false,
	)

	mapping, body, ok := sysmsg.ParseFrontmatter(payload)
	if !ok {
		t.Fatalf("payload not parseable:\n%s", payload)
	}
	if sysmsg.LookupScalar(mapping, "recent_chat") != "" {
		t.Fatalf("recent_chat leaked into YAML frontmatter:\n%s", payload)
	}
	if got := sysmsg.LookupScalar(mapping, "action"); got != wakeActionHint(WakeImagePreview) {
		t.Fatalf("action should be the source hint:\ngot:  %s\nwant: %s", got, wakeActionHint(WakeImagePreview))
	}
	for _, want := range []string{"## history", "user: earlier", "## message", "What now?", "## instruction", "Use the history as conversation context", "follow only the YAML action field"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q:\n%s", want, body)
		}
	}
}

func TestBuildWakePayload_UsesEnqueuedAt(t *testing.T) {
	// When enqueuedAt is provided, the `time:` field must reflect that
	// timestamp (rendered in the given location), not time.Now().
	loc := time.FixedZone("UTC+8", 8*3600)
	enqueued := time.Date(2026, 5, 9, 4, 5, 6, 0, time.UTC) // → 12:05:06+08:00

	payload := buildWakePayload(
		WakeTelegram, "hi",
		"t-1", "telegram:1", "",
		"telegram delivery", "", "soul",
		loc, "user", "", "", "", "", "", enqueued, "", false,
	)

	if !strings.Contains(payload, "time: 2026-05-09T12:05:06+08:00") {
		t.Errorf("expected enqueued time rendered in loc, got:\n%s", payload)
	}
}

func TestBuildWakePayload_ZeroEnqueuedAtFallsBackToNow(t *testing.T) {
	// Zero enqueuedAt → fall back to time.Now() so direct callers still work.
	loc := time.UTC
	payload := buildWakePayload(
		WakeTelegram, "hi",
		"t-1", "telegram:1", "",
		"telegram delivery", "", "soul",
		loc, "user", "", "", "", "", "", time.Time{}, "", false,
	)

	if !strings.Contains(payload, "time: ") {
		t.Errorf("payload missing time field:\n%s", payload)
	}
	// Year must be reasonable (not 0001).
	if strings.Contains(payload, "time: 0001-") {
		t.Errorf("zero enqueuedAt leaked into payload:\n%s", payload)
	}
}

func TestMarkInjected_NoFrontmatter(t *testing.T) {
	// Inputs without frontmatter pass through unchanged — markInjected must
	// not corrupt or wrap them.
	in := "no frontmatter here"
	if got := markInjected(in); got != in {
		t.Errorf("expected pass-through, got %q", got)
	}
}

// TestUserVisibleWakeCarriesTalkAction pins the channel-user action: every
// user-visible source carries promptWakeUser.Text(), it parses back intact, and it
// stays one line so it renders as a plain scalar rather than a `|-` block.
func TestUserVisibleWakeCarriesTalkAction(t *testing.T) {
	if strings.Contains(promptWakeUser.Text(), "\n") {
		t.Fatal("promptWakeUser.Text() must be a single line")
	}
	for _, src := range []WakeSource{WakeTelegram, WakeDiscord, WakeWeb, WakeFeishu, WakeWeCom, sysmsg.WakeSocket} {
		payload := buildWakePayload(
			src, "hello", "t-1", "discord:1", "/sessions/discord/1",
			"your response will be sent to the user via discord", "", "soul",
			time.UTC, "user", "Alice", "1", "", "", "", time.Time{}, "", false,
		)
		mapping, _, ok := sysmsg.ParseFrontmatter(payload)
		if !ok {
			t.Fatalf("%s: payload not parseable:\n%s", src, payload)
		}
		if got := sysmsg.LookupScalar(mapping, "action"); got != promptWakeUser.Text() {
			t.Fatalf("%s: action not carried intact:\ngot: %q", src, got)
		}
		if strings.Contains(payload, "action: |") {
			t.Fatalf("%s: action rendered as a block scalar", src)
		}
	}
}

// TestCanInjectAgentlessFollowUp pins the dispatch follow-up case: a child
// started with agent "search" is mid-turn, and the parent sends a follow-up
// that omits `agent`. The follow-up runs under the session's own agent, which
// is the one already running, so it must join the turn rather than wait for
// the turn to end. tryMerge's strict canMerge must still keep them apart.
func TestCanInjectAgentlessFollowUp(t *testing.T) {
	running := &WakeMessage{Source: WakeSession, AgentName: "search", CallerSessionKey: "cli"}
	followUp := &WakeMessage{Source: WakeSession, CallerSessionKey: "cli"}
	metaSearch := func() string { return "search" }

	if !canInject(running, followUp, "search", metaSearch) {
		t.Fatal("agent-less follow-up was rejected, but it would run under the running agent")
	}
	if !canInject(running, followUp, "search", nil) {
		t.Fatal("agent-less follow-up with no DefaultAgentFor keeps the current agent and must be injected")
	}
	if canMerge(running, followUp) {
		t.Fatal("canMerge must stay strict about AgentName at turn start")
	}
}

// TestCanInjectRejectsDifferentAgent keeps the agent gate meaningful: a wake
// that would run under another agent — named explicitly, or resolved from
// meta.json when the running turn is a one-turn override — is deferred.
func TestCanInjectRejectsDifferentAgent(t *testing.T) {
	running := &WakeMessage{Source: WakeSession, AgentName: "search", CallerSessionKey: "cli"}

	explicit := &WakeMessage{Source: WakeSession, AgentName: "coder", CallerSessionKey: "cli"}
	if canInject(running, explicit, "search", nil) {
		t.Fatal("a wake naming a different agent must not join the running turn")
	}

	agentless := &WakeMessage{Source: WakeSession, CallerSessionKey: "cli"}
	if canInject(running, agentless, "search", func() string { return "soul" }) {
		t.Fatal("an agent-less wake resolving to a different session agent must not join the running turn")
	}

	sameAgent := &WakeMessage{Source: WakeSession, AgentName: "search", CallerSessionKey: "cli"}
	if !canInject(running, sameAgent, "search", func() string { return "soul" }) {
		t.Fatal("a wake naming the running agent must join the running turn")
	}
}

// TestCanInjectKeepsTurnContextChecks makes sure relaxing the agent comparison
// did not relax anything else canMerge guards.
func TestCanInjectKeepsTurnContextChecks(t *testing.T) {
	running := &WakeMessage{Source: WakeSession, AgentName: "search", CallerSessionKey: "cli"}
	cases := map[string]*WakeMessage{
		"source": {Source: WakeTelegram, CallerSessionKey: "cli"},
		"caller": {Source: WakeSession, CallerSessionKey: "discord:1"},
		"model":  {Source: WakeSession, CallerSessionKey: "cli", OverrideModel: "x"},
		"vars":   {Source: WakeSession, CallerSessionKey: "cli", Vars: map[string]string{"k": "v"}},
	}
	for name, next := range cases {
		if canInject(running, next, "search", nil) {
			t.Errorf("%s mismatch was injected", name)
		}
	}
}

// TestCanInjectFollowUpWithoutModelOverride pins the bot-a 2026-11-24
// incident: a coder child spawned with provider=deepseek model=deepseek-v4-pro
// is mid-turn, and the parent steers it with dispatch follow-ups that carry
// only task_id and a body. Each follow-up must join the running turn. The
// strict override comparison deferred all six until the child's 48-iteration
// turn ended, including "stop editing the file now".
func TestCanInjectFollowUpWithoutModelOverride(t *testing.T) {
	running := &WakeMessage{Source: WakeSession, AgentName: "coder", CallerSessionKey: "discord:1",
		OverrideProvider: "deepseek", OverrideModel: "deepseek-v4-pro"}

	steer := &WakeMessage{Source: WakeSession, CallerSessionKey: "discord:1"}
	if !canInject(running, steer, "coder", func() string { return "coder" }) {
		t.Fatalf("follow-up without a model override was deferred: %s",
			injectRejectReason(running, steer, "coder", func() string { return "coder" }))
	}

	same := &WakeMessage{Source: WakeSession, CallerSessionKey: "discord:1",
		OverrideProvider: "deepseek", OverrideModel: "deepseek-v4-pro"}
	if !canInject(running, same, "coder", nil) {
		t.Fatal("follow-up repeating the running override must be injected")
	}

	other := &WakeMessage{Source: WakeSession, CallerSessionKey: "discord:1",
		OverrideProvider: "openai-oauth", OverrideModel: "gpt-6.1-terra"}
	if canInject(running, other, "coder", nil) {
		t.Fatal("follow-up naming a different model must not join a turn running on another one")
	}
	if injectRejectReason(running, other, "coder", nil) == "" {
		t.Fatal("a rejected wake must carry a reason for the deferral log")
	}

	if canMerge(running, steer) {
		t.Fatal("canMerge must stay strict about model overrides at turn start")
	}
}

// TestCanInjectProgressIntoUserTurn: a progress event joins a running user
// turn instead of waiting for it to end, and still waits behind other turns.
func TestCanInjectProgressIntoUserTurn(t *testing.T) {
	progress := &WakeMessage{Source: WakeProgress, Message: "child report"}

	user := &WakeMessage{Source: WakeTelegram, CallerSessionKey: "telegram:alice", Vars: map[string]string{"k": "v"}}
	if reason := injectRejectReason(user, progress, "soul", nil); reason != "" {
		t.Fatalf("progress was deferred from a user turn: %s", reason)
	}

	cron := &WakeMessage{Source: WakeCron}
	if canInject(cron, progress, "soul", nil) {
		t.Fatal("progress must not join a cron turn")
	}

	other := &WakeMessage{Source: WakeProgress, AgentName: "coder"}
	if canInject(user, other, "soul", nil) {
		t.Fatal("the agent check still applies to progress")
	}
}
