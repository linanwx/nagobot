// Package provider provides LLM provider implementations.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/linanwx/nagobot/logger"
	openai "github.com/openai/openai-go/v3"
	oaioption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

func extractReasoningText(rawMessage string) string {
	if rawMessage == "" {
		return ""
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(rawMessage), &payload); err != nil {
		return ""
	}

	for _, key := range []string{"reasoning", "reasoning_content", "thinking", "thinking_content"} {
		v, ok := payload[key]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			return t
		default:
			b, err := json.Marshal(t)
			if err == nil {
				return string(b)
			}
		}
	}

	// Fallback: extract text from reasoning_details array (Gemini thought_signature responses).
	if details, ok := payload["reasoning_details"]; ok {
		if arr, ok := details.([]any); ok {
			var texts []string
			for _, item := range arr {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if t, ok := m["text"].(string); ok && strings.TrimSpace(t) != "" {
					texts = append(texts, t)
				} else if s, ok := m["summary"].(string); ok && strings.TrimSpace(s) != "" {
					texts = append(texts, s)
				}
			}
			if len(texts) > 0 {
				return strings.Join(texts, "\n")
			}
		}
	}

	return ""
}

// extractReasoningDetails extracts the reasoning_details array from a raw message JSON.
// Returns nil if the field is absent, null, or empty.
func extractReasoningDetails(rawMessage string) json.RawMessage {
	if rawMessage == "" {
		return nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawMessage), &payload); err != nil {
		return nil
	}
	details, ok := payload["reasoning_details"]
	if !ok || len(details) == 0 || string(details) == "null" || string(details) == "[]" {
		return nil
	}
	return details
}

const (
	openRouterAPIBase = "https://openrouter.ai/api/v1"
)

// openRouterModelMeta holds per-model OpenRouter request options.
type openRouterModelMeta struct {
	ThinkingOpts  []oaioption.RequestOption // thinking/reasoning mode activation
	ProviderOrder []string                  // preferred upstream provider(s)
	FixedSampling bool                      // vendor fixes sampling; never send temperature
	Efforts       []string                  // tiers registered as "model[effort]" aliases
}

