// Package provider provides LLM provider implementations.
package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/linanwx/nagobot/logger"
	openai "github.com/openai/openai-go/v3"
	oaioption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

const (
	moonshotCNAPIBase     = "https://api.moonshot.cn/v1"
	moonshotGlobalAPIBase = "https://api.moonshot.ai/v1"
)

// kimiK31ProEfforts is Kimi K3.1 Pro's reasoning_effort enum. Reasoning is
// always on and the vendor default is max, the deepest tier, so a bare
// "kimi-k3.1-pro" sends no field and a bracket ("kimi-k3.1-pro[low]") picks a
// shallower one.
var kimiK31ProEfforts = []string{"low", "high", "max"}

// moonshotModels lists every registered model type, effort variants included.
// Every Kimi K3 model takes image input.
var moonshotModels = func() []string {
	models := []string{"kimi-k3", "kimi-k3.1-pro"}
	for _, e := range kimiK31ProEfforts {
		models = append(models, "kimi-k3.1-pro["+e+"]")
	}
	return models
}()

func moonshotWindows() map[string]int {
	windows := map[string]int{}
	for _, m := range moonshotModels {
		windows[m] = 1048576
	}
	return windows
}

func init() {
	RegisterProvider("moonshot-cn", ProviderRegistration{
		Models:         moonshotModels,
		VisionModels:   moonshotModels,
		ContextWindows: moonshotWindows(),
		EnvKey:         "MOONSHOT_API_KEY",
		EnvBase:        "MOONSHOT_API_BASE",
		Constructor: func(apiKey, apiBase, modelType, modelName string, maxTokens int, temperature float64) Provider {
			return newMoonshotProvider("moonshot-cn", apiKey, apiBase, moonshotCNAPIBase, modelType, modelName, maxTokens, temperature)
		},
	})

	RegisterProvider("moonshot-global", ProviderRegistration{
		Models:         moonshotModels,
		VisionModels:   moonshotModels,
		ContextWindows: moonshotWindows(),
		EnvKey:         "MOONSHOT_GLOBAL_API_KEY",
		EnvBase:        "MOONSHOT_GLOBAL_API_BASE",
		Constructor: func(apiKey, apiBase, modelType, modelName string, maxTokens int, temperature float64) Provider {
			return newMoonshotProvider("moonshot-global", apiKey, apiBase, moonshotGlobalAPIBase, modelType, modelName, maxTokens, temperature)
		},
	})
}

// MoonshotProvider implements the Provider interface for Moonshot native API.
type MoonshotProvider struct {
	providerName string
	apiKey       string
	apiBase      string
	modelName    string
	modelType    string
	maxTokens    int
	temperature  float64
	client       openai.Client
}

func moonshotRequestTemperature(modelType string, configured float64) (float64, bool) {
	base, _ := parseModelEffort(strings.TrimSpace(modelType))
	switch base {
	case "kimi-k3", "kimi-k3.1-pro":
		// K3 fixes sampling server-side (temperature 1.0, top_p 0.95) and the
		// parameters must be omitted from the request entirely. Returning 0
		// makes the caller skip setting Temperature.
		return 0, true
	}
	return configured, false
}

// moonshotReasoningEffort returns the top-level reasoning_effort value for
// the model, or "" when the parameter must not be sent. kimi-k3 has reasoning
// permanently on and accepts exactly one value, "max"; the K2.x
// chat_template_kwargs.thinking flag must NOT be sent to it. kimi-k3.1-pro
// sends the bracket tier when it is in the enum and nothing otherwise, which
// leaves the vendor default (max).
func moonshotReasoningEffort(modelType string) string {
	base, effort := parseModelEffort(strings.TrimSpace(modelType))
	switch base {
	case "kimi-k3":
		return "max"
	case "kimi-k3.1-pro":
		if slices.Contains(kimiK31ProEfforts, effort) {
			return effort
		}
	}
	return ""
}

// newMoonshotProvider creates a new Moonshot provider.
func newMoonshotProvider(providerName, apiKey, apiBase, defaultBase, modelType, modelName string, maxTokens int, temperature float64) *MoonshotProvider {
	if modelName == "" {
		modelName = modelType
	}
	// The tier rides on modelType; a bracket on the wire model name is a 400.
	modelName, _ = parseModelEffort(modelName)

	baseURL := normalizeSDKBaseURL(apiBase, defaultBase, "/chat/completions")
	client := openai.NewClient(
		oaioption.WithAPIKey(apiKey),
		oaioption.WithBaseURL(baseURL),
		oaioption.WithMaxRetries(sdkMaxRetries),
	)

	return &MoonshotProvider{
		providerName: providerName,
		apiKey:       apiKey,
		apiBase:      baseURL,
		modelName:    modelName,
		modelType:    modelType,
		maxTokens:    maxTokens,
		temperature:  temperature,
		client:       client,
	}
}

