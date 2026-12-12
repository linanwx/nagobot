// Package opencodego is a self-contained inference client for OpenCode Go.
// Its wire formats, model catalog, transport and streaming parser belong to
// this gateway, independently of native model providers and their SDKs.
package opencodego

import (
	"encoding/json"
	"strings"
)

type Request struct {
	Model     string
	Effort    string
	MaxTokens int
	Messages  []Message
	Tools     []Tool
}

type Message struct {
	Role, Content, ReasoningContent string
	ReasoningDetails                json.RawMessage
	Images                          []Image
	ToolCalls                       []ToolCall
	ToolCallID                      string
}

type Image struct{ MIMEType, Data string }
type Tool struct {
	Name, Description string
	Parameters        map[string]any
}
type ToolCall struct{ ID, Name, Arguments string }
type Response struct {
	Content, ReasoningContent string
	ReasoningDetails          json.RawMessage
	ToolCalls                 []ToolCall
	Usage                     Usage
	FinishReason              string
}
type Usage struct{ PromptTokens, CompletionTokens, TotalTokens, CachedTokens, ReasoningTokens, CacheWriteTokens int }
type Delta struct{ Type, Text, ToolName string }

type Model struct {
	ID            string
	ContextWindow int
	Vision        bool
	Efforts       []string
}

var catalog = []Model{
	{"glm-5.3-flash", 1000000, true, []string{"low", "high", "max"}},
	{"glm-5.3", 1000000, false, []string{"low", "high", "max"}},
	{"deepseek-v4.1-flash", 1000000, true, []string{"low", "high", "max"}},
	{"deepseek-v4-pro", 1000000, false, []string{"high", "max"}},
	// glm-5.4 answered a solid red image "Black" on this route (2026-12-12),
	// so it is not registered for vision; see provider/zhipu.go.
	{"glm-5.4", 1000000, false, []string{"low", "high", "max"}},
	// Kimi K3.1 Pro accepted a made-up reasoning_effort with 200 on this
	// route, so a tier cannot be shown to reach the model: bare only, which
	// leaves the vendor default (max).
	{"kimi-k3.1-pro", 1048576, true, nil},
	{"minimax-m4", 1000000, true, []string{"low", "medium", "high", "xhigh", "max"}},
	{"minimax-m3.1-flash", 1000000, true, []string{"low", "medium", "high", "xhigh", "max"}},
	// MiMo V2.6 takes none|low|medium|high (the gateway's own 400 lists
	// them). The flash model does not reason without a tier: measured 0
	// reasoning tokens bare, so pick e.g. "mimo-v2.6-flash[high]".
	{"mimo-v2.6-pro", 1048576, true, []string{"none", "low", "medium", "high"}},
	{"mimo-v2.6-flash", 1048576, true, []string{"none", "low", "medium", "high"}},
	{"claude-haiku-5-5", 1000000, true, []string{"low", "medium", "high", "xhigh", "max"}},
	{"qwen3.8-flash", 1000000, true, []string{"none", "low", "medium", "xhigh"}},
	{"qwen4-max", 1000000, true, []string{"none", "low", "high", "xhigh"}},
	{"step-5", 1000000, true, []string{"low", "medium", "high", "xhigh", "max"}},
	// Tencent Hy4 and Hy4 flash: 1,048,576 context but 983,040 max input, so
	// the input limit is what the compression and trim budget may use.
	{"hy4", 983040, true, []string{"none", "high"}},
	{"hy4-flash", 983040, true, []string{"none", "high"}},
}

// routeOutputLimits caps output on Go routes that accept less than the
// configured maxTokens may ask for: Step 5 and the Hy4 models, whose
// model-wide output limit is 65,536.
var routeOutputLimits = map[string]int{
	"step-5":    65536,
	"hy4":       65536,
	"hy4-flash": 65536,
}

// usesMessages reports whether a model is served on the gateway's Anthropic
// Messages endpoint rather than Chat Completions.
func usesMessages(model string) bool { return model == "claude-haiku-5-5" || isQwen(model) }

// isQwen marks the Qwen models, which speak Messages with enabled/disabled
// thinking and unsigned reasoning instead of Haiku's adaptive thinking.
func isQwen(model string) bool { return strings.HasPrefix(model, "qwen") }

func Models() []Model {
	models := append([]Model(nil), catalog...)
	for i := range models {
		models[i].Efforts = append([]string(nil), models[i].Efforts...)
	}
	return models
}

func ModelInfo(id string) (Model, bool) {
	for _, model := range Models() {
		if model.ID == id {
			return model, true
		}
	}
	return Model{}, false
}