var openRouterModels = map[string]openRouterModelMeta{
	// No ThinkingOpts on either GLM entry, which leaves the vendor default —
	// max, the DEEPEST tier on this family, since low < high < max and an
	// absent field selects max. Both entries used to pin "high" as a cost
	// choice; measured through this route, that is 91/150/141 reasoning tokens
	// against 632/798/1032 for no field, and on the native route the same dial
	// costs ~36x on tool-calling turns specifically (see zhipu.go, which
	// carries the full measurement and what it did to production).
	//
	// The tier is chosen per routing rule by a bracket suffix on the NATIVE
	// route only ("glm-5.3-flash[low]"): neither entry declares Efforts, so no
	// bracketed alias is registered for them here.
	//
	// The upstream pin is separate and load-bearing on day one: Z.AI and Novita
	// both serve fp8, but a Cloudflare host is already listed at quantization
	// "unknown" for twice the price, which is exactly the silent substitution
	// the pins exist to stop.
	"z-ai/glm-5.3": {
		ProviderOrder: []string{"z-ai"},
	},
	"z-ai/glm-5.3-flash": {
		ProviderOrder: []string{"z-ai"},
	},
	"z-ai/glm-5.4": {
		ProviderOrder: []string{"z-ai"},
	},
	// No ThinkingOpts: DeepSeek turns thinking on by itself, which is exactly
	// what the native route's bare alias sends.
	//
	// The pin is no longer precautionary. Where the retired vision-exp route
	// had DeepSeek as its only upstream, V4.1-Flash is served by three —
	// DeepSeek (quantization unreported), Novita (unreported) and DeepInfra at
	// fp8 — so unpinned, two identical requests can be answered by two
	// different sets of weights with nothing in the response saying so.
	"deepseek/deepseek-v4.1-flash": {
		ProviderOrder: []string{"deepseek"},
	},
	// gemini-3.8-flash replaces 3.7-flash, which Google deprecated and now
	// answers by routing to 3.8 on its own API. "medium" is carried over and
	// is inside 3.8's thinking levels (low / medium / high); "minimal" is not
	// and returns an error, so it must not be used here.
	"google/gemini-3.8-flash": {
		ThinkingOpts: []oaioption.RequestOption{
			oaioption.WithJSONSet("reasoning", map[string]any{"effort": "medium"}),
		},
		ProviderOrder: []string{"google-ai-studio"},
	},
	"google/gemini-3.5-flash-lite": {
		ProviderOrder: []string{"google-ai-studio"},
	},
	"openai/gpt-5.4-mini": {
		ThinkingOpts: []oaioption.RequestOption{
			oaioption.WithJSONSet("reasoning", map[string]any{"effort": "high"}),
		},
		ProviderOrder: []string{"openai"},
	},
	// The entries below are pinned to their own vendor's upstream, and on
	// these models the pin is not a formality — it is the whole reason the
	// native providers could be removed. OpenRouter served mimo-v2.5-pro from 7
	// hosts and minimax-m3 from 13, at quantizations from bf16 down to fp4 and
	// several reported as "unknown". Unpinned, "the model" means whichever host
	// OpenRouter picked that minute. Pinned to the vendor, it means the same
	// weights the deleted native route reached.
	//
	// MiMo V2.6 replaces V2.5, which OpenRouter no longer lists (2026-12): a
	// route to a model the catalog dropped fails every request. "high" is
	// load-bearing on the flash model: measured 2026-12-12 it returns 0
	// reasoning tokens with no field and ~430 with high; the pro model reasons
	// either way.
	"xiaomi/mimo-v2.6-pro": {
		ThinkingOpts: []oaioption.RequestOption{
			oaioption.WithJSONSet("reasoning", map[string]any{"effort": "high"}),
		},
		ProviderOrder: []string{"xiaomi"},
	},
	"xiaomi/mimo-v2.6-flash": {
		ThinkingOpts: []oaioption.RequestOption{
			oaioption.WithJSONSet("reasoning", map[string]any{"effort": "high"}),
		},
		ProviderOrder: []string{"xiaomi"},
	},
	// minimax-m3 had NO entry at all, which is the failure mode
	// TestGemini38FlashRegistration's comment describes: a registered model
	// missing from this map gets the zero-value meta, so it shipped with
	// thinking OFF (the native route turns it on for exactly this model) and no
	// upstream pin, on the model with the widest quantization spread of any we
	// route. Registered window stays 524288, which is what the Minimax upstream
	// serves — the catalog's 1048576 is some other host's number.
	"minimax/minimax-m3": {
		ThinkingOpts: []oaioption.RequestOption{
			oaioption.WithJSONSet("reasoning", map[string]any{"effort": "high"}),
		},
		ProviderOrder: []string{"minimax"},
	},
	// No ThinkingOpts on M4 / M3.1 Flash: thinking cannot be turned off on
	// either and the vendor default is max. Measured 2026-12-12 on the Go
	// route, every named tier below max gave 0 reasoning tokens on most
	// tool-calling turns, while the bare request kept reasoning on answer
	// turns; on this route the bare request reasoned on both.
	"minimax/minimax-m4": {
		ProviderOrder: []string{"minimax"},
	},
	"minimax/minimax-m3.1-flash": {
		ProviderOrder: []string{"minimax"},
	},
	// Kimi K3.1 Pro has ~40 upstreams on OpenRouter, most of them fp4 /
	// mxfp4; the pin keeps it on Moonshot's own endpoint. No ThinkingOpts:
	// reasoning is always on and the vendor default is max.
	"moonshotai/kimi-k3.1-pro": {
		ProviderOrder: []string{"moonshotai"},
	},
	// Reasoning is always on and the vendor default is max. The bare id sends
	// no effort; a bracket ("moonshotai/kimi-k3.2-flash[low]") picks a tier.
	// Moonshot fixes temperature at 1.0 for this model and documents that
	// requests must omit it.
	"moonshotai/kimi-k3.2-flash": {
		ProviderOrder: []string{"moonshotai"},
		FixedSampling: true,
		Efforts:       []string{"low", "medium", "high", "xhigh", "max"},
	},
}

