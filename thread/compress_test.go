package thread

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/linanwx/nagobot/provider"
	msgpkg "github.com/linanwx/nagobot/thread/msg"
)

func makeWakeContent(source, thread, session, delivery, action, msg string) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	sb.WriteString("source: " + source + "\n")
	sb.WriteString("thread: " + thread + "\n")
	sb.WriteString("session: " + session + "\n")
	sb.WriteString("time: \"2026-03-06T10:00:00+08:00 (Thursday, Asia/Shanghai, UTC+08:00)\"\n")
	sb.WriteString("delivery: " + delivery + "\n")
	sb.WriteString("sender: user\n")
	sb.WriteString("action: " + action + "\n")
	sb.WriteString("---\n\n")
	sb.WriteString(msg)
	return sb.String()
}

func TestCompressTier1_WakeTrim(t *testing.T) {
	// Build 5 wake messages + assistant replies.
	var messages []provider.Message
	for i := 0; i < 5; i++ {
		messages = append(messages,
			provider.Message{Role: "user", Content: makeWakeContent("telegram", "t-1", "telegram:123", "telegram:123", "A user sent a message.", "hello")},
			provider.Message{Role: "assistant", Content: "hi"},
		)
	}

	modified, result := CompressTier1(messages)
	if !modified {
		t.Fatal("expected modified=true")
	}

	// Content must never be modified.
	for i, m := range result {
		if m.Content != messages[i].Content {
			t.Errorf("message %d: Content was modified", i)
		}
	}

	// Count wake messages whose Compressed strips redundant fields.
	trimmed, kept := 0, 0
	for _, m := range result {
		if m.Role != "user" || !strings.HasPrefix(m.Content, "---\n") {
			continue
		}
		if m.Compressed == "" {
			kept++
		} else {
			trimmed++
			// Compressed must not contain thread/session/delivery/action.
			if strings.Contains(m.Compressed, "thread:") {
				t.Error("trimmed Compressed still has thread field")
			}
			if strings.Contains(m.Compressed, "session:") {
				t.Error("trimmed Compressed still has session field")
			}
			if strings.Contains(m.Compressed, "delivery:") {
				t.Error("trimmed Compressed still has delivery field")
			}
			if strings.Contains(m.Compressed, "action:") {
				t.Error("trimmed Compressed still has action field")
			}
			// Must preserve source, time, sender.
			if !strings.Contains(m.Compressed, "source:") {
				t.Error("trimmed Compressed lost source")
			}
			if !strings.Contains(m.Compressed, "time:") {
				t.Error("trimmed Compressed lost time")
			}
			if !strings.Contains(m.Compressed, "sender:") {
				t.Error("trimmed Compressed lost sender")
			}
		}
	}
	// Every wake is trimmed, the newest included.
	if kept != 0 || trimmed != 5 {
		t.Errorf("kept=%d trimmed=%d, want 0 and 5", kept, trimmed)
	}
}

func TestCompressTier1_WakeTrimIdempotent(t *testing.T) {
	messages := []provider.Message{
		{Role: "user", Content: makeWakeContent("telegram", "t-1", "telegram:123", "telegram:123", "hint", "hello")},
		{Role: "assistant", Content: "hi"},
		{Role: "user", Content: makeWakeContent("telegram", "t-1", "telegram:123", "telegram:123", "hint", "hello2")},
		{Role: "assistant", Content: "hi2"},
		{Role: "user", Content: makeWakeContent("telegram", "t-1", "telegram:123", "telegram:123", "hint", "hello3")},
		{Role: "assistant", Content: "hi3"},
		{Role: "user", Content: makeWakeContent("telegram", "t-1", "telegram:123", "telegram:123", "hint", "hello4")},
		{Role: "assistant", Content: "hi4"},
	}

	_, result := CompressTier1(messages)
	modified2, _ := CompressTier1(result)
	if modified2 {
		t.Error("second pass should not modify anything (idempotent)")
	}
}

func makeSkillContent(skillName string) string {
	return "---\nskill: " + skillName + "\ndir: /workspace/skills/" + skillName + "\n---\n\n# " + skillName + " instructions\n\nSome skill content here.\n" + strings.Repeat("More skill instructions.\n", 20)
}

func TestCompressTier1_SkillExpired(t *testing.T) {
	// Skill load → compressed with reload hint.
	messages := []provider.Message{
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "use_skill", Arguments: `{"name":"fallout"}`}}}},
		{Role: "tool", Name: "use_skill", ToolCallID: "c1", Content: makeSkillContent("fallout"), Timestamp: time.Now().Add(-2 * time.Hour)},
		{Role: "assistant", Content: "playing fallout"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	modified, result := CompressTier1(messages)
	if !modified {
		t.Fatal("expected modified=true for expired skill")
	}

	m := result[1]
	if m.Compressed == "" {
		t.Fatal("expired skill should be compressed")
	}
	if !strings.Contains(m.Compressed, "outdated: true") {
		t.Error("expired skill should be marked outdated")
	}
	// Expired SHOULD have reload hint.
	if !strings.Contains(m.Compressed, "use_skill to reload") {
		t.Error("expired skill should have reload hint")
	}
}

