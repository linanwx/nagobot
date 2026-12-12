package opencodego

import (
	"encoding/json"
	"testing"
)

func marshalled(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Claude caches only at explicit breakpoints: one at the end of the static
// system block, one on the last block of the conversation.
func TestClaudeMessagesCarryCacheBreakpoints(t *testing.T) {
	req := Request{Model: "claude-haiku-5-5", Messages: []Message{
		{Role: "system", Content: "static rules"},
		{Role: "system", Content: "today and USER.md"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
		{Role: "user", Content: "next"},
	}}
	wire, err := messagesRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	body := marshalled(t, wire)
	system := body["system"].([]any)
	if len(system) != 2 {
		t.Fatalf("system blocks = %d, want 2 (static, dynamic): %v", len(system), system)
	}
	first, second := system[0].(map[string]any), system[1].(map[string]any)
	if first["text"] != "static rules" || first["cache_control"] == nil {
		t.Errorf("static block must carry the breakpoint: %v", first)
	}
	if second["cache_control"] != nil {
		t.Errorf("dynamic block must not carry a breakpoint: %v", second)
	}
	msgs := body["messages"].([]any)
	marks := 0
	for i, m := range msgs {
		for _, c := range m.(map[string]any)["content"].([]any) {
			if c.(map[string]any)["cache_control"] != nil {
				marks++
				if i != len(msgs)-1 {
					t.Errorf("breakpoint on message %d, want only the last", i)
				}
			}
		}
	}
	if marks != 1 {
		t.Errorf("conversation breakpoints = %d, want 1", marks)
	}
}

// Qwen's Messages endpoint is not Anthropic's: it keeps the plain string
// system prompt and gets no cache_control.
func TestQwenMessagesKeepStringSystem(t *testing.T) {
	req := Request{Model: "qwen4-max", Messages: []Message{
		{Role: "system", Content: "a"}, {Role: "system", Content: "b"}, {Role: "user", Content: "hi"},
	}}
	wire, err := messagesRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	body := marshalled(t, wire)
	if body["system"] != "a\n\nb" {
		t.Errorf("system = %v, want joined string", body["system"])
	}
	if containsKey(body, "cache_control") {
		t.Error("qwen request must not carry cache_control")
	}
}

func containsKey(v any, key string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if k == key || containsKey(val, key) {
				return true
			}
		}
	case []any:
		for _, val := range x {
			if containsKey(val, key) {
				return true
			}
		}
	}
	return false
}

// Chat Completions gets one leading system message, byte-identical to the
// joined prompt, so chat templates that expect a single one keep working.
func TestChatJoinsLeadingSystemMessages(t *testing.T) {
	wire, err := chatRequest(Request{Model: "glm-5.3", Messages: []Message{
		{Role: "system", Content: "static"}, {Role: "system", Content: "dynamic"}, {Role: "user", Content: "hi"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := marshalled(t, wire)
	msgs := body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["content"] != "static\n\ndynamic" {
		t.Fatalf("messages = %v", msgs)
	}
}
