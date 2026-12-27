package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestKimiK32FlashRequestBody asserts on the marshalled body for the bare id
// and every tier: the bracket becomes reasoning.effort and never reaches the
// wire model, the upstream stays pinned, and temperature is omitted because
// Moonshot fixes sampling server-side.
func TestKimiK32FlashRequestBody(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		t.Run("effort="+effort, func(t *testing.T) { checkKimiK32FlashBody(t, effort) })
	}
}

func checkKimiK32FlashBody(t *testing.T, effort string) {
	const base = "moonshotai/kimi-k3.2-flash"
	model := base
	if effort != "" {
		model += "[" + effort + "]"
	}
	if err := ValidateProviderModelType("openrouter", model); err != nil {
		t.Fatal(err)
	}
	if got := ContextWindowForModel("openrouter", model); got != 1048576 {
		t.Errorf("window = %d, want 1048576", got)
	}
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
		Reasoning   *struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		Provider struct {
			Order []string `json:"order"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != base {
		t.Errorf("wire model = %q, want %q", body.Model, base)
	}
	if effort == "" && body.Reasoning != nil {
		t.Errorf("reasoning = %+v sent for the bare id", *body.Reasoning)
	}
	if effort != "" && (body.Reasoning == nil || body.Reasoning.Effort != effort) {
		t.Errorf("reasoning = %+v, want effort %q", body.Reasoning, effort)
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

// TestOpenRouterTruncatedReasoningIsNotAnAnswer: a response cut off while the
// model was still reasoning must fail, not deliver the reasoning as the reply.
func TestOpenRouterTruncatedReasoningIsNotAnAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning\":\"let me think\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	const model = "moonshotai/kimi-k3.2-flash"
	p := newOpenRouterProvider("k", srv.URL, model, model, 100, 0)
	res, err := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := res.Wait(); err == nil {
		t.Fatalf("got reply %q, want an output-limit error", resp.Content)
	}
}
