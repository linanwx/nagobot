package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestKimiK32FlashRequestBody asserts on the marshalled body: the upstream is
// pinned, and temperature is omitted because Moonshot fixes sampling
// server-side.
func TestKimiK32FlashRequestBody(t *testing.T) {
	const model = "moonshotai/kimi-k3.2-flash"
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	p := newOpenRouterProvider("k", srv.URL, model, model, 100, 0.7)
	res, err := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Wait(); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Model       string   `json:"model"`
		Temperature *float64 `json:"temperature"`
		Provider    struct {
			Order []string `json:"order"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != model {
		t.Errorf("wire model = %q, want %q", body.Model, model)
	}
	if body.Temperature != nil {
		t.Errorf("temperature = %v sent; the vendor fixes sampling", *body.Temperature)
	}
	if len(body.Provider.Order) != 1 || body.Provider.Order[0] != "moonshotai" {
		t.Errorf("provider.order = %v, want [moonshotai]", body.Provider.Order)
	}
	if !SupportsVision("openrouter", model) {
		t.Error("model should be vision-capable")
	}
}