func TestCompressTier1_RecentSkillCompressed(t *testing.T) {
	// Tier 1 only runs once the cache is cold, so age no longer matters:
	// a fresh skill load is compressed.
	messages := []provider.Message{
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "use_skill", Arguments: `{"name":"research"}`}}}},
		{Role: "tool", Name: "use_skill", ToolCallID: "c1", Content: makeSkillContent("research"), Timestamp: time.Now()},
		{Role: "assistant", Content: "researching"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	_, result := CompressTier1(messages)
	if !strings.Contains(result[1].Compressed, "use_skill to reload") {
		t.Errorf("recent skill should be compressed, got: %q", result[1].Compressed)
	}
}

func TestCompressTier1_HeartbeatSmallContent(t *testing.T) {
	// Heartbeat tool results with small content are not compressed (normal softTrim threshold applies).
	messages := []provider.Message{
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: `{"cmd":"nagobot list-sessions"}`}}}},
		{Role: "tool", Name: "exec", ToolCallID: "c1", Content: strings.Repeat("session data\n", 50), Source: "heartbeat", Timestamp: time.Now().Add(-8 * time.Hour)},
		{Role: "assistant", Content: "HEARTBEAT_OK", Source: "heartbeat"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	modified, result := CompressTier1(messages)
	// Content is 650 chars, below softTrim threshold (3000) — no compression.
	if modified {
		t.Fatal("expected modified=false for small heartbeat tool result")
	}
	if result[1].Compressed != "" {
		t.Fatal("small heartbeat tool result should not be compressed")
	}
}

func TestCompressTier1_HeartbeatRecent(t *testing.T) {
	// Heartbeat source + <2h → not compressed
	messages := []provider.Message{
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: `{"cmd":"nagobot list-sessions"}`}}}},
		{Role: "tool", Name: "exec", ToolCallID: "c1", Content: strings.Repeat("session data\n", 50), Source: "heartbeat", Timestamp: time.Now().Add(-1 * time.Hour)},
		{Role: "assistant", Content: "HEARTBEAT_OK", Source: "heartbeat"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	_, result := CompressTier1(messages)
	m := result[1]
	// Content is 650 bytes, above 3000 threshold? No, 13*50=650 < 3000. So no compression at all.
	if m.Compressed != "" {
		t.Errorf("heartbeat tool result <2h should not be compressed, got: %s", m.Compressed)
	}
}

func TestCompressTier1_HeartbeatSmall(t *testing.T) {
	// Heartbeat source + >2h + ≤100 bytes → not compressed
	messages := []provider.Message{
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[]}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c1", Content: "ok: skipped", Source: "heartbeat", Timestamp: time.Now().Add(-8 * time.Hour)},
		{Role: "assistant", Content: "HEARTBEAT_OK", Source: "heartbeat"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	_, result := CompressTier1(messages)
	m := result[1]
	if m.Compressed != "" {
		t.Errorf("small heartbeat tool result should not be compressed, got: %s", m.Compressed)
	}
}

func TestCompressTier1_WakeBodyTrimSkipSmall(t *testing.T) {
	// Wake body barely above 3000 → 95% guard should skip body trim, only YAML trim.
	body := strings.Repeat("x", 3064)
	content := "---\nsource: child_completed\nthread: t-1\nsession: s-1\ndelivery: d-1\ntime: \"2026-03-06T10:00:00+08:00\"\nsender: system\naction: hint\n---\n" + body

	messages := []provider.Message{
		{Role: "user", Content: content},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok3"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok4"},
	}

	modified, result := CompressTier1(messages)
	if !modified {
		t.Fatal("expected modified=true for YAML trim")
	}

	m := result[0]
	if m.Compressed == "" {
		t.Fatal("should at least have YAML field trim")
	}
	// Should NOT have body compression (95% guard).
	if strings.Contains(m.Compressed, "compressed: true") {
		t.Error("body trim should be skipped when result is not 5% smaller")
	}
	// Should still trim redundant YAML fields.
	if strings.Contains(m.Compressed, "thread:") {
		t.Error("should still strip thread field")
	}
	// Body should be fully preserved.
	if !strings.Contains(m.Compressed, body) {
		t.Error("body should be preserved when body trim is skipped")
	}
}

