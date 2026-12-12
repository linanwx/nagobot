package ctxfiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/provider"
)

func TestDiffMovedLineIsOneLine(t *testing.T) {
	old := "# Plans\n- move house\n- dentist\n- report due\n- call bob\n"
	new := "# Plans\n- report due\n- move house\n- dentist\n- call bob\n"
	got, ok := Diff(old, new)
	if !ok {
		t.Fatal("no diff")
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 2 { // heading + one moved line
		t.Fatalf("want heading + 1 moved line, got:\n%s", got)
	}
	if !strings.Contains(lines[1], `moved "- report due" (at the start)`) {
		t.Fatalf("moved line wrong:\n%s", got)
	}
}

func TestDiffMovedSectionIsOneLine(t *testing.T) {
	a := "## A\n" + strings.Repeat("- a line\n", 20)
	b := "## B\n" + strings.Repeat("- b line\n", 20)
	c := "## C\n" + strings.Repeat("- c line\n", 20)
	got, ok := Diff(a+b+c, b+c+a)
	if !ok {
		t.Fatal("no diff")
	}
	if got != `moved section "## A" (after "## C")` {
		t.Fatalf("got:\n%s", got)
	}
}

func TestDiffAddAndRemoveAnchored(t *testing.T) {
	old := "## Prefs\n- likes long replies\n- tea\n"
	new := "## Prefs\n- likes short replies\n- tea\n- jazz\n"
	got, _ := Diff(old, new)
	for _, want := range []string{
		`- "- likes long replies"`,
		`+ "- likes short replies" (at the start)`,
		`+ "- jazz" (after "- tea")`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestDiffIgnoresWhitespace(t *testing.T) {
	got, ok := Diff("a\n\n\nb  \n", "a\n\nb\n\n")
	if !ok || got != "(whitespace only)" {
		t.Fatalf("got %q", got)
	}
}

func readResult(path, view, sha, base string) provider.Message {
	content := "---\ntool: read_file\nstatus: ok\npath: " + path + "\nview: " + view + "\ncontent_sha: " + sha
	if base != "" {
		content += "\nbase_sha: " + base
	}
	content += "\n---\n1\tx\n"
	return provider.Message{Role: "tool", Name: "read_file", Content: content}
}

func TestSeedFollowsTheChain(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "USER.md")
	os.WriteFile(p, []byte("hello\n"), 0o644)
	s := NewSet([]File{{Path: p}, {Path: "nagobot://calendar", Gen: func() string { return "cal" }}}, "")

	if st := s.Stale(); len(st) != 2 || st[0].State != "unread" {
		t.Fatalf("fresh set: %+v", st)
	}

	cur := SHA("hello\n")
	s.Seed([]provider.Message{readResult(p, ViewFull, "aaa", ""), readResult(p, ViewDiff, cur, "aaa")})
	if v := s.View(p); v != cur {
		t.Fatalf("chain not followed: %q", v)
	}

	// A diff on a base the model never held breaks the chain.
	s2 := NewSet([]File{{Path: p}}, "")
	s2.Seed([]provider.Message{readResult(p, ViewFull, "aaa", ""), readResult(p, ViewDiff, cur, "bbb")})
	if v := s2.View(p); v != "" {
		t.Fatalf("broken chain kept view %q", v)
	}

	// A compressed result does not count.
	m := readResult(p, ViewFull, cur, "")
	m.Compressed = "---\ncompressed: read_file\n---\n[compressed]"
	s3 := NewSet([]File{{Path: p}}, "")
	s3.Seed([]provider.Message{m})
	if st := s3.Stale(); len(st) != 1 || st[0].State != "unread" {
		t.Fatalf("compressed read counted: %+v", st)
	}

	// Edited on disk after the read: changed.
	s4 := NewSet([]File{{Path: p}}, "")
	s4.Seed([]provider.Message{readResult(p, ViewFull, cur, "")})
	if st := s4.Stale(); len(st) != 0 {
		t.Fatalf("fresh file reported: %+v", st)
	}
	os.WriteFile(p, []byte("hello again\n"), 0o644)
	if st := s4.Stale(); len(st) != 1 || st[0].State != "changed" {
		t.Fatalf("changed file not reported: %+v", st)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	s := NewSet(nil, t.TempDir())
	s.SaveSnapshot("abc")
	got, ok := s.Snapshot(SHA("abc"))
	if !ok || got != "abc" {
		t.Fatalf("snapshot: %q %v", got, ok)
	}
	if _, ok := s.Snapshot("../x"); ok {
		t.Fatal("path escape accepted")
	}
}

func TestIsViewResult(t *testing.T) {
	if !IsViewResult(readResult("/x", ViewFull, "a", "").Content) {
		t.Fatal("view result not recognised")
	}
	if IsViewResult("---\ntool: read_file\nstatus: ok\npath: /x\n---\nbody") {
		t.Fatal("plain read recognised")
	}
}

func TestDiffRenamedHeadingIsOneLine(t *testing.T) {
	body := "- tea\n- jazz\n- short replies\n- walks\n"
	old := "## Prefs\n" + body + "\n## Work\n- reports\n"
	neu := "## Preferences\n" + body + "\n## Work\n- reports\n"
	d, ok := Diff(old, neu)
	if !ok || d != `renamed section "## Prefs" to "## Preferences"` {
		t.Fatalf("renamed heading:\n%s", d)
	}
	// Renamed and edited: one rename line plus the edit, not the whole body.
	neu = "## Preferences\n" + strings.Replace(body, "- walks\n", "- long walks\n", 1) + "\n## Work\n- reports\n"
	d, _ = Diff(old, neu)
	if strings.Count(d, "\n") > 2 || !strings.Contains(d, "renamed section") || strings.Contains(d, `"- tea"`) {
		t.Fatalf("renamed and edited section repeated its body:\n%s", d)
	}
}

func TestDiffLineMovedAcrossSectionsIsOneLine(t *testing.T) {
	old := "## Open\n- book dentist\n- renew passport\n\n## Done\n- pay rent\n"
	neu := "## Open\n- renew passport\n\n## Done\n- pay rent\n- book dentist\n"
	d, ok := Diff(old, neu)
	if !ok || strings.Count(d, "book dentist") != 1 || !strings.Contains(d, `moved "- book dentist" (after "- pay rent")`) {
		t.Fatalf("cross-section move:\n%s", d)
	}
}
