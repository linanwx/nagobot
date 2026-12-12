package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMoonshotRequestTemperature(t *testing.T) {
	cases := []struct {
		model      string
		configured float64
		want       float64
		forced     bool
	}{
		// K3 fixes sampling server-side: temperature must be omitted (0).
		{"kimi-k3", 0.7, 0, true},
		{"kimi-k3", 1, 0, true},
		{"other-model", 0.7, 0.7, false},
	}
	for _, c := range cases {
		got, forced := moonshotRequestTemperature(c.model, c.configured)
		if got != c.want || forced != c.forced {
			t.Errorf("moonshotRequestTemperature(%q, %v) = (%v, %v), want (%v, %v)",
				c.model, c.configured, got, forced, c.want, c.forced)
		}
	}
}

func TestMoonshotReasoningEffort(t *testing.T) {
	if got := moonshotReasoningEffort("kimi-k3"); got != "max" {
		t.Errorf("kimi-k3 effort = %q, want max", got)
	}
	if got := moonshotReasoningEffort("other-model"); got != "" {
		t.Errorf("other-model effort = %q, want empty", got)
	}
}

func TestKimiK3Registered(t *testing.T) {
	for _, prov := range []string{"moonshot-cn", "moonshot-global"} {
		if w := ContextWindowForModel(prov, "kimi-k3"); w != 1048576 {
			t.Errorf("%s kimi-k3 window = %d, want 1048576", prov, w)
		}
		if !SupportsVision(prov, "kimi-k3") {
			t.Errorf("%s kimi-k3 should be vision-capable", prov)
		}
	}
	if !IsSupportedModel("kimi-k3") {
		t.Error("kimi-k3 missing from supported model types")
	}
}

// TestKimiK31ProEffortRidesTheBracket asserts on the marshalled body: the tier
// is a top-level reasoning_effort, the bracket never reaches the wire model,
// a bare alias sends nothing (vendor default max), and temperature is omitted
// because K3-family sampling is fixed server-side.
func TestKimiK31ProEffortRidesTheBracket(t *testing.T) {
	for _, tc := range []struct {
		modelType string
		effort    any // nil = absent
	}{
		{"kimi-k3.1-pro", nil},
		{"kimi-k3.1-pro[low]", "low"},
		{"kimi-k3.1-pro[high]", "high"},
		{"kimi-k3.1-pro[max]", "max"},
		{"kimi-k3.1-pro[medium]", nil},
	} {
		body := captureMoonshotRequestBody(t, tc.modelType)
		if body["model"] != "kimi-k3.1-pro" {
			t.Errorf("%s: wire model = %v, want kimi-k3.1-pro", tc.modelType, body["model"])
		}
		got, present := body["reasoning_effort"]
		if tc.effort == nil && present || tc.effort != nil && got != tc.effort {
			t.Errorf("%s: reasoning_effort = %v (present %v), want %v", tc.modelType, got, present, tc.effort)
		}
		if _, ok := body["temperature"]; ok {
			t.Errorf("%s: temperature sent; K3 sampling is fixed server-side", tc.modelType)
		}
	}
	for _, prov := range []string{"moonshot-cn", "moonshot-global"} {
		for _, m := range []string{"kimi-k3.1-pro", "kimi-k3.1-pro[low]", "kimi-k3.1-pro[max]"} {
			if ContextWindowForModel(prov, m) != 1048576 || !SupportsVision(prov, m) {
				t.Errorf("%s %s: wrong window or vision", prov, m)
			}
		}
	}
}

func captureMoonshotRequestBody(t *testing.T, model string) map[string]any {
	t.Helper()
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	p := newMoonshotProvider("moonshot-cn", "k", srv.URL, srv.URL, model, model, 100, 0.7)
	res, err := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Wait(); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}