func TestCompressTier1_ReasoningTrimmed(t *testing.T) {
	// Assistant message >3h old with reasoning → should be marked ReasoningTrimmed.
	messages := []provider.Message{
		{Role: "assistant", Content: "answer", ReasoningContent: "thinking...", Timestamp: time.Now().Add(-4 * time.Hour)},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	modified, result := CompressTier1(messages)
	if !modified {
		t.Fatal("expected modified=true")
	}

	m := result[0]
	if !m.ReasoningTrimmed {
		t.Error("old assistant reasoning should be marked trimmed")
	}
	// Original data must be preserved.
	if m.ReasoningContent != "thinking..." {
		t.Error("ReasoningContent should be preserved (not cleared)")
	}
}

func TestCompressTier1_RecentReasoningTrimmed(t *testing.T) {
	// Age no longer matters: recent reasoning is trimmed.
	messages := []provider.Message{
		{Role: "assistant", Content: "answer", ReasoningContent: "thinking...", Timestamp: time.Now()},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}

	_, result := CompressTier1(messages)
	if !result[0].ReasoningTrimmed {
		t.Error("reasoning should be trimmed regardless of age")
	}
}

// The newest messages get no exemption: the last tool rounds of a finished
// turn are compressed like any older one, and so is a result with no reply yet.
func TestCompressTier1_NewestMessagesCompressed(t *testing.T) {
	big := strings.Repeat("x", 1000)
	var messages []provider.Message
	for i, name := range []string{"use_skill", "read_file", "web_search", "web_fetch", "grep", "health"} {
		id := string(rune('a' + i))
		content := big
		if name == "use_skill" {
			content = makeSkillContent("research")
		}
		messages = append(messages,
			provider.Message{Role: "assistant", ReasoningContent: "r", ToolCalls: []provider.ToolCall{
				{ID: id, Type: "function", Function: provider.FunctionCall{Name: name, Arguments: "{}"}},
			}},
			provider.Message{Role: "tool", Name: name, ToolCallID: id, Content: content},
		)
	}
	bound := "---\ntool: read_file\nstatus: ok\npath: USER.md\nview: full\ncontent_sha: abc\n---\n\n" + big
	messages = append(messages, provider.Message{Role: "tool", Name: "read_file", ToolCallID: "z", Content: bound})

	_, result := CompressTier1(messages)
	for i, m := range result[:len(result)-1] {
		if m.Role == "tool" && !strings.Contains(m.Compressed, "outdated: true") {
			t.Errorf("message %d (%s) not compressed: %q", i, m.Name, m.Compressed)
		}
		if m.Role == "assistant" && !m.ReasoningTrimmed {
			t.Errorf("message %d: reasoning not trimmed", i)
		}
	}
	if got := result[len(result)-1].Compressed; got != "" {
		t.Errorf("a bound context file read must stay as is, got %q", got)
	}
}

func TestSoftTrimWithHint_SkipWhenNotSmallEnough(t *testing.T) {
	// Content barely above threshold (3064 chars) → overhead makes result larger → should skip.
	content := strings.Repeat("x", 3064)
	result := softTrimWithHint(content, "web_fetch", "msg-123")
	if result != "" {
		t.Errorf("soft trim should skip when result is not at least 5%% smaller, got len=%d (original=%d)", len(result), len(content))
	}

	// Content well above threshold (10000 chars) → should compress.
	bigContent := strings.Repeat("y", 10000)
	result2 := softTrimWithHint(bigContent, "web_fetch", "msg-456")
	if result2 == "" {
		t.Error("soft trim should compress large content")
	}
	if len(result2) >= int(float64(len(bigContent))*0.95) {
		t.Errorf("compressed result should be at least 5%% smaller: got %d, original %d", len(result2), len(bigContent))
	}
}

func TestRuneHeadTail(t *testing.T) {
	// ASCII: runeHead/runeTail should behave like byte slicing.
	s := "abcdefghij"
	if got := runeHead(s, 5); got != "abcde" {
		t.Errorf("runeHead ASCII: got %q, want %q", got, "abcde")
	}
	if got := runeTail(s, 5); got != "fghij" {
		t.Errorf("runeTail ASCII: got %q, want %q", got, "fghij")
	}

	// CJK: each character is 3 bytes. runeHead/runeTail must not split them.
	cjk := "你好世界测试一二三四" // 10 CJK runes, 30 bytes
	if got := runeHead(cjk, 5); got != "你好世界测" {
		t.Errorf("runeHead CJK: got %q, want %q", got, "你好世界测")
	}
	if got := runeTail(cjk, 5); got != "试一二三四" {
		t.Errorf("runeTail CJK: got %q, want %q", got, "试一二三四")
	}

	// Edge: n >= len(runes) returns original string.
	if got := runeHead(cjk, 100); got != cjk {
		t.Errorf("runeHead overflow: got %q, want %q", got, cjk)
	}
	if got := runeTail(cjk, 100); got != cjk {
		t.Errorf("runeTail overflow: got %q, want %q", got, cjk)
	}
}

func TestSoftTrimWithHint_CJK(t *testing.T) {
	// Build content with CJK characters well above threshold.
	// Each CJK char = 1 rune = 3 bytes. 5000 runes = 15000 bytes.
	cjkContent := strings.Repeat("中", 5000)
	result := softTrimWithHint(cjkContent, "web_fetch", "msg-cjk")
	if result == "" {
		t.Fatal("soft trim should compress large CJK content")
	}

	// Verify head and tail are valid UTF-8 by checking they contain the expected CJK chars.
	// Head should be exactly softTrimHeadRunes CJK chars.
	expectedHead := strings.Repeat("中", softTrimHeadRunes)
	if !strings.Contains(result, expectedHead) {
		t.Error("compressed result should contain head with exactly softTrimHeadRunes CJK chars")
	}
	// Tail should be exactly softTrimTailRunes CJK chars.
	expectedTail := strings.Repeat("中", softTrimTailRunes)
	if !strings.Contains(result, expectedTail) {
		t.Error("compressed result should contain tail with exactly softTrimTailRunes CJK chars")
	}
}

func TestComputeWakeCompressed_CJK(t *testing.T) {
	// Build a wake message with a large CJK body that should trigger body compression.
	// Need body > softTrimHeadRunes + softTrimTailRunes runes and sender: system.
	body := strings.Repeat("汉", 5000) // 5000 CJK runes
	content := "---\nsource: child_completed\nthread: t-1\nsession: s-1\ndelivery: d-1\ntime: \"2026-03-06T10:00:00+08:00\"\nsender: system\naction: hint\n---\n" + body

	m := &provider.Message{Content: content, ID: "msg-wake-cjk"}
	result := computeWakeCompressed(m)
	if result == "" {
		t.Fatal("expected compression for large CJK wake body")
	}
	if !strings.Contains(result, "compressed: true") {
		t.Fatal("expected body compression marker")
	}

	// Verify the compressed body contains valid CJK head and tail.
	expectedHead := strings.Repeat("汉", softTrimHeadRunes)
	if !strings.Contains(result, expectedHead) {
		t.Error("compressed wake body should contain head with softTrimHeadRunes CJK chars")
	}
	expectedTail := strings.Repeat("汉", softTrimTailRunes)
	if !strings.Contains(result, expectedTail) {
		t.Error("compressed wake body should contain tail with softTrimTailRunes CJK chars")
	}
}

func TestIsHeartbeatSkipTurn_DispatchSilent(t *testing.T) {
	// dispatch({}) → turn-terminated-silent → should trim.
	msgs := []provider.Message{
		{Role: "user", Content: "heartbeat wake", Source: "heartbeat"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "use_skill", Arguments: `{"name":"heartbeat-wake"}`}}}},
		{Role: "tool", Name: "use_skill", ToolCallID: "c1", Content: "skill loaded"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c2", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[]}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c2", Content: `{"executed":[],"outcome":"turn-terminated-silent"}`},
	}
	if !isHeartbeatSkipTurn(msgs) {
		t.Error("heartbeat turn ending with dispatch({}) should be trimmed")
	}
}

