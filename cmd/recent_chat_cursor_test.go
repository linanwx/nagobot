package cmd

import (
	"path/filepath"
	"testing"
	"time"
)

func TestChatCursorRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system", "people-knowledge-cursor.json")
	c, err := loadChatCursor(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Committed != nil || c.Pending != nil {
		t.Fatalf("a missing cursor file must load empty, got %+v", c)
	}
	now := time.Now().Truncate(time.Second)
	c.Pending = &now
	if err := saveChatCursor(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := loadChatCursor(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending == nil || !got.Pending.Equal(now) || got.Committed != nil {
		t.Fatalf("round trip lost state: %+v", got)
	}
}

func TestValidCursorName(t *testing.T) {
	for _, ok := range []string{"people-knowledge", "a_b", "x1"} {
		if !validCursorName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", "a.b"} {
		if validCursorName(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
