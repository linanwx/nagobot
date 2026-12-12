package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const gatewayTimeoutPage = `<!DOCTYPE html>
<html class="no-js" lang="en-US"><head>
<title>api.example.com | 504: Gateway time-out</title>
<meta charset="UTF-8" /></head><body><div id="cf-wrapper">` + "\n\n\n" + `Gateway time-out</div></body></html>`

const completedEvent = `data: {"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}` + "\n\n"

func fastRetries(t *testing.T) {
	t.Helper()
	old := responsesRetryDelays
	responsesRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { responsesRetryDelays = old })
}

// TestResponsesRetriesAGatewayTimeout: a gateway 504 in front of the Responses
// API is answered before the model sees the request, so sending it again is
// safe. Seen on a deployment: one such 504 failed a whole turn mid-way.
func TestResponsesRetriesAGatewayTimeout(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusGatewayTimeout)
			io.WriteString(w, gatewayTimeoutPage)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, completedEvent)
	}))
	defer srv.Close()

	p := newTestSubscriptionProvider(t, "gpt-6-luna", 0, 0)
	p.baseURL = srv.URL
	res, err := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.Wait(); err != nil {
		t.Fatalf("Wait() = %v, want success after one retry", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("server saw %d requests, want 2", got)
	}
}

// TestResponsesGivesUpWithALegibleError: once the retries are spent, the error
// a person sees names the status and the page title, not 7 KB of HTML.
func TestResponsesGivesUpWithALegibleError(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusGatewayTimeout)
		io.WriteString(w, gatewayTimeoutPage)
	}))
	defer srv.Close()

	p := newTestSubscriptionProvider(t, "gpt-6-luna", 0, 0)
	p.baseURL = srv.URL
	res, err := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = res.Wait()
	if err == nil {
		t.Fatal("Wait() succeeded, want the 504")
	}
	if got, want := calls.Load(), int32(1+len(responsesRetryDelays)); got != want {
		t.Errorf("server saw %d requests, want %d", got, want)
	}
	msg := err.Error()
	if !strings.Contains(msg, "504") || !strings.Contains(msg, "Gateway time-out") {
		t.Errorf("error = %q, want the status and the page title", msg)
	}
	if strings.Contains(msg, "<") {
		t.Errorf("error still carries HTML: %q", msg)
	}
}

// TestResponsesDoesNotRetryAClientError: a 400 will fail the same way again.
func TestResponsesDoesNotRetryAClientError(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":"invalid_value","message":"bad"}}`)
	}))
	defer srv.Close()

	p := newTestSubscriptionProvider(t, "gpt-6-luna", 0, 0)
	p.baseURL = srv.URL
	res, _ := p.Chat(context.Background(), &Request{Messages: []Message{{Role: "user", Content: "hi"}}})
	if _, err := res.Wait(); err == nil {
		t.Fatal("Wait() succeeded, want the 400")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("server saw %d requests, want 1", got)
	}
}

func TestSummarizeErrorBodyCapsPlainText(t *testing.T) {
	got := summarizeErrorBody([]byte(strings.Repeat("x ", 2000)))
	if n := len([]rune(got)); n > errorBodyMaxRunes+1 {
		t.Errorf("summary is %d runes, want at most %d", n, errorBodyMaxRunes+1)
	}
}
