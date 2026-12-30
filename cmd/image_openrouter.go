package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/linanwx/nagobot/config"
)

// ============================================================================
// Provider: openrouter (OpenRouter unified Images API)
//
// Endpoint: POST /api/v1/images, JSON, for both generation and editing.
// Reference images ride input_references as base64 data URLs. There is no
// mask field: OpenRouter's `markup` is an annotation overlay, not "transparent
// = editable", so --mask is refused on this route instead of being dropped
// (dropping it would edit the whole image). Returns data[].b64_json.
// ============================================================================

const openrouterImagesEndpointDefault = "https://openrouter.ai/api/v1/images"

type openrouterImageRef struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

type openrouterImgRequest struct {
	Model             string               `json:"model"`
	Prompt            string               `json:"prompt"`
	InputReferences   []openrouterImageRef `json:"input_references,omitempty"`
	N                 int                  `json:"n,omitempty"`
	Size              string               `json:"size,omitempty"`
	Quality           string               `json:"quality,omitempty"`
	OutputFormat      string               `json:"output_format,omitempty"`
	OutputCompression *int                 `json:"output_compression,omitempty"`
	Background        string               `json:"background,omitempty"`
}

type openrouterImgResponse struct {
	Data []struct {
		B64JSON string `json:"b64_json"`
	} `json:"data"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// openrouterImageModel maps the OpenAI and MAI model names the skill documents onto
// OpenRouter's vendor-prefixed ids; a name that already has a vendor prefix
// is passed through, so other vendors' image models stay reachable.
func openrouterImageModel(model string) string {
	if strings.Contains(model, "/") {
		return model
	}
	if strings.HasPrefix(model, "mai-image-") {
		return "microsoft/" + model
	}
	return "openai/" + model
}

func openrouterImagesEndpoint(pc *config.ProviderConfig) string {
	if base := strings.TrimRight(pc.APIBase, "/"); base != "" {
		return base + "/images"
	}
	return openrouterImagesEndpointDefault
}

// openrouterImages runs one request and returns the decoded images.
func openrouterImages(cfg *config.Config, req openrouterImgRequest) ([][]byte, int, int, error) {
	pc := cfg.Providers.OpenRouter
	if pc == nil || pc.APIKey == "" {
		return nil, 0, 0, fmt.Errorf("openrouter apiKey not configured (run `nagobot set-provider-key openrouter`)")
	}
	req.Model = openrouterImageModel(req.Model)

	respBytes, statusCode, err := doImagePOST(openrouterImagesEndpoint(pc), pc.APIKey, req)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("openrouter request failed: %w", err)
	}
	var parsed openrouterImgResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, 0, 0, fmt.Errorf("openrouter parse (HTTP %d): %w; body: %s",
			statusCode, err, truncateGenImg(string(respBytes), 400))
	}
	if statusCode != http.StatusOK {
		msg := "unknown error"
		if parsed.Error != nil && parsed.Error.Message != "" {
			msg = parsed.Error.Message
		}
		return nil, 0, 0, fmt.Errorf("openrouter HTTP %d: %s", statusCode, msg)
	}
	if len(parsed.Data) == 0 {
		return nil, 0, 0, fmt.Errorf("openrouter returned no images: %s", truncateGenImg(string(respBytes), 400))
	}
	out := make([][]byte, 0, len(parsed.Data))
	for i, d := range parsed.Data {
		if d.B64JSON == "" {
			return nil, 0, 0, fmt.Errorf("openrouter data[%d].b64_json is empty", i)
		}
		raw, err := base64.StdEncoding.DecodeString(d.B64JSON)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("openrouter data[%d] b64 decode: %w", i, err)
		}
		out = append(out, raw)
	}
	return out, parsed.Usage.PromptTokens, parsed.Usage.CompletionTokens, nil
}

func openrouterCompression(format string, compression int) (*int, error) {
	if format == "png" || compression < 0 {
		return nil, nil
	}
	if compression > 100 {
		return nil, fmt.Errorf("--compression must be 0-100")
	}
	return &compression, nil
}

func generateViaOpenRouter(cfg *config.Config, p imageGenParams) (imageGenResult, error) {
	comp, err := openrouterCompression(p.Format, p.Compression)
	if err != nil {
		return imageGenResult{}, err
	}
	// MAI models return one image per request and reject n > 1.
	requests, perRequest := 1, p.N
	if strings.HasPrefix(openrouterImageModel(p.Model), "microsoft/") {
		requests, perRequest = p.N, 1
	}
	var result imageGenResult
	for i := 0; i < requests; i++ {
		imgs, in, out, err := openrouterImages(cfg, openrouterImgRequest{
			Model: p.Model, Prompt: p.Prompt, N: perRequest, Size: p.Size, Quality: p.Quality,
			OutputFormat: p.Format, OutputCompression: comp, Background: p.Background,
		})
		if err != nil {
			return imageGenResult{}, err
		}
		result.Bytes = append(result.Bytes, imgs...)
		result.InputTokens += in
		result.OutputTokens += out
	}
	return result, nil
}

func editViaOpenRouter(cfg *config.Config, p editParams) (editResult, error) {
	if p.Mask != "" {
		return editResult{}, fmt.Errorf("--mask is not supported on --provider openrouter (it has no mask field); use --provider openai for masked edits")
	}
	comp, err := openrouterCompression(p.Format, p.Compression)
	if err != nil {
		return editResult{}, err
	}
	refs := make([]openrouterImageRef, 0, len(p.Images))
	for i, path := range p.Images {
		url, err := imageDataURL(path)
		if err != nil {
			return editResult{}, fmt.Errorf("image[%d] %s: %w", i, path, err)
		}
		var ref openrouterImageRef
		ref.Type = "image_url"
		ref.ImageURL.URL = url
		refs = append(refs, ref)
	}
	imgs, in, out, err := openrouterImages(cfg, openrouterImgRequest{
		Model: p.Model, Prompt: p.Prompt, InputReferences: refs, Size: p.Size, Quality: p.Quality,
		OutputFormat: p.Format, OutputCompression: comp, Background: p.Background,
	})
	if err != nil {
		return editResult{}, err
	}
	return editResult{Bytes: imgs[0], InputTokens: in, OutputTokens: out}, nil
}

// imageDataURL reads a local image into a base64 data URL.
func imageDataURL(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	ct := contentTypeForExt(filepath.Ext(path))
	if ct == "application/octet-stream" {
		ct = http.DetectContentType(raw)
	}
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(raw), nil
}
