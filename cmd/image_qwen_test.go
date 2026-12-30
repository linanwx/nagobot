package cmd

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/config"
)

func qwenTestServer(t *testing.T, status int, body string) (*config.Config, *[]map[string]any) {
	t.Helper()
	var reqs []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compatible-mode/v1/images/generations" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing bearer")
		}
		var got map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("request is not JSON: %v", err)
		}
		reqs = append(reqs, got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	cfg := &config.Config{}
	cfg.Providers.Qwen = &config.ProviderConfig{APIKey: "test-key", APIBase: srv.URL + "/compatible-mode/v1/"}
	return cfg, &reqs
}

func qwenOK() string {
	return `{"created":1,"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString([]byte("fake-png")) + `"}],"usage":{"output_width":1024}}`
}

func TestGenerateViaQwen(t *testing.T) {
	cfg, reqs := qwenTestServer(t, 200, qwenOK())
	res, err := generateViaQwen(cfg, imageGenParams{
		Model: "qwen-image-3.5", Prompt: "a cat", N: 2, Size: "1024x1024", Format: "png", Compression: -1, Background: "transparent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bytes) != 2 || string(res.Bytes[0]) != "fake-png" {
		t.Fatalf("result = %q", res.Bytes)
	}
	if len(*reqs) != 2 {
		t.Fatalf("b64_json allows only n=1, want 2 requests, got %d", len(*reqs))
	}
	got := (*reqs)[0]
	if got["n"] != float64(1) || got["response_format"] != "b64_json" || got["size"] != "1024x1024" || got["force_rgba"] != true {
		t.Errorf("params = %v", got)
	}
	// The API answers 400 to a null or empty image field.
	if _, ok := got["image"]; ok {
		t.Errorf("generation must not send image")
	}
}

func TestEditViaQwenSendsReferencesInOrder(t *testing.T) {
	cfg, reqs := qwenTestServer(t, 200, qwenOK())
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.png"), filepath.Join(dir, "b.jpg")
	_ = os.WriteFile(a, []byte("png-bytes"), 0o644)
	_ = os.WriteFile(b, []byte("jpg-bytes"), 0o644)

	res, err := editViaQwen(cfg, editParams{Images: []string{a, b}, Prompt: "combine", Model: "qwen-image-3.5", Format: "png", Compression: -1})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Bytes) != "fake-png" {
		t.Fatalf("bytes = %q", res.Bytes)
	}
	refs, _ := (*reqs)[0]["image"].([]any)
	if len(refs) != 2 ||
		refs[0] != "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte("png-bytes")) ||
		refs[1] != "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString([]byte("jpg-bytes")) {
		t.Errorf("image = %v", refs)
	}
	if _, ok := (*reqs)[0]["force_rgba"]; ok {
		t.Errorf("force_rgba must be sent only for a transparent background")
	}
}

func TestQwenRefusesOptionsItCannotHonor(t *testing.T) {
	cfg, reqs := qwenTestServer(t, 200, qwenOK())
	base := editParams{Images: []string{"x.png"}, Prompt: "p", Model: "m", Format: "png", Compression: -1}
	for name, mutate := range map[string]func(*editParams){
		"--mask":        func(p *editParams) { p.Mask = "m.png" },
		"--quality":     func(p *editParams) { p.Quality = "medium" },
		"--format":      func(p *editParams) { p.Format = "webp" },
		"--compression": func(p *editParams) { p.Compression = 80 },
		"--image":       func(p *editParams) { p.Images = make([]string, qwenMaxReferences+1) },
	} {
		p := base
		mutate(&p)
		if _, err := editViaQwen(cfg, p); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(*reqs) != 0 {
		t.Errorf("a refused option must not reach the API")
	}
}

func TestQwenReportsAPIError(t *testing.T) {
	cfg, _ := qwenTestServer(t, 400, `{"error":{"message":"bad size","type":"invalid_request_error","param":"size","code":"InvalidParameter"}}`)
	_, err := generateViaQwen(cfg, imageGenParams{Model: "m", Prompt: "p", N: 1, Format: "png", Compression: -1})
	if err == nil || !strings.Contains(err.Error(), "bad size (InvalidParameter)") {
		t.Fatalf("err = %v", err)
	}
}

func TestImageModelDefaultFollowsProvider(t *testing.T) {
	for _, c := range []struct{ provider, model, want string }{
		{"qwen", "", "qwen-image-3.5"},
		{"openrouter", "", "gpt-image-2.6-flare"},
		{"openai", " ", "gpt-image-2.6-flare"},
		{"qwen", "qwen-image-3.0-pro", "qwen-image-3.0-pro"},
	} {
		if got := imageModelFor(c.provider, c.model); got != c.want {
			t.Errorf("imageModelFor(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}