// withOpenRouterEfforts registers one "model[effort]" alias per declared tier,
// with the base model's capabilities and window. The capability lists are keyed
// on the alias, so an alias missing from VisionModels would drop every image.
func withOpenRouterEfforts(reg ProviderRegistration) ProviderRegistration {
	expand := func(models []string) []string {
		var out []string
		for _, m := range models {
			out = append(out, m)
			for _, e := range openRouterModels[m].Efforts {
				out = append(out, m+"["+e+"]")
			}
		}
		return out
	}
	for _, m := range reg.Models {
		for _, e := range openRouterModels[m].Efforts {
			reg.ContextWindows[m+"["+e+"]"] = reg.ContextWindows[m]
		}
	}
	reg.Models = expand(reg.Models)
	reg.VisionModels = expand(reg.VisionModels)
	reg.AudioModels = expand(reg.AudioModels)
	return reg
}

func init() {
	RegisterProvider("openrouter", withOpenRouterEfforts(ProviderRegistration{
		Models:       []string{"z-ai/glm-5.3", "z-ai/glm-5.3-flash", "z-ai/glm-5.4", "deepseek/deepseek-v4.1-flash", "minimax/minimax-m3", "minimax/minimax-m4", "minimax/minimax-m3.1-flash", "moonshotai/kimi-k3.1-pro", "moonshotai/kimi-k3.2-flash", "google/gemini-3.8-flash", "google/gemini-3.5-flash-lite", "openai/gpt-5.4-mini", "xiaomi/mimo-v2.6-pro", "xiaomi/mimo-v2.6-flash"},
		VisionModels: []string{"z-ai/glm-5.3-flash", "deepseek/deepseek-v4.1-flash", "minimax/minimax-m3", "minimax/minimax-m4", "minimax/minimax-m3.1-flash", "moonshotai/kimi-k3.1-pro", "moonshotai/kimi-k3.2-flash", "google/gemini-3.8-flash", "google/gemini-3.5-flash-lite", "openai/gpt-5.4-mini", "xiaomi/mimo-v2.6-pro", "xiaomi/mimo-v2.6-flash"},
		AudioModels:  []string{"google/gemini-3.8-flash", "google/gemini-3.5-flash-lite", "xiaomi/mimo-v2.6-pro", "xiaomi/mimo-v2.6-flash"},
		ContextWindows: map[string]int{
			// 1000000, not the 262144 this line carried from 2026-06 (d574abb,
			// where it arrived with z-ai/glm-5.2) to 2026-08-26. 262144 was
			// never any GLM's context window: it is both kimi-k2.6's window
			// (that model has since been retired), and glm-5.2's max OUTPUT, which
			// the catalog still reports as exactly that. Whichever it was
			// copied from, it then rode a rename (5.2 → 5.3) untouched, because
			// a window that is only too SMALL raises no error — it just
			// compresses and trims a 1M-context model at a quarter of its
			// capacity, forever, silently. The sole pinned upstream (Z.AI)
			// serves 1,048,576 and the vendor doc says "1M 上下文窗口"; 1000000
			// is what the native zhipu routes register, and one model must not
			// carry two different windows on two routes.
			"z-ai/glm-5.3":               1000000,
			"z-ai/glm-5.3-flash":         1000000,
			"z-ai/glm-5.4":               1000000,
			"moonshotai/kimi-k3.1-pro":   1048576,
			"moonshotai/kimi-k3.2-flash": 1048576,
			// 1000000, not the catalog's 1048576: the vendor documents 1M and
			// the native deepseek route registers 1000000, and one model must
			// not carry two different windows on two routes.
			"deepseek/deepseek-v4.1-flash": 1000000,
			"minimax/minimax-m3":           524288,
			// MiniMax documents 1M for both (models.dev, vendor page); the
			// catalog's 1048576 is a host figure, and one model must not carry
			// two windows on two routes (opencode-go registers 1000000).
			"minimax/minimax-m4":           1000000,
			"minimax/minimax-m3.1-flash":   1000000,
			"google/gemini-3.8-flash":      1048576,
			"google/gemini-3.5-flash-lite": 1048576,
			"openai/gpt-5.4-mini":          400000,
			"xiaomi/mimo-v2.6-pro":         1048576,
			"xiaomi/mimo-v2.6-flash":       1048576,
		},
		EnvKey:  "OPENROUTER_API_KEY",
		EnvBase: "OPENROUTER_API_BASE",
		Constructor: func(apiKey, apiBase, modelType, modelName string, maxTokens int, temperature float64) Provider {
			return newOpenRouterProvider(apiKey, apiBase, modelType, modelName, maxTokens, temperature)
		},
	}))
}