func TestIsHeartbeatSkipTurn_DispatchDelivered(t *testing.T) {
	// dispatch delivered to user → NOT silent → should NOT trim.
	msgs := []provider.Message{
		{Role: "user", Content: "heartbeat wake", Source: "heartbeat"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[{"to":"user","body":"hi"}]}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c1", Content: `{"executed":[{"to":"user"}]}`},
	}
	if isHeartbeatSkipTurn(msgs) {
		t.Error("heartbeat turn that dispatched to user should NOT be trimmed")
	}
}

func TestIsHeartbeatSkipTurn_NoDispatch(t *testing.T) {
	// Real response without dispatch → NOT trim.
	msgs := []provider.Message{
		{Role: "user", Content: "heartbeat wake", Source: "heartbeat"},
		{Role: "assistant", Content: "Hey! Just wanted to let you know the weather looks great today."},
	}
	if isHeartbeatSkipTurn(msgs) {
		t.Error("turn without dispatch should NOT be trimmed")
	}
}

func TestIsHeartbeatSkipTurn_DispatchSilentWithExec(t *testing.T) {
	// dispatch({}) called + exec ran → still trim.
	msgs := []provider.Message{
		{Role: "user", Content: "heartbeat wake", Source: "heartbeat"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{
			{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: `{"command":"curl https://example.com"}`}},
		}},
		{Role: "tool", Name: "exec", ToolCallID: "c1", Content: "ok"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{
			{ID: "c2", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[]}`}},
		}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c2", Content: `{"executed":[],"outcome":"turn-terminated-silent"}`},
	}
	if !isHeartbeatSkipTurn(msgs) {
		t.Error("turn with dispatch({}) should be trimmed regardless of other tools")
	}
}

func TestRuneLen(t *testing.T) {
	if got := runeLen("hello"); got != 5 {
		t.Errorf("runeLen ASCII: got %d, want 5", got)
	}
	if got := runeLen("你好"); got != 2 {
		t.Errorf("runeLen CJK: got %d, want 2", got)
	}
	if got := runeLen(""); got != 0 {
		t.Errorf("runeLen empty: got %d, want 0", got)
	}
}

func TestCompressTier1_SkipsMessageWithSkipTrim(t *testing.T) {
	// Messages with SkipTrim=true should never be compressed, regardless of size or age.
	content := "---\ntool: exec\nstatus: ok\nskip_trim: true\n---\n\n" +
		strings.Repeat("这是压缩摘要内容。", 500)

	messages := []provider.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{
			{ID: "tc1", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: "{}"}},
		}},
		{Role: "tool", ToolCallID: "tc1", Name: "exec", Content: content, SkipTrim: true, Timestamp: time.Now().Add(-4 * time.Hour)},
		{Role: "assistant", Content: "COMPRESS_OK"},
	}

	_, result := CompressTier1(messages)
	if result[2].Compressed != "" {
		t.Errorf("SkipTrim message should not be compressed, got: %s", result[2].Compressed[:100])
	}
}

func TestCompressTier1_DoesNotFalsePositiveSkipTrim(t *testing.T) {
	// Content containing "skip_trim: true" but without SkipTrim field set
	// must still be compressed normally (e.g. read_file of source code).
	body := strings.Repeat("some code\n", 100) +
		"\nskip_trim: true\n" +
		strings.Repeat("more code\n", 100)
	content := "---\ntool: read_file\nstatus: ok\n---\n\n" + body

	messages := []provider.Message{
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{
			{ID: "tc1", Type: "function", Function: provider.FunctionCall{Name: "read_file", Arguments: "{}"}},
		}},
		// SkipTrim NOT set — field check only, not content scan
		{Role: "tool", ToolCallID: "tc1", Name: "read_file", Content: content, Timestamp: time.Now().Add(-4 * time.Hour)},
		{Role: "assistant", Content: "done"},
	}

	_, result := CompressTier1(messages)
	if result[2].Compressed == "" {
		t.Error("read_file with skip_trim in body should still be compressed (SkipTrim field not set)")
	}
}

func TestApplySlideWindow(t *testing.T) {
	// Plain two-message turns: u-a-u-a-...
	turn := func(i int) []provider.Message {
		return []provider.Message{
			{Role: "user", Content: "user " + string(rune('0'+i))},
			{Role: "assistant", Content: "assistant " + string(rune('0'+i))},
		}
	}
	var ten []provider.Message
	for i := 0; i < 10; i++ {
		ten = append(ten, turn(i)...)
	}

	// Empty input and zero/negative keep → unchanged.
	if got := applySlideWindow(nil, 5); got != nil {
		t.Errorf("nil input: got %v", got)
	}
	if got := applySlideWindow(ten, 0); len(got) != len(ten) {
		t.Errorf("keep=0: expected unchanged, got len=%d", len(got))
	}
	if got := applySlideWindow(ten, -1); len(got) != len(ten) {
		t.Errorf("keep=-1: expected unchanged, got len=%d", len(got))
	}

	// Fewer turns than keep → unchanged.
	two := append([]provider.Message{}, turn(0)...)
	two = append(two, turn(1)...)
	if got := applySlideWindow(two, 5); len(got) != 4 {
		t.Errorf("2 turns with keep=5: expected 4 messages, got %d", len(got))
	}

	// Below 2*keep threshold (hysteresis): unchanged so the prefix stays
	// stable for prompt caching. 10 turns / keep=10 → 10 < 20, no trim.
	if got := applySlideWindow(ten, 10); len(got) != 20 {
		t.Errorf("10 turns with keep=10: expected 20 messages, got %d", len(got))
	}

	// Just below threshold: 9 turns with keep=5 → 9 < 10, no trim.
	var nine []provider.Message
	for i := 0; i < 9; i++ {
		nine = append(nine, turn(i)...)
	}
	if got := applySlideWindow(nine, 5); len(got) != 18 {
		t.Errorf("9 turns with keep=5: expected unchanged (18 messages), got %d", len(got))
	}

	// At threshold: 10 turns, keep=5 → 10 >= 10, trim to last 5 (10 messages).
	got := applySlideWindow(ten, 5)
	if len(got) != 10 {
		t.Fatalf("10 turns with keep=5: expected 10 messages, got %d", len(got))
	}
	if got[0].Content != "user 5" {
		t.Errorf("expected first retained message to be 'user 5', got %q", got[0].Content)
	}
	if got[len(got)-1].Content != "assistant 9" {
		t.Errorf("expected last retained message to be 'assistant 9', got %q", got[len(got)-1].Content)
	}
}

func TestApplySlideWindow_PreservesToolCallPairs(t *testing.T) {
	// 4 turns total so we hit the 2*keep=4 hysteresis threshold; the
	// tool-using turn must survive intact as the cut lands at turn 3 user.
	messages := []provider.Message{
		// Turn 1 (plain)
		{Role: "user", Content: "t1 user"},
		{Role: "assistant", Content: "t1 reply"},
		// Turn 2 (plain)
		{Role: "user", Content: "t2 user"},
		{Role: "assistant", Content: "t2 reply"},
		// Turn 3 (with tools)
		{Role: "user", Content: "t3 user"},
		{Role: "assistant", Content: "", ToolCalls: []provider.ToolCall{{ID: "c1"}, {ID: "c2"}}},
		{Role: "tool", ToolCallID: "c1", Content: "r1"},
		{Role: "tool", ToolCallID: "c2", Content: "r2"},
		{Role: "assistant", Content: "t3 final"},
		// Turn 4 (plain)
		{Role: "user", Content: "t4 user"},
		{Role: "assistant", Content: "t4 reply"},
	}

	// 4 turns >= 2*2 → trim to last 2 turns: drop turns 1 and 2.
	got := applySlideWindow(messages, 2)
	if len(got) != 7 {
		t.Fatalf("expected 7 messages after trim, got %d", len(got))
	}
	if got[0].Content != "t3 user" {
		t.Errorf("cut should land at turn 3 user, got %q", got[0].Content)
	}
	// Verify tool_call pair wasn't split.
	if len(got[1].ToolCalls) != 2 || got[2].Role != "tool" || got[3].Role != "tool" {
		t.Errorf("tool call pair was split: %+v", got[1:4])
	}
}

// TestComputeWakeCompressed_MultiLineActionBlockScalar reproduces a bug where
// the wake YAML trim leaked the body of a multi-line `action: |-` block scalar
// into the compressed output. The bug surfaced on a real Discord session
// (discord:1000000000000000002:1776881098028:849203): after Tier 1 trim, the
// `action: |-` header line was removed but every indented continuation line
// of the block scalar remained, producing invalid YAML and zero token savings.
func TestComputeWakeCompressed_MultiLineActionBlockScalar(t *testing.T) {
	// Wake message with a real-shaped multi-line `action: |-` block scalar.
	content := "---\n" +
		"source: session\n" +
		"thread: thread-f03389b8\n" +
		"session: discord:1000000000000000002\n" +
		"time: 2026-04-22T19:04:57+01:00\n" +
		"sender: system\n" +
		"caller_session_key: discord:1000000000000000002:threads:foo\n" +
		"action: |-\n" +
		"    Another session woke you. caller_session_key = the IMMEDIATE sender.\n" +
		"\n" +
		"    End this turn with exactly one of:\n" +
		"    1. dispatch(to=caller) — reply to the waker.\n" +
		"    2. dispatch(to=user) — redirect to your own channel user.\n" +
		"    MUST NOT: use dispatch({}) when you suspect mis-routing.\n" +
		"---\n" +
		"hello body"

	m := &provider.Message{Content: content, ID: "msg-action-multiline"}
	result := computeWakeCompressed(m)
	if result == "" {
		t.Fatal("expected wake-trim to produce a compressed result")
	}

	// The block scalar lines must be gone. Even one of these leaking means the
	// trim treated the block scalar as a sequence of arbitrary lines.
	leakingFragments := []string{
		"Another session woke you",
		"End this turn with exactly one of",
		"dispatch(to=caller)",
		"MUST NOT: use dispatch",
	}
	for _, frag := range leakingFragments {
		if strings.Contains(result, frag) {
			t.Errorf("compressed output leaked action block content %q\nfull result:\n%s", frag, result)
		}
	}

	// `action:` (the key itself) must also be gone.
	if strings.Contains(result, "action:") {
		t.Errorf("compressed output should not contain `action:` key\nfull result:\n%s", result)
	}

	// Frontmatter must still parse cleanly as YAML, and `caller_session_key`
	// must still hold its original scalar value (not be polluted by orphan
	// indented lines that used to belong to action).
	yamlBlock, body, ok := SplitFrontmatter(result)
	if !ok {
		t.Fatalf("compressed result has no frontmatter: %s", result)
	}
	if body != "hello body" {
		t.Errorf("body should be untouched, got %q", body)
	}
	if got := ExtractFrontmatterValue(yamlBlock, "caller_session_key"); got != "discord:1000000000000000002:threads:foo" {
		t.Errorf("caller_session_key not preserved cleanly, got %q", got)
	}
	if got := ExtractFrontmatterValue(yamlBlock, "sender"); got != "system" {
		t.Errorf("sender not preserved, got %q", got)
	}

	// Idempotency: running compression on the result must not change it again.
	m2 := &provider.Message{Content: result, ID: "msg-action-multiline"}
	if again := computeWakeCompressed(m2); again != "" {
		t.Errorf("expected idempotent (no further compression), got new result:\n%s", again)
	}
}

// TestComputeWakeCompressed_RealLocalSessions runs computeWakeCompressed
// against every wake message with a multi-line `action:` block scalar found
// in the user's local nagobot workspace. Validates that the YAML refactor
// doesn't regress on real production data.
//
// The test is automatically skipped when the workspace is not present
// (e.g. CI / fresh checkout). For the local developer it scans every
// session.jsonl under ~/.nagobot/workspace/sessions/.
func TestComputeWakeCompressed_RealLocalSessions(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home dir: %v", err)
	}
	root := filepath.Join(home, ".nagobot", "workspace", "sessions")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("local workspace not found at %s", root)
	}

	type stats struct {
		filesScanned   int
		messagesTotal  int
		actionMessages int
		compressed     int
	}
	var s stats

	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if filepath.Base(p) != "session.jsonl" {
			return nil
		}
		s.filesScanned++

		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 1<<20), 1<<23)
		for scanner.Scan() {
			s.messagesTotal++
			line := scanner.Bytes()
			var raw struct {
				Role    string `json:"role"`
				Content string `json:"content"`
				ID      string `json:"id"`
			}
			if err := json.Unmarshal(line, &raw); err != nil {
				continue
			}
			if raw.Role != "user" || !strings.HasPrefix(raw.Content, "---\n") {
				continue
			}
			// Look for any multi-line block scalar style on the action key.
			if !regexp.MustCompile(`(?m)^action:\s*[|>][-+]?\s*$`).MatchString(raw.Content) {
				continue
			}
			s.actionMessages++

			m := &provider.Message{Content: raw.Content, ID: raw.ID}
			result := computeWakeCompressed(m)
			if result == "" {
				continue
			}
			s.compressed++

			// 1. The compressed output must be a fully-parseable frontmatter.
			parsedMapping, _, ok := msgpkg.ParseFrontmatter(result)
			if !ok {
				t.Errorf("%s id=%s: compressed output not parseable:\n%s", p, raw.ID, result)
				continue
			}

			// 2. action: must be gone (it's in wakeTrimKeys).
			if msgpkg.LookupScalar(parsedMapping, "action") != "" {
				t.Errorf("%s id=%s: action key still present after trim", p, raw.ID)
			}

			// 3. Top-level keys must NOT include strings that came from the
			//    original action block scalar's body.
			leakChecks := []string{"MUST NOT", "End this turn", "Re:"}
			for _, leak := range leakChecks {
				if msgpkg.LookupScalar(parsedMapping, leak) != "" {
					t.Errorf("%s id=%s: action-body content %q leaked as top-level key", p, raw.ID, leak)
				}
			}

			// 4. Sender must round-trip correctly (was a leak target).
			origMapping, _, ok := msgpkg.ParseFrontmatter(raw.Content)
			if ok {
				origSender := msgpkg.LookupScalar(origMapping, "sender")
				gotSender := msgpkg.LookupScalar(parsedMapping, "sender")
				if origSender != gotSender {
					t.Errorf("%s id=%s: sender changed from %q to %q", p, raw.ID, origSender, gotSender)
				}
			}

			// 5. Idempotent: compressing the result again must yield "".
			m2 := &provider.Message{Content: result, ID: raw.ID}
			if again := computeWakeCompressed(m2); again != "" {
				t.Errorf("%s id=%s: not idempotent — second pass produced new output of len %d", p, raw.ID, len(again))
			}

			// 6. Result must be at most as long as the original (compression
			//    is supposed to shrink, never grow).
			if len(result) > len(raw.Content) {
				t.Errorf("%s id=%s: compressed grew from %d to %d bytes", p, raw.ID, len(raw.Content), len(result))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	if s.actionMessages == 0 {
		t.Skipf("no action block scalar messages found in %d sessions / %d messages", s.filesScanned, s.messagesTotal)
	}
	t.Logf("scanned %d session files, %d total messages, %d with multi-line action, %d actually compressed",
		s.filesScanned, s.messagesTotal, s.actionMessages, s.compressed)
}

func TestApplySlideWindow_SkipsInjectedUserMessages(t *testing.T) {
	injectedContent := "---\nsource: telegram\nthread: t1\nsession: s1\ndelivery: d\nsender: user\ninjected: true\n---\n\nmid-turn message"
	normalContent := func(body string) string {
		return "---\nsource: telegram\nthread: t1\nsession: s1\ndelivery: d\nsender: user\n---\n\n" + body
	}

	messages := []provider.Message{
		{Role: "user", Content: normalContent("turn 1")},
		{Role: "assistant", Content: "reply 1"},
		{Role: "user", Content: normalContent("turn 2")},
		{Role: "user", Content: injectedContent}, // mid-turn injected, NOT a new turn boundary
		{Role: "assistant", Content: "reply 2"},
		{Role: "user", Content: normalContent("turn 3")},
		{Role: "assistant", Content: "reply 3"},
		{Role: "user", Content: normalContent("turn 4")},
		{Role: "assistant", Content: "reply 4"},
	}

	// 4 non-injected turns >= 2*2 → trim to last 2 turns (turns 3 and 4).
	// Injected user msg between turns 2 and 3 must not count toward the window.
	got := applySlideWindow(messages, 2)
	if len(got) != 4 {
		t.Fatalf("expected 4 messages after trim (turns 3+4), got %d", len(got))
	}
	if !strings.Contains(got[0].Content, "turn 3") {
		t.Errorf("expected first kept message to be turn 3, got: %q", got[0].Content)
	}
}

// dispatch no longer ends the turn, so a heartbeat turn can deliver with one
// dispatch and then end silently with another. It did something and must be
// kept.
func TestIsHeartbeatSkipTurn_DeliveredThenSilent(t *testing.T) {
	msgs := []provider.Message{
		{Role: "user", Content: "heartbeat wake", Source: "heartbeat"},
		{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[{"to":"session","body":"x","params":{"session_key":"cli"}}]}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c1", Content: "---\ntool: dispatch\noutcome: delivered\n---\nExecuted 1 send."},
		{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c2", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{"sends":[]}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c2", Content: "---\ntool: dispatch\noutcome: turn-terminated-silent\n---\nTurn terminated silently."},
	}
	if isHeartbeatSkipTurn(msgs) {
		t.Error("a turn that delivered before ending silently must NOT be trimmed")
	}
}

// A progress turn is trimmed only when the model's whole response was one
// direct dispatch({}). The wake carries the real progress action line, which
// names "event: turn_ended": the rule must not read the wake's wording.
func TestMarkHeartbeatTurns_ProgressBareSilentDispatch(t *testing.T) {
	wake := func(body string) provider.Message {
		return provider.Message{Role: "user", Source: "progress", Content: "---\nsource: progress\naction: 'A child you dispatched reports in: a running snapshot (not its result) or an `event: turn_ended` notice.'\n---\n\n" + body}
	}
	bare := func(id string) []provider.Message {
		return []provider.Message{
			{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: id, Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{}`}}}},
			{Role: "tool", Name: "dispatch", ToolCallID: id, Content: "---\noutcome: turn-terminated-silent\n---"},
		}
	}
	var msgs []provider.Message
	// 0: running snapshot, bare dispatch({}) -> trimmed.
	msgs = append(msgs, wake("⏳ still searching"))
	msgs = append(msgs, bare("c1")...)
	// 3: turn-ended notice, bare dispatch({}) -> trimmed too.
	msgs = append(msgs, wake("🏁 ended\n"+progressTurnEndedTag))
	msgs = append(msgs, bare("c2")...)
	// 6: snapshot answered with text -> kept.
	msgs = append(msgs, wake("⏳ halfway"), provider.Message{Role: "assistant", Content: "It is halfway through."})
	// 8: model read the child before ending silently -> kept.
	msgs = append(msgs, wake("🏁 ended\n"+progressTurnEndedTag),
		provider.Message{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c3", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: `{}`}}}},
		provider.Message{Role: "tool", Name: "exec", ToolCallID: "c3", Content: "ok"})
	msgs = append(msgs, bare("c4")...)

	markHeartbeatTurns(msgs)
	for _, k := range []int{0, 3} {
		if !strings.HasPrefix(msgs[k].Compressed, "[progress at ") || !msgs[k+1].HeartbeatTrim || !msgs[k+2].HeartbeatTrim {
			t.Errorf("turn at %d (bare dispatch({})) should be trimmed", k)
		}
	}
	for _, k := range []int{6, 8} {
		if msgs[k].Compressed != "" || msgs[k+1].HeartbeatTrim {
			t.Errorf("turn at %d did more than dispatch({}) and must be kept", k)
		}
	}
}

