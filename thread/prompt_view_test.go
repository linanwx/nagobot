package thread

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/session"
)

// The view must show what a turn sends: the bootstrap prompt plus the bound
// files, for a session with no loaded thread, and without loading one.
func TestSystemPromptViewNeedsNoLoadedThread(t *testing.T) {
	ws, newThread := contextFixture(t)
	th := newThread("friend", "discord:alice")
	m := th.mgr
	m.cfg.DefaultAgentFor = func(key string) string { return session.MetaAgent(m.SessionDir(key)) }
	dir := m.SessionDir("discord:alice")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m.persistAgent("discord:alice", "friend")
	userMD := filepath.Join(dir, "USER.md")
	if err := os.WriteFile(userMD, []byte("- prefers short replies\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	view, ok := m.SystemPrompt("discord:alice")
	if !ok {
		t.Fatal("no view for a session without a loaded thread")
	}
	if m.HasThread("discord:alice") {
		t.Fatal("viewing the prompt loaded a thread")
	}
	if want := th.turnPrompt(true).Joined(); view.Prompt != want {
		t.Fatalf("prompt = %q, want what the turn sends: %q", view.Prompt, want)
	}
	files := map[string]string{}
	for _, f := range view.Files {
		files[f.Path] = f.Content
	}
	if !strings.Contains(files[vfAgent], "You talk like a friend. Workspace: "+ws) {
		t.Errorf("agent file = %q", files[vfAgent])
	}
	if files[userMD] != "- prefers short replies\n" {
		t.Errorf("USER.md = %q", files[userMD])
	}
	// The same files, in the same order, as a first turn's context_files.
	stale := th.contextFileSet(nil).Stale()
	if len(stale) != len(view.Files) {
		t.Fatalf("view lists %d files, the wake lists %d", len(view.Files), len(stale))
	}
	for i := range stale {
		if stale[i].Path != view.Files[i].Path {
			t.Errorf("file %d = %s, the wake lists %s", i, view.Files[i].Path, stale[i].Path)
		}
	}
}

func TestSystemPromptViewKeepsInjectedLayoutWhole(t *testing.T) {
	_, newThread := contextFixture(t)
	th := newThread("quoter", "web:abc:quote")
	th.mgr.cfg.DefaultAgentFor = func(string) string { return "quoter" }
	view, ok := th.mgr.SystemPrompt("web:abc:quote")
	if !ok || !strings.Contains(view.Prompt, "Quote it.") {
		t.Fatalf("ok=%v prompt=%q", ok, view.Prompt)
	}
	if len(view.Files) != 0 {
		t.Fatalf("an agent on the injected layout reads no files, got %d", len(view.Files))
	}
	th.mgr.cfg.DefaultAgentFor = func(string) string { return "missing" }
	if _, ok := th.mgr.SystemPrompt("web:abc:quote"); ok {
		t.Fatal("an unknown agent must report unavailable")
	}
}