// OpenRouterProvider implements the Provider interface for OpenRouter.
type OpenRouterProvider struct {
	apiKey      string
	apiBase     string
	modelName   string
	modelType   string // nagobot-facing alias (may carry an [effort] bracket)
	effort      string // tier from the bracket; "" = send the model's defaults
	meta        openRouterModelMeta
	maxTokens   int
	temperature float64
	client      openai.Client
}

// newOpenRouterProvider creates a new OpenRouter provider.
func newOpenRouterProvider(apiKey, apiBase, modelType, modelName string, maxTokens int, temperature float64) *OpenRouterProvider {
	if modelName == "" {
		modelName = modelType
	}
	// The bracket never reaches the wire, and the meta (upstream pin included)
	// is keyed on the bare id.
	modelName, _ = parseModelEffort(modelName)
	base, effort := parseModelEffort(modelType)
	meta := openRouterModels[base]
	if !slices.Contains(meta.Efforts, effort) {
		effort = ""
	}

	baseURL := normalizeSDKBaseURL(apiBase, openRouterAPIBase, "/chat/completions")
	client := openai.NewClient(
		oaioption.WithAPIKey(apiKey),
		oaioption.WithBaseURL(baseURL),
		oaioption.WithHeader("HTTP-Referer", "https://github.com/linanwx/nagobot"),
		oaioption.WithHeader("X-Title", "nagobot"),
		oaioption.WithMaxRetries(sdkMaxRetries),
	)

	return &OpenRouterProvider{
		apiKey:      apiKey,
		apiBase:     baseURL,
		modelName:   modelName,
		modelType:   modelType,
		effort:      effort,
		meta:        meta,
		maxTokens:   maxTokens,
		temperature: temperature,
		client:      client,
	}
}