// A cron turn follows the heartbeat rule: trimmed when it ended silently and
// delivered nothing; kept when it spoke or delivered.
func TestMarkHeartbeatTurns_CronSilent(t *testing.T) {
	silent := func(id string) []provider.Message {
		return []provider.Message{
			{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: id, Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{}`}}}},
			{Role: "tool", Name: "dispatch", ToolCallID: id, Content: "---\noutcome: turn-terminated-silent\n---"},
		}
	}
	var msgs []provider.Message
	// 0: checked something, ended silently -> trimmed.
	msgs = append(msgs, provider.Message{Role: "user", Source: "cron", Content: "check the price"},
		provider.Message{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "exec", Arguments: `{}`}}}},
		provider.Message{Role: "tool", Name: "exec", ToolCallID: "c1", Content: "unchanged"})
	msgs = append(msgs, silent("c2")...)
	// 5: spoke to the user -> kept.
	msgs = append(msgs, provider.Message{Role: "user", Source: "cron", Content: "morning note"},
		provider.Message{Role: "assistant", Content: "Good morning."})
	// 7: delivered a dispatch before ending silently -> kept.
	msgs = append(msgs, provider.Message{Role: "user", Source: "cron", Content: "route"},
		provider.Message{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c3", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{}`}}}},
		provider.Message{Role: "tool", Name: "dispatch", ToolCallID: "c3", Content: "---\noutcome: delivered\n---"})
	msgs = append(msgs, silent("c4")...)

	markHeartbeatTurns(msgs)
	if !strings.HasPrefix(msgs[0].Compressed, "[cron at ") {
		t.Errorf("silent cron turn should get a cron marker, got %q", msgs[0].Compressed)
	}
	for j := 1; j < 5; j++ {
		if !msgs[j].HeartbeatTrim {
			t.Errorf("message %d of the silent cron turn should be trimmed", j)
		}
	}
	for j := 5; j < len(msgs); j++ {
		if msgs[j].Compressed != "" || msgs[j].HeartbeatTrim {
			t.Errorf("message %d belongs to a cron turn that reached someone and must be kept", j)
		}
	}
}

