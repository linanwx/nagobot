package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeImage creates a file whose base64 form is exactly b64Size bytes.
func writeImage(t *testing.T, dir, name string, b64Size int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, b64Size/4*3), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func attachedImages(t *testing.T, messages []Message) int {
	t.Helper()
	out, err := toOpenAIChatMessages(messages, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(body), ";base64,")
}

func TestLimitImageBytesDropsOldestAndKeepsPrefixStable(t *testing.T) {
	dir := t.TempDir()
	const size, limit = 400, 4000
	var messages []Message
	var prev []Message
	prefixChanges := 0
	for i := 0; i < 30; i++ {
		path := writeImage(t, dir, fmt.Sprintf("image-%d.png", i), size)
		marker := "<<media:image/png:" + path + ">>"
		if i%2 == 0 {
			messages = append(messages, Message{Role: "user", Content: "look", Media: []string{marker}})
		} else {
			messages = append(messages, Message{Role: "tool", ToolCallID: "call_1", Content: "read\n" + marker})
		}
		original := append([]Message(nil), messages...)
		got := limitImageBytes(messages, limit)
		if !reflect.DeepEqual(messages, original) {
			t.Fatal("input messages were modified")
		}
		n := attachedImages(t, got)
		if n*size > limit {
			t.Fatalf("after image %d: %d images attached, over the limit", i, n)
		}
		if last := got[len(got)-1]; !reflect.DeepEqual(last, messages[len(messages)-1]) {
			t.Fatalf("after image %d: the newest image was dropped", i)
		}
		for j := 0; j < len(got)-n; j++ {
			if !strings.Contains(got[j].Content, fmt.Sprintf("image-%d.png]", j)) {
				t.Fatalf("dropped image %d has no note: %q", j, got[j].Content)
			}
		}
		if prev != nil && !reflect.DeepEqual(got[:len(prev)], prev) {
			prefixChanges++
		}
		prev = got
	}
	// 10 images fit and an overflow leaves 5, so one change per 6 images.
	if prefixChanges != 4 {
		t.Fatalf("prefix changed %d times, want 4", prefixChanges)
	}
}

func TestLimitImageBytesDropsSingleOversizedImage(t *testing.T) {
	path := writeImage(t, t.TempDir(), "huge.png", 8000)
	got := limitImageBytes([]Message{
		{Role: "user", Content: "look", Media: []string{"<<media:image/png:" + path + ">>"}},
	}, 4000)
	if attachedImages(t, got) != 0 || !strings.Contains(got[0].Content, path) {
		t.Fatalf("oversized image not replaced by a note: %+v", got[0])
	}
}

func TestOpenRouterRequestStaysUnderImageLimit(t *testing.T) {
	bodySize := make(chan int64, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		bodySize <- n
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	dir := t.TempDir()
	var messages []Message
	for i := 0; i < 4; i++ {
		path := writeImage(t, dir, fmt.Sprintf("image-%d.png", i), 10_000_000)
		messages = append(messages, Message{Role: "user", Content: "look", Media: []string{"<<media:image/png:" + path + ">>"}})
	}
	p := newOpenRouterProvider("key", srv.URL, "moonshotai/kimi-k3.2-flash", "", 0, 0)
	result, err := p.Chat(context.Background(), &Request{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = result.Wait()
	if n := <-bodySize; n < 10_000_000 || n > 30_000_000 {
		t.Fatalf("request body is %d bytes, want the newest images and under 30MB", n)
	}
}