func toOpenAIChatMessages(messages []Message, visionCapable, audioCapable, pdfCapable bool) ([]openai.ChatCompletionMessageParamUnion, error) {
	messages = JoinLeadingSystemMessages(messages)
	result := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages))

	// Pending media parts accumulated across consecutive tool messages. OpenAI
	// requires every tool message after assistant.tool_calls to appear back-to-
	// back, so we cannot inject a synthetic user message between them. Instead
	// we defer all media into a single synthetic user message that is flushed
	// when we hit the next non-tool role (or end of loop).
	var pendingParts []openai.ChatCompletionContentPartUnionParam
	var pendingMarkers []MediaMarker
	flushPendingMedia := func() {
		if len(pendingParts) == 0 {
			return
		}
		var hint strings.Builder
		hint.WriteString("[Media returned by the tool call(s) above:")
		for _, marker := range pendingMarkers {
			hint.WriteString("\n- ")
			hint.WriteString(marker.FilePath)
			hint.WriteString(" (")
			hint.WriteString(marker.MimeType)
			hint.WriteString(")")
		}
		hint.WriteString("]")
		parts := append([]openai.ChatCompletionContentPartUnionParam{
			openai.TextContentPart(hint.String()),
		}, pendingParts...)
		result = append(result, openai.ChatCompletionMessageParamUnion{
			OfUser: &openai.ChatCompletionUserMessageParam{
				Content: openai.ChatCompletionUserMessageParamContentUnion{
					OfArrayOfContentParts: parts,
				},
			},
		})
		pendingParts = nil
		pendingMarkers = nil
	}

	collectMediaPart := func(marker MediaMarker) {
		isImage := strings.HasPrefix(marker.MimeType, "image/")
		isAudio := strings.HasPrefix(marker.MimeType, "audio/")
		isPDF := marker.MimeType == "application/pdf"
		if (isImage && !visionCapable) || (isAudio && !audioCapable) || (isPDF && !pdfCapable) {
			return
		}
		if !isImage && !isAudio && !isPDF {
			return
		}
		b64, err := ReadFileAsBase64(marker.FilePath)
		if err != nil {
			return
		}
		if isImage || isPDF {
			pendingParts = append(pendingParts, openai.ChatCompletionContentPartUnionParam{
				OfImageURL: &openai.ChatCompletionContentPartImageParam{
					ImageURL: openai.ChatCompletionContentPartImageImageURLParam{
						URL: "data:" + marker.MimeType + ";base64," + b64,
					},
				},
			})
		} else if isAudio {
			ext := strings.TrimPrefix(marker.MimeType, "audio/")
			if ext == "mpeg" {
				ext = "mp3"
			}
			pendingParts = append(pendingParts, openai.InputAudioContentPart(
				openai.ChatCompletionContentPartInputAudioInputAudioParam{
					Data:   b64,
					Format: ext,
				},
			))
		}
		pendingMarkers = append(pendingMarkers, marker)
	}

	for _, m := range messages {
		// Any non-tool role breaks the assistant→tool→tool→… chain, so flush
		// the deferred synthetic-user (media) message before emitting it.
		if m.Role != "tool" {
			flushPendingMedia()
		}
		switch m.Role {
		case "system":
			result = append(result, openai.SystemMessage(m.Content))
		case "user":
			if len(m.Media) > 0 {
				_, markers := ParseMediaMarkers(strings.Join(m.Media, "\n"))
				var parts []openai.ChatCompletionContentPartUnionParam
				parts = append(parts, openai.TextContentPart(m.Content))
				for _, marker := range markers {
					isImage := strings.HasPrefix(marker.MimeType, "image/")
					isAudio := strings.HasPrefix(marker.MimeType, "audio/")
					isPDF := marker.MimeType == "application/pdf"
					if (isImage && !visionCapable) || (isAudio && !audioCapable) || (isPDF && !pdfCapable) {
						continue
					}
					if !isImage && !isAudio && !isPDF {
						continue
					}
					b64, err := ReadFileAsBase64(marker.FilePath)
					if err != nil {
						continue
					}
					if isImage || isPDF {
						parts = append(parts, openai.ChatCompletionContentPartUnionParam{
							OfImageURL: &openai.ChatCompletionContentPartImageParam{
								ImageURL: openai.ChatCompletionContentPartImageImageURLParam{
									URL: "data:" + marker.MimeType + ";base64," + b64,
								},
							},
						})
					} else if isAudio {
						ext := strings.TrimPrefix(marker.MimeType, "audio/")
						if ext == "mpeg" {
							ext = "mp3"
						}
						parts = append(parts, openai.InputAudioContentPart(
							openai.ChatCompletionContentPartInputAudioInputAudioParam{
								Data:   b64,
								Format: ext,
							},
						))
					}
				}
				result = append(result, openai.ChatCompletionMessageParamUnion{
					OfUser: &openai.ChatCompletionUserMessageParam{
						Content: openai.ChatCompletionUserMessageParamContentUnion{
							OfArrayOfContentParts: parts,
						},
					},
				})
			} else {
				result = append(result, openai.UserMessage(m.Content))
			}
		case "tool":
			cleanedText, markers := ParseMediaMarkers(m.Content)
			result = append(result, openai.ToolMessage(cleanedText, m.ToolCallID))
			// Chat Completions doesn't support media in tool messages. Defer
			// the media into a synthetic user message that is flushed after
			// the run of consecutive tool messages ends — otherwise we would
			// break OpenAI's "tool messages must follow tool_calls back-to-
			// back" contract on parallel tool calls.
			for _, marker := range markers {
				collectMediaPart(marker)
			}
			if len(m.Media) > 0 {
				_, mediaMarkers := ParseMediaMarkers(strings.Join(m.Media, "\n"))
				for _, marker := range mediaMarkers {
					collectMediaPart(marker)
				}
			}
		case "assistant":
			assistant := openai.ChatCompletionAssistantMessageParam{}
			if contentStr := strings.TrimSpace(m.Content); contentStr != "" {
				assistant.Content.OfString = openai.String(contentStr)
			}
			extras := map[string]any{}
			if reasoningContent := strings.TrimSpace(m.ReasoningContent); reasoningContent != "" {
				extras["reasoning_content"] = reasoningContent
			}
			// NOTE: reasoning_details (containing provider-specific signatures) are
			// intentionally NOT forwarded. OpenRouter may route to different upstream
			// providers between requests (e.g. Anthropic direct → Amazon Bedrock),
			// and thinking-block signatures are only valid for the originating provider.
			if len(extras) > 0 {
				assistant.SetExtraFields(extras)
			}

			if len(m.ToolCalls) > 0 {
				assistant.ToolCalls = make([]openai.ChatCompletionMessageToolCallUnionParam, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					if tc.Type != "" && tc.Type != "function" {
						return nil, fmt.Errorf("unsupported assistant tool call type: %s", tc.Type)
					}
					args := tc.Function.Arguments
					if !json.Valid([]byte(args)) {
						args = "{}"
					}
					assistant.ToolCalls = append(assistant.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
						OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
							ID: tc.ID,
							Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
								Name:      tc.Function.Name,
								Arguments: args,
							},
						},
					})
				}
			}

			result = append(result, openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant})
		default:
			return nil, fmt.Errorf("unsupported message role: %s", m.Role)
		}
	}
	// Flush any media deferred from a trailing run of tool messages.
	flushPendingMedia()

	return result, nil
}