func TestCompressTier1_ShortToolResultKept(t *testing.T) {
	short := "---\ntool: grep\nstatus: ok\nlines: 0\npattern: foo\n---\n\nNo matches found."
	messages := []provider.Message{
		{Role: "tool", Name: "grep", ToolCallID: "c1", Content: short},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next2"},
		{Role: "assistant", Content: "ok2"},
		{Role: "user", Content: "next3"},
		{Role: "assistant", Content: "ok3"},
	}
	_, result := CompressTier1(messages)
	if result[0].Compressed != "" {
		t.Errorf("a result under %d bytes should stay as is, got %q", toolCompressMinBytes, result[0].Compressed)
	}
}

// A second Tier 1 pass must leave a trimmed cron turn's marker alone, or every
// run would rewrite it and report a change.
func TestCompressTier1_CronMarkerStable(t *testing.T) {
	msgs := []provider.Message{
		{Role: "user", Source: "cron", Content: "---\nsource: cron\naction: run it\n---\n\ncheck"},
		{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: `{}`}}}},
		{Role: "tool", Name: "dispatch", ToolCallID: "c1", Content: "---\noutcome: turn-terminated-silent\n---"},
		{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"},
		{Role: "user", Content: "c"}, {Role: "assistant", Content: "d"},
		{Role: "user", Content: "e"}, {Role: "assistant", Content: "f"},
	}
	_, first := CompressTier1(msgs)
	if !strings.HasPrefix(first[0].Compressed, "[cron at ") {
		t.Fatalf("first pass should mark the cron wake, got %q", first[0].Compressed)
	}
	modified, second := CompressTier1(first)
	if modified || second[0].Compressed != first[0].Compressed {
		t.Errorf("second pass changed a trimmed cron turn: modified=%v %q", modified, second[0].Compressed)
	}
}
