package thread

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
)

func TestLoadRecentSessions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	store, err := session.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	silentCronTurn := func(at time.Time) []provider.Message {
		return []provider.Message{
			{Role: "user", Source: "cron", Content: "check something", Timestamp: at},
			{Role: "assistant", Timestamp: at, ToolCalls: []provider.ToolCall{
				{ID: "c1", Type: "function", Function: provider.FunctionCall{Name: "dispatch", Arguments: "{}"}}}},
			{Role: "tool", Name: "dispatch", ToolCallID: "c1", Content: "outcome: turn-terminated-silent", Timestamp: at},
		}
	}
	recentAt := now.Add(-40 * time.Minute)
	if err := store.Append("discord:alice", silentCronTurn(recentAt)...); err != nil {
		t.Fatal(err)
	}
	// Freshly written file, old last message: the message time decides.
	if err := store.Append("discord:bob", silentCronTurn(now.Add(-2*time.Hour))...); err != nil {
		t.Fatal(err)
	}

	m := NewManager(&ThreadConfig{Sessions: store, ContextWindowTokens: 100000})
	m.LoadRecentSessions(dir)

	if m.HasThread("discord:bob") {
		t.Error("a session quiet for over an hour must not be loaded")
	}
	th := m.threads["discord:alice"]
	if th == nil {
		t.Fatal("a session active within the hour must be loaded")
	}
	if !th.lastActiveAt.Equal(recentAt) {
		t.Fatalf("lastActiveAt = %v, want the last message's time %v", th.lastActiveAt, recentAt)
	}

	trimmed := func() bool {
		s, err := store.Reload("discord:alice")
		if err != nil {
			t.Fatal(err)
		}
		return strings.HasPrefix(s.Messages[0].Compressed, "[cron at ")
	}
	m.runCompressionScan()
	if trimmed() {
		t.Fatal("trimmed before the session was idle for an hour")
	}
	th.lastActiveAt = th.lastActiveAt.Add(-21 * time.Minute) // 21 minutes later
	m.runCompressionScan()
	if !trimmed() {
		t.Fatal("the scan must trim a silent turn that ended before the restart")
	}
}
