package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	// The whole short session fits in the kept tail; Tier 1 trims all reasoning.
	var assistants []provider.Message
	for _, m := range got.Messages {
		if m.Role == "assistant" {
			assistants = append(assistants, m)
		}
	}
	if len(assistants) != 20 {
		t.Fatalf("kept %d assistant messages, want 20", len(assistants))
	}
	for i, m := range assistants {
		if !m.ReasoningTrimmed {
			t.Errorf("assistant %d (%q) reasoning not trimmed", i, m.Content)
		}
	}
}

// The kept tail starts at the first user message, walking back, where the
// tokens sent from it to the end exceed 15% of the window. Trimmed turns are
// not sent, so they do not count.
func TestTailCutoffCountsSentTokens(t *testing.T) {
	big := strings.Repeat("word ", 2000) // ~2000 tokens
	var msgs []provider.Message
	for i := 0; i < 10; i++ {
		msgs = append(msgs,
			provider.Message{Role: "user", Content: fmt.Sprintf("question %d", i)},
			provider.Message{Role: "assistant", Content: big},
		)
	}
	// 15% of 20000 = 3000: the last turn (~2000) is under, the last two exceed.
	if got := tailCutoff(msgs, 20000); got != 16 {
		t.Fatalf("cutoff = %d, want 16", got)
	}

	// A trimmed heartbeat turn in between is not sent and does not count.
	trimmed := append([]provider.Message{}, msgs[:18]...)
	trimmed = append(trimmed,
		provider.Message{Role: "user", Content: "hb", Compressed: "[heartbeat at 03:00 — trimmed]"},
		provider.Message{Role: "assistant", Content: big, HeartbeatTrim: true},
		provider.Message{Role: "tool", Content: big, HeartbeatTrim: true},
	)
	trimmed = append(trimmed, msgs[18:]...)
	if got := tailCutoff(trimmed, 20000); got != 16 {
		t.Fatalf("cutoff with trimmed turn = %d, want 16", got)
	}

	// No user message: nothing is kept.
	if got := tailCutoff([]provider.Message{{Role: "assistant", Content: "x"}}, 20000); got != 1 {
		t.Fatalf("cutoff without user = %d, want 1", got)
	}
}
