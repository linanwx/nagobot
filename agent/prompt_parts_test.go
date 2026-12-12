package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildSoulParts builds the soul prompt with the given per-session USER.md
// text and timezone, the way a thread does before each turn.
func buildSoulParts(t *testing.T, ws string, loc *time.Location, user string) Prompt {
	t.Helper()
	secReg := NewSectionRegistry(filepath.Join(ws, "system", "sections"))
	if err := secReg.Load(); err != nil {
		t.Fatalf("load sections: %v", err)
	}
	a, err := NewRegistry(ws).New("soul")
	if err != nil {
		t.Fatal(err)
	}
	a.SetSections(secReg)
	a.SetLocation(loc)
	a.Set("TOOLS", "tool_a, tool_b")
	a.Set("SKILLS", "skill_x: does X")
	a.Set(SectionUserMemory, user)
	a.Set(SectionMemoryIndex, "memory index line")
	return a.BuildParts()
}

// The static part is what every provider's prefix cache keys on. It must not
// move when anything that changes on its own changes: the date, the session's
// USER.md, or the nightly world/people/session-summary files.
func TestStaticPromptIgnoresEverythingThatChangesOnItsOwn(t *testing.T) {
	ws := setupWorkspace(t)
	east, err := time.LoadLocation("Pacific/Kiritimati") // UTC+14: a different calendar day from UTC-10 most of the day
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	west, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Skip("tzdata unavailable")
	}

	before := buildSoulParts(t, ws, east, "USER_BEFORE_k2")

	write := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, "system", rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("world_knowledge.md", "WORLD_MARK_x1")
	write("people_knowledge.md", "PEOPLE_MARK_x2")
	write("sessions_summary.json", `{"telegram:alice":{"summary":"SUMMARY_MARK_x3"}}`)

	after := buildSoulParts(t, ws, west, "USER_AFTER_k2")

	if before.Static != after.Static {
		t.Fatal("static prompt changed with the date, USER.md or the nightly files; it must be byte-identical")
	}
	for _, mark := range []string{"USER_AFTER_k2", "WORLD_MARK_x1", "PEOPLE_MARK_x2", "SUMMARY_MARK_x3", "type: current_context", "memory index line"} {
		if strings.Contains(after.Static, mark) {
			t.Errorf("static prompt carries volatile content %q", mark)
		}
		if !strings.Contains(after.Dynamic, mark) {
			t.Errorf("dynamic prompt is missing %q", mark)
		}
	}
	today := time.Now().In(west).Format("2006-01-02")
	if !strings.Contains(after.Dynamic, "- Date: "+today) {
		t.Errorf("dynamic prompt is missing today's date %s", today)
	}
	if strings.Contains(after.Static, "{{") || strings.Contains(after.Dynamic, "{{") {
		t.Error("unresolved placeholder in a prompt part")
	}
	if !strings.HasPrefix(after.Joined(), after.Static+"\n\n") {
		t.Error("Joined must be the static part followed by the dynamic part")
	}
}

// Volatile blocks are ordered least volatile first, so the cached prefix
// inside the dynamic part reaches as far as it can: the date and nightly
// deployment-wide files before the per-session sections.
func TestDynamicPromptOrdersDeploymentWideBeforePerSession(t *testing.T) {
	ws := setupWorkspace(t)
	if err := os.WriteFile(filepath.Join(ws, "system", "world_knowledge.md"), []byte("WORLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := buildSoulParts(t, ws, time.UTC, "USER_MARK")
	order := []string{"type: current_context", "type: world_knowledge", "type: active_sessions", "USER_MARK"}
	last := -1
	for _, mark := range order {
		i := strings.Index(p.Dynamic, mark)
		if i < 0 {
			t.Fatalf("dynamic prompt missing %q", mark)
		}
		if i < last {
			t.Errorf("%q is out of order", mark)
		}
		last = i
	}
}
