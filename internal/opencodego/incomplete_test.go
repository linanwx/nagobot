package opencodego

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestIncompleteToolCallDiagnosis(t *testing.T) {
	const secret = "private words"
	cases := []struct {
		name, id, tool, args string
		problem              string
		offset               int64
	}{
		{"missing id", "", "read_file", `{"path":"a"}`, "", 0},
		{"missing name", "c1", "", `{"path":"a"}`, "", 0},
		{"missing id, empty", "", "read_file", "", "empty", 0},
		{"missing id, truncated", "", "read_file", `{"path":"` + secret, "truncated", 22},
		{"missing id, syntax", "", "read_file", `{"path" "` + secret + `"}`, "syntax", 9},
		{"missing id, not object", "", "read_file", `["` + secret + `"]`, "not_object", 0},
	}
	for _, tc := range cases {
		chat, messages := toolCallStreams(tc.id, tc.tool, tc.args)
		_, chatErr := readChat(strings.NewReader(chat), func(Delta) {})
		_, messagesErr := readMessages(strings.NewReader(messages), func(Delta) {}, "claude-haiku-5-5")
		for finish, err := range map[string]error{"tool_calls": chatErr, "tool_use": messagesErr} {
			t.Run(tc.name+"/"+finish, func(t *testing.T) {
				var got *IncompleteToolCallError
				if !errors.As(err, &got) {
					t.Fatalf("err = %v, want IncompleteToolCallError", err)
				}
				if got.MissingID != (tc.id == "") || got.MissingName != (tc.tool == "") || got.ToolName != tc.tool ||
					got.ArgumentsProblem != tc.problem || got.ErrorOffset != tc.offset || got.ArgumentsLen != len(tc.args) ||
					got.CallCount != 1 || got.FinishReason != finish || got.CompletionTokens != 7 {
					t.Fatalf("diagnosis = %+v", got)
				}
				if logged := fmt.Sprint(got, got.LogFields()); strings.Contains(logged, "private") {
					t.Fatalf("argument text leaked: %s", logged)
				}
			})
		}
	}
}

// toolCallStreams returns one tool call as a Chat Completions stream and as a
// Messages stream.
func toolCallStreams(id, tool, args string) (chat, messages string) {
	encoded, _ := json.Marshal(args)
	chat = fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"completion_tokens\":7,\"completion_tokens_details\":{\"reasoning_tokens\":3}}}\n\ndata: [DONE]\n\n", id, tool, encoded)
	messages = fmt.Sprintf("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":%q,\"name\":%q}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7}}\n\ndata: {\"type\":\"message_stop\"}\n\n", id, tool, encoded)
	return chat, messages
}

func TestMalformedToolArgumentsReachTheCaller(t *testing.T) {
	for _, args := range []string{"", `{"path":"a`, `{"path" "a"}`, `["a"]`, "null", "{}", `{"path":"a"}`} {
		chat, messages := toolCallStreams("c1", "read_file", args)
		fromChat, chatErr := readChat(strings.NewReader(chat), func(Delta) {})
		fromMessages, messagesErr := readMessages(strings.NewReader(messages), func(Delta) {}, "claude-haiku-5-5")
		if chatErr != nil || messagesErr != nil {
			t.Fatalf("%q: chat err = %v, messages err = %v", args, chatErr, messagesErr)
		}
		for _, response := range []*Response{fromChat, fromMessages} {
			if len(response.ToolCalls) != 1 || response.ToolCalls[0] != (ToolCall{ID: "c1", Name: "read_file", Arguments: args}) {
				t.Fatalf("%q: tool calls = %+v", args, response.ToolCalls)
			}
		}
	}
}

func TestMalformedHistoricalArgumentsAreSentAsEmptyObject(t *testing.T) {
	for args, want := range map[string]string{
		"": "{}", `{"path":"a`: "{}", `["a"]`: "{}", "null": "{}", `{"path":"a"}`: `{"path":"a"}`,
	} {
		history := []Message{
			{Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "read_file", Arguments: args}}},
			{Role: "tool", ToolCallID: "c1", Content: "Error: malformed tool call arguments"},
		}
		chat, err := chatRequest(Request{Model: "glm-5.3", Messages: history})
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if got := chat.Messages[1].ToolCalls[0].Function.Arguments; got != want {
			t.Errorf("chat: %q sent as %q, want %q", args, got, want)
		}
		messages, err := messagesRequest(Request{Model: "claude-haiku-5-5", Messages: history})
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		var use struct {
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(messages.Messages[1].Content[0], &use); err != nil {
			t.Fatal(err)
		}
		if string(use.Input) != want {
			t.Errorf("messages: %q sent as %s, want %s", args, use.Input, want)
		}
	}
}