// Chat sends a chat completion request to Moonshot.
func (p *MoonshotProvider) Chat(ctx context.Context, req *Request) (ChatResult, error) {
	start := time.Now()
	inputChars := inputChars(req.Messages)

	messages, err := toOpenAIChatMessages(req.Messages, SupportsVision(p.providerName, p.modelType), false, false)
	if err != nil {
		return nil, fmt.Errorf("failed to convert messages: %w", err)
	}

	logger.Info(
		"moonshot request",
		"provider", p.providerName,
		"modelType", p.modelType,
		"modelName", p.modelName,
		"toolCount", len(req.Tools),
		"inputChars", inputChars,
	)

	chatReq := openai.ChatCompletionNewParams{
		Model:    shared.ChatModel(p.modelName),
		Messages: messages,
		Tools:    toOpenAIChatTools(req.Tools),
		// K2.x emits usage on the final stream chunk unprompted; kimi-k3 only
		// does so when explicitly asked. Without this the whole K3 turn
		// records zero tokens (breaking cache metrics and estimator ratios).
		StreamOptions: openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: openai.Bool(true),
		},
	}
	if p.maxTokens > 0 {
		chatReq.MaxTokens = openai.Int(int64(p.maxTokens))
	}
	requestTemp, forced := moonshotRequestTemperature(p.modelType, p.temperature)
	if requestTemp != 0 {
		chatReq.Temperature = openai.Float(requestTemp)
	}
	if forced && p.temperature != requestTemp {
		logger.Warn(
			"moonshot temperature adjusted for model constraints",
			"provider", p.providerName,
			"modelType", p.modelType,
			"configuredTemperature", p.temperature,
			"requestTemperature", requestTemp,
		)
	}

	if effort := moonshotReasoningEffort(p.modelType); effort != "" {
		chatReq.ReasoningEffort = shared.ReasoningEffort(effort)
	}

	var requestOpts []oaioption.RequestOption

	resp := &Response{ProviderLabel: p.providerName, ModelLabel: p.modelName}
	adapter := newStreamAdapter(ctx, resp)

	go func() {
		defer adapter.Finish()

		chatResp, streamReasoning, _, _, err := openAIStreamChat(ctx, p.client, chatReq, adapter, requestOpts...)
		if err != nil {
			logger.Error("moonshot request send error", "provider", p.providerName, "err", err)
			adapter.SetError(fmt.Errorf("request failed: %w", err))
			return
		}

		if len(chatResp.Choices) == 0 {
			logger.Error("moonshot no choices", "provider", p.providerName)
			adapter.SetError(fmt.Errorf("no choices in response"))
			return
		}

		choice := chatResp.Choices[0]
		toolCalls := fromOpenAIChatToolCalls(choice.Message.ToolCalls)
		reasoningTokens := chatResp.Usage.CompletionTokensDetails.ReasoningTokens
		rawMessage := choice.Message.RawJSON()
		rawResponse := chatResp.RawJSON()
		reasoningText := extractReasoningText(rawMessage)
		if reasoningText == "" && streamReasoning != "" {
			reasoningText = streamReasoning
		}
		finalContent := choice.Message.Content
		finalContent = resolveContentWithReasoningFallback(finalContent, reasoningText, "moonshot", toolCalls)

		logger.Info(
			"moonshot response",
			"provider", p.providerName,
			"modelType", p.modelType,
			"modelName", p.modelName,
			"finishReason", choice.FinishReason,
			"reasoningInResponse", reasoningTokens > 0 || strings.TrimSpace(reasoningText) != "",
			"hasToolCalls", len(toolCalls) > 0,
			"toolCallCount", len(toolCalls),
			"promptTokens", chatResp.Usage.PromptTokens,
			"completionTokens", chatResp.Usage.CompletionTokens,
			"reasoningTokens", reasoningTokens,
			"cachedTokens", chatResp.Usage.PromptTokensDetails.CachedTokens,
			"totalTokens", chatResp.Usage.TotalTokens,
			"outputChars", len(choice.Message.Content),
			"latencyMs", time.Since(start).Milliseconds(),
		)
		logger.Debug(
			"moonshot raw output",
			"provider", p.providerName,
			"rawMessage", rawMessage,
			"rawResponse", rawResponse,
			"reasoningText", reasoningText,
		)

		resp.Content = finalContent
		resp.ReasoningContent = reasoningText
		resp.ToolCalls = toolCalls
		resp.Usage = Usage{
			PromptTokens:     int(chatResp.Usage.PromptTokens),
			CompletionTokens: int(chatResp.Usage.CompletionTokens),
			TotalTokens:      int(chatResp.Usage.TotalTokens),
			CachedTokens:     int(chatResp.Usage.PromptTokensDetails.CachedTokens),
			ReasoningTokens:  int(reasoningTokens),
		}
	}()

	return adapter.Result(), nil
}