func toOpenAIChatTools(tools []ToolDef) []openai.ChatCompletionToolUnionParam {
	result := make([]openai.ChatCompletionToolUnionParam, 0, len(tools))
	for _, t := range tools {
		functionDef := shared.FunctionDefinitionParam{
			Name:       t.Function.Name,
			Parameters: shared.FunctionParameters(t.Function.Parameters),
		}
		if t.Function.Description != "" {
			functionDef.Description = openai.String(t.Function.Description)
		}

		result = append(result, openai.ChatCompletionToolUnionParam{
			OfFunction: &openai.ChatCompletionFunctionToolParam{Function: functionDef},
		})
	}
	return result
}

func fromOpenAIChatToolCalls(calls []openai.ChatCompletionMessageToolCallUnion) []ToolCall {
	result := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		if call.Type != "function" {
			continue
		}
		result = append(result, ToolCall{
			ID:   call.ID,
			Type: "function",
			Function: FunctionCall{
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			},
		})
	}
	return result
}

// openAIStreamChat executes a streaming chat completion via the OpenAI SDK.
// It emits text and tool-call deltas through the adapter and accumulates the
// full response. Returns the accumulated ChatCompletion and any reasoning
// content extracted from streaming delta extra fields.
func openAIStreamChat(ctx context.Context, client openai.Client, params openai.ChatCompletionNewParams, adapter *streamAdapter, opts ...oaioption.RequestOption) (*openai.ChatCompletion, string, string, float64, error) {
	stream := client.Chat.Completions.NewStreaming(ctx, params, opts...)

	var acc openai.ChatCompletionAccumulator
	var reasoning strings.Builder
	var toolCallSignaled bool
	// SDK's AddChunk sums Usage across chunks via +=, which is correct for
	// providers that emit usage only on the final chunk (OpenAI, Moonshot,
	// Zhipu). But some upstreams emit the full usage on every chunk, causing
	// N× inflation. Track the last non-zero usage and overwrite acc.Usage
	// before returning so both cases produce the correct final value.
	var lastUsage openai.CompletionUsage
	var sawUsage bool
	// OpenRouter puts non-OpenAI fields at the chunk root (`provider`) and
	// inside usage (`cost`). The accumulator discards RawJSON, so capture them
	// per-chunk via ExtraFields. First non-empty value wins for provider;
	// cost comes from whichever chunk carries usage.
	var upstream string
	var cost float64
	for stream.Next() {
		chunk := stream.Current()
		acc.AddChunk(chunk)

		if upstream == "" {
			if raw := chunk.JSON.ExtraFields["provider"].Raw(); raw != "" && raw != "null" {
				var s string
				if json.Unmarshal([]byte(raw), &s) == nil {
					upstream = s
				}
			}
		}

		if chunk.Usage.TotalTokens > 0 || chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 {
			lastUsage = chunk.Usage
			sawUsage = true
			if raw := chunk.Usage.JSON.ExtraFields["cost"].Raw(); raw != "" && raw != "null" {
				var c float64
				if json.Unmarshal([]byte(raw), &c) == nil {
					cost = c
				}
			}
		}

		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			adapter.EmitText(delta.Content)
		}
		if len(delta.ToolCalls) > 0 && !toolCallSignaled {
			toolCallSignaled = true
			if name := delta.ToolCalls[0].Function.Name; name != "" {
				adapter.EmitToolCall(name)
			}
		}
		// Accumulate reasoning from non-standard extra fields.
		// Models return reasoning text in different delta fields:
		//   - "reasoning_content": DeepSeek, Moonshot, Zhipu, Minimax
		//   - "reasoning": Qwen via OpenRouter (and other Alibaba-routed models)
		for _, field := range []string{"reasoning_content", "reasoning"} {
			rc := delta.JSON.ExtraFields[field]
			raw := rc.Raw()
			if raw != "" && raw != "null" {
				var s string
				if json.Unmarshal([]byte(raw), &s) == nil && s != "" {
					reasoning.WriteString(s)
					adapter.EmitReasoning(s)
					break
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, "", "", 0, err
	}

	if sawUsage {
		acc.Usage = lastUsage
	}

	return &acc.ChatCompletion, reasoning.String(), upstream, cost, nil
}

// Chat sends a chat completion request to OpenRouter.
func (p *OpenRouterProvider) Chat(ctx context.Context, req *Request) (ChatResult, error) {
	start := time.Now()
	inputChars := inputChars(req.Messages)

	vision := SupportsVision("openrouter", p.modelType)
	input := req.Messages
	if vision {
		input = limitImageBytes(input, openRouterImageBytes)
	}
	messages, err := toOpenAIChatMessages(input, vision, SupportsAudio("openrouter", p.modelType), SupportsPDF("openrouter", p.modelType))
	if err != nil {
		return nil, fmt.Errorf("failed to convert messages: %w", err)
	}

	meta := p.meta
	thinkingEnabled := len(meta.ThinkingOpts) > 0
	logger.Info(
		"openrouter request",
		"provider", "openrouter",
		"modelType", p.modelType,
		"modelName", p.modelName,
		"thinkingEnabled", thinkingEnabled,
		"reasoningEffort", p.effort,
		"toolCount", len(req.Tools),
		"inputChars", inputChars,
	)

	chatReq := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(p.modelName),
		Messages: messages,
		Tools:    toOpenAIChatTools(req.Tools),
	}
	if p.maxTokens > 0 {
		chatReq.MaxTokens = openai.Int(int64(p.maxTokens))
	}
	if p.temperature != 0 && !meta.FixedSampling {
		chatReq.Temperature = openai.Float(p.temperature)
	}

	requestOpts := []oaioption.RequestOption{}
	requestOpts = append(requestOpts, meta.ThinkingOpts...)
	if p.effort != "" {
		requestOpts = append(requestOpts, oaioption.WithJSONSet("reasoning", map[string]any{"effort": p.effort}))
	}
	if len(meta.ProviderOrder) > 0 {
		requestOpts = append(requestOpts,
			oaioption.WithJSONSet("provider.order", meta.ProviderOrder),
		)
	}

	sessionKey := SessionKeyFromContext(ctx)
	toolsH, toolCount := hashChatToolParams(chatReq.Tools)
	prefixes := hashChatMessagePrefixes(chatReq.Messages)
	logger.Info(
		"openrouter prefix-hash",
		"provider", "openrouter",
		"sessionKey", sessionKey,
		"toolsH", toolsH,
		"toolCount", toolCount,
		"msgCount", len(chatReq.Messages),
		"prefixes", prefixes,
	)
	dumpFirstMessage("openrouter", sessionKey, chatReq.Messages)

	resp := &Response{ProviderLabel: "openrouter", ModelLabel: p.modelName}
	adapter := newStreamAdapter(ctx, resp)

	go func() {
		defer adapter.Finish()

		chatResp, streamReasoning, upstream, cost, err := openAIStreamChat(ctx, p.client, chatReq, adapter, requestOpts...)
		if err != nil {
			logger.Error("openrouter request send error", "provider", "openrouter", "err", err)
			adapter.SetError(fmt.Errorf("request failed: %w", err))
			return
		}

		if len(chatResp.Choices) == 0 {
			logger.Error("openrouter no choices", "provider", "openrouter")
			adapter.SetError(fmt.Errorf("no choices in response"))
			return
		}

		choice := chatResp.Choices[0]
		toolCalls := fromOpenAIChatToolCalls(choice.Message.ToolCalls)
		reasoningTokens := chatResp.Usage.CompletionTokensDetails.ReasoningTokens
		rawMessage := choice.Message.RawJSON()
		reasoningText := extractReasoningText(rawMessage)
		if reasoningText == "" && streamReasoning != "" {
			reasoningText = streamReasoning
		}
		reasoningDetails := extractReasoningDetails(rawMessage)
		finalContent := choice.Message.Content
		// Cut off while still reasoning: the reasoning is not an answer, so
		// the fallback below must not deliver it as one.
		if choice.FinishReason == "length" && strings.TrimSpace(finalContent) == "" && len(toolCalls) == 0 {
			logger.Error("openrouter output limit reached before any answer", "provider", "openrouter",
				"modelType", p.modelType, "maxTokens", p.maxTokens, "reasoningTokens", reasoningTokens)
			adapter.SetError(fmt.Errorf("%s reached the output limit (%d tokens) before writing an answer; use a lower reasoning tier or raise thread.maxTokens", p.modelType, p.maxTokens))
			return
		}
		finalContent = resolveContentWithReasoningFallback(finalContent, reasoningText, "openrouter", toolCalls)

		cachedTokens := chatResp.Usage.PromptTokensDetails.CachedTokens
		logger.Info(
			"openrouter response",
			"provider", "openrouter",
			"upstream", upstream,
			"modelType", p.modelType,
			"modelName", p.modelName,
			"servedModel", chatResp.Model,
			"finishReason", choice.FinishReason,
			"reasoningInResponse", reasoningTokens > 0,
			"hasToolCalls", len(toolCalls) > 0,
			"toolCallCount", len(toolCalls),
			"promptTokens", chatResp.Usage.PromptTokens,
			"completionTokens", chatResp.Usage.CompletionTokens,
			"reasoningTokens", reasoningTokens,
			"cachedTokens", cachedTokens,
			"totalTokens", chatResp.Usage.TotalTokens,
			"costUSD", cost,
			"outputChars", len(choice.Message.Content),
			"latencyMs", time.Since(start).Milliseconds(),
		)
		logger.Debug(
			"openrouter raw output",
			"rawMessage", rawMessage,
			"reasoningText", reasoningText,
		)

		resp.Content = finalContent
		resp.ReasoningContent = reasoningText
		resp.ReasoningDetails = reasoningDetails
		resp.ToolCalls = toolCalls
		resp.Usage = Usage{
			PromptTokens:     int(chatResp.Usage.PromptTokens),
			CompletionTokens: int(chatResp.Usage.CompletionTokens),
			TotalTokens:      int(chatResp.Usage.TotalTokens),
			CachedTokens:     int(cachedTokens),
			ReasoningTokens:  int(reasoningTokens),
		}
	}()

	return adapter.Result(), nil
}
