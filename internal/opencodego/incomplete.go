package opencodego

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// maxLoggedToolName bounds ToolName, which is model output and may be garbage.
const maxLoggedToolName = 64

// IncompleteToolCallError describes a tool call that cannot be used. It carries
// the shape of the call, never the argument text, so it is safe to log.
type IncompleteToolCallError struct {
	Kind      string // "tool call" (Chat Completions) or "tool use" (Messages)
	Index     int
	CallCount int // tool calls in the response, this one included

	MissingID, MissingName bool
	ToolName               string
	// ArgumentsProblem is empty when the arguments are valid, otherwise
	// "empty", "truncated", "syntax" or "not_object".
	ArgumentsProblem string
	ArgumentsLen     int   // bytes
	ErrorOffset      int64 // bytes read before a syntax error, 0 otherwise

	FinishReason                      string
	CompletionTokens, ReasoningTokens int
}

func (e *IncompleteToolCallError) Error() string {
	return fmt.Sprintf("OpenCode Go returned incomplete %s at index %d", e.Kind, e.Index)
}

// LogFields returns the diagnosis as logger key/value pairs.
func (e *IncompleteToolCallError) LogFields() []any {
	return []any{
		"toolIndex", e.Index, "toolCallCount", e.CallCount,
		"missingID", e.MissingID, "missingName", e.MissingName, "tool", e.ToolName,
		"argsProblem", e.ArgumentsProblem, "argsLen", e.ArgumentsLen, "argsErrorOffset", e.ErrorOffset,
		"finishReason", e.FinishReason,
		"completionTokens", e.CompletionTokens, "reasoningTokens", e.ReasoningTokens,
	}
}

// checkToolCall returns nil when the call has an id and a name. Arguments are
// passed through as received: the runner answers malformed ones with a tool
// error, so the model can send the call again.
func checkToolCall(call ToolCall, kind string, index, count int, response *Response) error {
	if call.ID != "" && call.Name != "" {
		return nil
	}
	problem, offset := toolInputProblem(call.Arguments)
	name := []rune(call.Name)
	if len(name) > maxLoggedToolName {
		name = name[:maxLoggedToolName]
	}
	return &IncompleteToolCallError{
		Kind: kind, Index: index, CallCount: count,
		MissingID: call.ID == "", MissingName: call.Name == "", ToolName: string(name),
		ArgumentsProblem: problem, ArgumentsLen: len(call.Arguments), ErrorOffset: offset,
		FinishReason:     response.FinishReason,
		CompletionTokens: response.Usage.CompletionTokens, ReasoningTokens: response.Usage.ReasoningTokens,
	}
}

func toolInputProblem(arguments string) (string, int64) {
	if strings.TrimSpace(arguments) == "" {
		return "empty", 0
	}
	var input map[string]json.RawMessage
	err := json.Unmarshal([]byte(arguments), &input)
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &syntax) && syntax.Error() == "unexpected end of JSON input":
		return "truncated", syntax.Offset
	case errors.As(err, &syntax):
		return "syntax", syntax.Offset
	case err != nil || input == nil:
		return "not_object", 0
	}
	return "", 0
}

// historicalArguments returns the arguments to replay for a past tool call,
// "{}" when the stored ones are not a JSON object.
func historicalArguments(arguments string) string {
	if problem, _ := toolInputProblem(arguments); problem != "" {
		return "{}"
	}
	return arguments
}
