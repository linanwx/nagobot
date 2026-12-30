package cmd

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/config"
)

func openrouterTestServer(t *testing.T, got *map[string]any) (*config.Config, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/images" {
			t.Errorf("path = %q, want /api/v1/images", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing bearer")
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, got); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		img := base64.StdEncoding.EncodeToString([]byte("fake-png"))
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"` + img + `"}],"usage":{"prompt_tokens":12,"completion_tokens":34,"total_tokens":46}}`))
	}))
	cfg := &config.Config{}
	cfg.Providers.OpenRouter = &config.ProviderConfig{APIKey: "test-key", APIBase: srv.URL + "/api/v1"}
	return cfg, srv.Close
}

func TestEditViaOpenRouterSendsReferencesAsDataURLs(t *testing.T) {
	var got map[string]any
	cfg, done := openrouterTestServer(t, &got)
	defer done()

	dir := t.TempDir()
	a := filepath.Join(dir, "a.png")
	b := filepath.Join(dir, "b.jpg")
	_ = os.WriteFile(a, []byte("png-bytes"), 0o644)
	_ = os.WriteFile(b, []byte("jpg-bytes"), 0o644)

	res, err := editViaOpenRouter(cfg, editParams{
		Images: []string{a, b}, Prompt: "combine image 1 and image 2",
		Model: "gpt-image-2.6-flare", Format: "webp", Compression: 80, Quality: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Bytes) != "fake-png" || res.InputTokens != 12 || res.OutputTokens != 34 {
		t.Fatalf("result = %q %d %d", res.Bytes, res.InputTokens, res.OutputTokens)
	}
	if got["model"] != "openai/gpt-image-2.6-flare" {
		t.Errorf("model = %v", got["model"])
	}
	if got["output_format"] != "webp" || got["output_compression"] != float64(80) || got["quality"] != "medium" {
		t.Errorf("params = %v", got)
	}
	refs, _ := got["input_references"].([]any)
	if len(refs) != 2 {
		t.Fatalf("input_references = %v", got["input_references"])
	}
	want := []string{
		"data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png-bytes")),
		"data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("jpg-bytes")),
	}
	for i, r := range refs {
		m := r.(map[string]any)
		url := m["image_url"].(map[string]any)["url"]
		if m["type"] != "image_url" || url != want[i] {
			t.Errorf("ref %d = %v", i, m)
		}
	}
	if _, ok := got["mask"]; ok {
		t.Errorf("mask must never be sent")
	}
}

func TestEditViaOpenRouterRefusesMask(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.OpenRouter = &config.ProviderConfig{APIKey: "unused", APIBase: "http://127.0.0.1:1"}
	_, err := editViaOpenRouter(cfg, editParams{Images: []string{"x.png"}, Mask: "m.png", Prompt: "p", Model: "m", Format: "png", Compression: -1})
	if err == nil || !strings.Contains(err.Error(), "--provider openai") {
		t.Fatalf("err = %v", err)
	}
}

func TestGenerateViaOpenRouter(t *testing.T) {
	var got map[string]any
	cfg, done := openrouterTestServer(t, &got)
	defer done()

	res, err := generateViaOpenRouter(cfg, imageGenParams{
		Model: "google/some-image-model", Prompt: "a cat", N: 1, Format: "png", Compression: 50, Background: "transparent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bytes) != 1 {
		t.Fatalf("got %d images", len(res.Bytes))
	}
	if got["model"] != "google/some-image-model" {
		t.Errorf("vendor-prefixed model must pass through, got %v", got["model"])
	}
	if _, ok := got["output_compression"]; ok {
		t.Errorf("png must not send output_compression")
	}
	if _, ok := got["input_references"]; ok {
		t.Errorf("generation must not send input_references")
	}
	if got["background"] != "transparent" {
		t.Errorf("background = %v", got["background"])
	}
}

func TestGenerateViaOpenRouterSendsOneRequestPerImage(t *testing.T) {
	var got map[string]any
	cfg, done := openrouterTestServer(t, &got)
	defer done()

	res, err := generateViaOpenRouter(cfg, imageGenParams{
		Model: defaultOpenRouterImageModel, Prompt: "a cat", N: 3, Format: "png", Compression: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bytes) != 3 || res.InputTokens != 36 || res.OutputTokens != 102 {
		t.Fatalf("result = %d images, %d/%d tokens", len(res.Bytes), res.InputTokens, res.OutputTokens)
	}
	if got["n"] != float64(1) {
		t.Errorf("n = %v, want 1", got["n"])
	}
}

func TestImageModelDefaultFollowsProvider(t *testing.T) {
	for _, c := range []struct{ provider, model, want string }{
		{"openrouter", "", "microsoft/mai-image-2.7"},
		{"openai", " ", "gpt-image-2.6-flare"},
		{"openrouter", "vendor/other", "vendor/other"},
	} {
		if got := imageModelFor(c.provider, c.model); got != c.want {
			t.Errorf("imageModelFor(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}
