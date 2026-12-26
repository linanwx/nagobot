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
		{"empty", "c1", "read_file", "", "empty", 0},
		{"truncated", "c1", "read_file", `{"path":"` + secret, "truncated", 22},
		{"syntax", "c1", "read_file", `{"path" "` + secret + `"}`, "syntax", 9},
		{"not object", "c1", "read_file", `["` + secret + `"]`, "not_object", 0},
		{"null", "c1", "read_file", `null`, "not_object", 0},
	}
	for _, tc := range cases {
		args, _ := json.Marshal(tc.args)
		chat := fmt.Sprintf("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":%q,\"function\":{\"name\":%q,\"arguments\":%s}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"completion_tokens\":7,\"completion_tokens_details\":{\"reasoning_tokens\":3}}}\n\ndata: [DONE]\n\n", tc.id, tc.tool, args)
		messages := fmt.Sprintf("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":%q,\"name\":%q}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7}}\n\ndata: {\"type\":\"message_stop\"}\n\n", tc.id, tc.tool, args)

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
