package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
)

// compress-session applies Tier 1 before keeping the tail, so the kept
// messages outside Tier 1's protection window arrive already processed.
func TestCompressSessionAppliesTier1(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), "sessions", "cli")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(dir, "session.jsonl")

	old := time.Now().Add(-4 * time.Hour)
	var msgs []provider.Message
	for i := 0; i < 20; i++ {
		msgs = append(msgs,
			provider.Message{Role: "user", Content: fmt.Sprintf("question %d", i), Timestamp: old},
			provider.Message{Role: "assistant", Content: fmt.Sprintf("answer %d", i), ReasoningContent: "thinking", Timestamp: old},
		)
	}
	if err := session.WriteFile(sessionFile, &session.Session{Key: "cli", Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	summary := filepath.Join(t.TempDir(), "summary.txt")
	if err := os.WriteFile(summary, []byte("summary"), 0o644); err != nil {
		t.Fatal(err)
	}

	clearFlag = false
	if err := runCompressSession(nil, []string{sessionFile, summary}); err != nil {
		t.Fatalf("compress-session: %v", err)
	}

	got, err := session.ReadFileRaw(sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	// 40 messages keep the last 10; the last 3 assistants are protected.
	var assistants []provider.Message
	for _, m := range got.Messages {
		if m.Role == "assistant" {
			assistants = append(assistants, m)
		}
	}
	if len(assistants) != 5 {
		t.Fatalf("kept %d assistant messages, want 5", len(assistants))
	}
	for i, m := range assistants {
		want := i < 2
		if m.ReasoningTrimmed != want {
			t.Errorf("assistant %d (%q) ReasoningTrimmed = %v, want %v", i, m.Content, m.ReasoningTrimmed, want)
		}
	}
}
