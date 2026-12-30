package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/linanwx/nagobot/config"
)

// ============================================================================
// Provider: qwen (Alibaba Cloud Model Studio, OpenAI-compatible Images API)
//
// Endpoint: POST {base}/images/generations, JSON, for both generation and
// editing: reference images ride `image` as base64 data URLs. There is no
// /images/edits, no mask, no quality and no output_format on this route, and
// the result is always PNG. Options it cannot honor are refused rather than
// dropped. usage is image metering, not tokens, so token counts stay 0.
// ============================================================================

const (
	// qwenProvider holds only an image key; it is not an LLM provider and is
	// not registered in the provider package.
	qwenProvider = "qwen"

	// qwenAPIBaseDefault is the Singapore domain. Keys are regional: another
	// region, or a workspace domain, goes in providers.qwen.apiBase.
	qwenAPIBaseDefault = "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"

	qwenMaxReferences = 10
)

type qwenImgRequest struct {
	Model          string   `json:"model"`
	Prompt         string   `json:"prompt"`
	Image          []string `json:"image,omitempty"`
	N              int      `json:"n"`
	Size           string   `json:"size,omitempty"`
	ResponseFormat string   `json:"response_format"`
	ForceRGBA      bool     `json:"force_rgba,omitempty"`
}

type qwenImgResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error,omitempty"`
}

// checkQwenOptions refuses the shared flags this API has no field for.
func checkQwenOptions(quality, format string, compression int) error {
	if quality != "" {
		return fmt.Errorf("--quality is not supported on --provider qwen; omit it")
	}
	if format != "png" {
		return fmt.Errorf("--provider qwen always returns png; omit --format")
	}
	if compression >= 0 {
		return fmt.Errorf("--compression is not supported on --provider qwen; omit it")
	}
	return nil
}

// qwenImage runs one request. b64_json allows only n=1, so every call returns
// exactly one image.
func qwenImage(cfg *config.Config, req qwenImgRequest) ([]byte, error) {
	pc := cfg.Providers.Qwen
	if pc == nil || pc.APIKey == "" {
		return nil, fmt.Errorf("qwen apiKey not configured (run `nagobot set-provider-key --provider qwen --api-key YOUR_KEY`)")
	}
	base := strings.TrimRight(pc.APIBase, "/")
	if base == "" {
		base = qwenAPIBaseDefault
	}
	req.N = 1
	req.ResponseFormat = "b64_json"

	respBytes, statusCode, err := doImagePOST(base+"/images/generations", pc.APIKey, req)
	if err != nil {
		return nil, fmt.Errorf("qwen request failed: %w", err)
	}
	var parsed qwenImgResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("qwen parse (HTTP %d): %w; body: %s",
			statusCode, err, truncateGenImg(string(respBytes), 400))
	}
	if statusCode != http.StatusOK || parsed.Error != nil {
		msg := truncateGenImg(string(respBytes), 400)
		if parsed.Error != nil && parsed.Error.Message != "" {
			msg = fmt.Sprintf("%s (%s)", parsed.Error.Message, parsed.Error.Code)
		}
		return nil, fmt.Errorf("qwen HTTP %d: %s", statusCode, msg)
	}
	if len(parsed.Data) == 0 || parsed.Data[0].B64JSON == "" {
		return nil, fmt.Errorf("qwen returned no image: %s", truncateGenImg(string(respBytes), 400))
	}
	raw, err := base64.StdEncoding.DecodeString(parsed.Data[0].B64JSON)
	if err != nil {
		return nil, fmt.Errorf("qwen b64 decode: %w", err)
	}
	return raw, nil
}

func generateViaQwen(cfg *config.Config, p imageGenParams) (imageGenResult, error) {
	if err := checkQwenOptions(p.Quality, p.Format, p.Compression); err != nil {
		return imageGenResult{}, err
	}
	var out imageGenResult
	for i := 0; i < p.N; i++ {
		raw, err := qwenImage(cfg, qwenImgRequest{
			Model: p.Model, Prompt: p.Prompt, Size: p.Size, ForceRGBA: p.Background == "transparent",
		})
		if err != nil {
			return imageGenResult{}, fmt.Errorf("image %d of %d: %w", i+1, p.N, err)
		}
		out.Bytes = append(out.Bytes, raw)
	}
	return out, nil
}

func editViaQwen(cfg *config.Config, p editParams) (editResult, error) {
	if p.Mask != "" {
		return editResult{}, fmt.Errorf("--mask is not supported on --provider qwen; use --provider openai for masked edits")
	}
	if len(p.Images) > qwenMaxReferences {
		return editResult{}, fmt.Errorf("--provider qwen accepts at most %d --image references (got %d)", qwenMaxReferences, len(p.Images))
	}
	if err := checkQwenOptions(p.Quality, p.Format, p.Compression); err != nil {
		return editResult{}, err
	}
	refs := make([]string, 0, len(p.Images))
	for i, path := range p.Images {
		url, err := imageDataURL(path)
		if err != nil {
			return editResult{}, fmt.Errorf("image[%d] %s: %w", i, path, err)
		}
		refs = append(refs, url)
	}
	raw, err := qwenImage(cfg, qwenImgRequest{
		Model: p.Model, Prompt: p.Prompt, Image: refs, Size: p.Size, ForceRGBA: p.Background == "transparent",
	})
	if err != nil {
		return editResult{}, err
	}
	return editResult{Bytes: raw}, nil
}
