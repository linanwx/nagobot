package provider

import (
	"context"
	"encoding/json"
	"testing"
)

// The thread sends its system prompt as two messages: the static part and the
// per-session part.
var splitPrompt = []Message{
	{Role: "system", Content: "static rules"},
	{Role: "system", Content: "today and USER.md"},
	{Role: "user", Content: "hi"},
}

// From GPT-6.2 OpenAI reads top-level `instructions` after the input and bills
// it uncached on every request, so the system prompt must ride as developer
// items at the head of the input, static first, on every model (as Codex
// does), and `instructions` must never be sent. Asserted on the marshalled
// body: a parameter in the wrong place returns 200 and only costs money.
func TestResponsesSendsSystemPromptAsLeadingDeveloperItems(t *testing.T) {
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.1-sol", "gpt-5.5"} {
		p := newOpenAIProvider("key", "", model, model, 4096, 0)
		body, err := p.buildRequestBody(context.Background(), &Request{Messages: splitPrompt})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(body)
		var wire struct {
			Instructions *string `json:"instructions"`
			Input        []struct {
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"input"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Instructions != nil {
			t.Errorf("%s: top-level instructions sent; it is billed uncached from GPT-6.2 on", model)
		}
		if len(wire.Input) != 3 {
			t.Fatalf("%s: input items = %d, want 3", model, len(wire.Input))
		}
		for i, want := range []string{"static rules", "today and USER.md"} {
			item := wire.Input[i]
			if item.Role != "developer" || len(item.Content) != 1 || item.Content[0].Type != "input_text" || item.Content[0].Text != want {
				t.Errorf("%s: input[%d] = %+v, want developer %q", model, i, item, want)
			}
		}
		if wire.Input[2].Role != "user" {
			t.Errorf("%s: input[2] role = %q, want user", model, wire.Input[2].Role)
		}
	}
}

// Chat Completions vendors get one system message whose text is exactly the
// joined prompt, so a chat template that expects a single leading system
// message keeps working and the cached prefix is the same bytes as before.
func TestChatCompletionsJoinTheSplitSystemPrompt(t *testing.T) {
	chat, err := toOpenAIChatMessages(splitPrompt, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(chat)
	var msgs []map[string]any
	_ = json.Unmarshal(raw, &msgs)
	if len(msgs) != 2 || msgs[0]["role"] != "system" || msgs[0]["content"] != "static rules\n\ntoday and USER.md" {
		t.Errorf("openai-compatible messages = %v", msgs)
	}

	ds := toDSMessages(splitPrompt, false)
	if len(ds) != 2 || ds[0].Role != "system" || ds[0].Content != "static rules\n\ntoday and USER.md" {
		t.Errorf("deepseek messages = %+v", ds)
	}
}

func TestJoinLeadingSystemMessagesLeavesLaterSystemsAlone(t *testing.T) {
	in := []Message{{Role: "system", Content: "a"}, {Role: "user", Content: "u"}, {Role: "system", Content: "later"}}
	out := JoinLeadingSystemMessages(in)
	if len(out) != 3 || out[2].Content != "later" {
		t.Errorf("got %+v", out)
	}
}
