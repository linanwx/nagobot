package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/thread/msg"
)

func boundCtx(t *testing.T, files ...ctxfiles.File) (context.Context, *ctxfiles.Set) {
	t.Helper()
	set := ctxfiles.NewSet(files, filepath.Join(t.TempDir(), "views"))
	return WithRuntimeContext(context.Background(), RuntimeContext{ContextFiles: set}), set
}

func runTool(t *testing.T, tool interface {
	Run(context.Context, json.RawMessage) string
}, ctx context.Context, args map[string]any) (string, map[string]string) {
	t.Helper()
	raw, _ := json.Marshal(args)
	out := tool.Run(ctx, raw)
	mapping, _, ok := msg.ParseFrontmatter(out)
	if !ok {
		t.Fatalf("no frontmatter in result:\n%s", out)
	}
	fields := map[string]string{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		fields[mapping.Content[i].Value] = mapping.Content[i+1].Value
	}
	return out, fields
}

func TestReadBoundFileFullThenUnchangedThenDiff(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "USER.md")
	os.WriteFile(p, []byte("## Prefs\n- tea\n- short replies\n"+strings.Repeat("- filler line\n", 30)), 0o644)
	ctx, set := boundCtx(t, ctxfiles.File{Path: p, About: "Append to store."})
	rf := &ReadFileTool{}

	out, f := runTool(t, rf, ctx, map[string]any{"path": p})
	if f["view"] != "full" || f["content_sha"] == "" || f["about"] != "Append to store." {
		t.Fatalf("first read is not a full view:\n%s", out)
	}
	if !strings.Contains(out, "2\t- tea") {
		t.Fatalf("full read lost the numbered body:\n%s", out)
	}

	_, f = runTool(t, rf, ctx, map[string]any{"path": p})
	if f["view"] != "unchanged" {
		t.Fatalf("second read should be unchanged, got %v", f)
	}

	data, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(data), "- tea\n", "- tea\n- jazz\n", 1)), 0o644)
	out, f = runTool(t, rf, ctx, map[string]any{"path": p})
	if f["view"] != "diff" || f["base_sha"] == "" {
		t.Fatalf("read after a change should be a diff:\n%s", out)
	}
	if !strings.Contains(out, `+ "- jazz" (after "- tea")`) {
		t.Fatalf("diff body wrong:\n%s", out)
	}

	_, f = runTool(t, rf, ctx, map[string]any{"path": p, "full": true})
	if f["view"] != "full" {
		t.Fatalf("full:true should force a full read, got %v", f)
	}
	if st := set.Stale(); len(st) != 0 {
		t.Fatalf("file still stale after reading: %+v", st)
	}
}

func TestReadBoundWindowIsNotAView(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "USER.md")
	os.WriteFile(p, []byte("a\nb\nc\n"), 0o644)
	ctx, set := boundCtx(t, ctxfiles.File{Path: p})
	_, f := runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p, "tail": 1})
	if f["view"] != "" {
		t.Fatalf("a partial read recorded a view: %v", f)
	}
	if set.View(p) != "" {
		t.Fatal("partial read advanced the ledger")
	}
}

func TestReadVirtualFile(t *testing.T) {
	ctx, _ := boundCtx(t, ctxfiles.File{Path: "nagobot://calendar", Gen: func() string { return "Today: Monday\n" }})
	out, f := runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": "nagobot://calendar"})
	if f["view"] != "full" || !strings.Contains(out, "Today: Monday") {
		t.Fatalf("virtual read:\n%s", out)
	}
	out, _ = runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": "nagobot://nope"})
	if !strings.Contains(out, "unknown virtual file") || !strings.Contains(out, "nagobot://calendar") {
		t.Fatalf("unknown virtual file error:\n%s", out)
	}
	out, _ = runTool(t, &EditFileTool{}, ctx, map[string]any{"path": "nagobot://calendar", "old_text": "Monday", "new_text": "Tuesday"})
	if !IsToolError(out) {
		t.Fatalf("editing a virtual file succeeded:\n%s", out)
	}
}

func TestEditOnHeldVersionKeepsTheFileFresh(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "USER.md")
	os.WriteFile(p, []byte("- tea\n- coffee\n"), 0o644)
	ctx, set := boundCtx(t, ctxfiles.File{Path: p})
	runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p})

	out, f := runTool(t, &EditFileTool{}, ctx, map[string]any{"path": p, "old_text": "- coffee", "new_text": "- cocoa"})
	if f["view"] != "edit" || f["base_sha"] == "" || f["content_sha"] == "" {
		t.Fatalf("edit result lacks view fields:\n%s", out)
	}
	if st := set.Stale(); len(st) != 0 {
		t.Fatalf("own edit reported as a change: %+v", st)
	}

	// The same history, replayed, reaches the same view.
	replay := ctxfiles.NewSet([]ctxfiles.File{{Path: p}}, "")
	replay.Seed([]provider.Message{
		{Role: "tool", Name: "read_file", Content: "---\ntool: read_file\nstatus: ok\npath: " + p + "\nview: full\ncontent_sha: " + f["base_sha"] + "\n---\n"},
		{Role: "tool", Name: "edit_file", Content: out},
	})
	if st := replay.Stale(); len(st) != 0 {
		t.Fatalf("replayed history reports a change: %+v", st)
	}
}

func TestWriteBoundFileRecordsView(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "clarify.md")
	ctx, set := boundCtx(t, ctxfiles.File{Path: p})
	_, f := runTool(t, &WriteFileTool{}, ctx, map[string]any{"path": p, "content": "- what time?\n"})
	if f["view"] != "write" {
		t.Fatalf("write result lacks view: %v", f)
	}
	if st := set.Stale(); len(st) != 0 {
		t.Fatalf("own write reported stale: %+v", st)
	}
}

// A bound file past the ordinary read limits still comes back whole: a
// paginated read is never a view, so the file would be listed unread forever.
func TestLargeBoundFileIsReadWhole(t *testing.T) {
	p := filepath.Join(t.TempDir(), "USER.md")
	body := strings.Repeat("- a long remembered preference line that fills the file\n", 3000)
	os.WriteFile(p, []byte(body), 0o644)
	ctx, _ := boundCtx(t, ctxfiles.File{Path: p})

	out, f := runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p})
	if f["view"] != "full" || f["next_offset"] != "" || f["truncated"] != "" {
		t.Fatalf("large bound file was paginated: %v", f)
	}
	if !strings.Contains(out, "3000\t- a long") {
		t.Fatal("last line missing")
	}
	// An ordinary file of the same size is still paginated.
	q := filepath.Join(t.TempDir(), "notes.md")
	os.WriteFile(q, []byte(body), 0o644)
	_, f = runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": q})
	if f["next_offset"] == "" {
		t.Fatalf("unbound file lost its read limit: %v", f)
	}
}

// A bound file emptied or deleted after the model read it is reported
// changed, and reading it records the empty version instead of erroring and
// staying listed forever.
func TestEmptiedBoundFileIsChangedThenEmpty(t *testing.T) {
	for _, remove := range []bool{false, true} {
		p := filepath.Join(t.TempDir(), "clarify.md")
		os.WriteFile(p, []byte("- Which day is the exam?\n"), 0o644)
		ctx, set := boundCtx(t, ctxfiles.File{Path: p})
		runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p})

		if remove {
			os.Remove(p)
		} else {
			os.WriteFile(p, []byte("\n"), 0o644)
		}
		st := set.Stale()
		if len(st) != 1 || st[0].State != "changed" {
			t.Fatalf("remove=%v: an emptied file must be listed changed, got %+v", remove, st)
		}
		out, f := runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p})
		if f["status"] != "ok" || f["view"] != "full" || !strings.Contains(out, "empty") {
			t.Fatalf("remove=%v: emptied read is not an empty view:\n%s", remove, out)
		}
		if st := set.Stale(); len(st) != 0 {
			t.Fatalf("remove=%v: still listed after reading: %+v", remove, st)
		}
	}

	// A bound file that never had content is not offered at all.
	p := filepath.Join(t.TempDir(), "USER.md")
	_, set := boundCtx(t, ctxfiles.File{Path: p})
	if st := set.Stale(); len(st) != 0 {
		t.Fatalf("a missing file the model never read was offered: %+v", st)
	}
}

// A fuzzy edit rewrites quotes and dashes the model did not write, so the
// result must not claim the model holds the edited file.
func TestFuzzyEditDoesNotRecordAView(t *testing.T) {
	p := filepath.Join(t.TempDir(), "USER.md")
	os.WriteFile(p, []byte("- likes “jazz” – mostly\n- tea\n"), 0o644)
	ctx, set := boundCtx(t, ctxfiles.File{Path: p})
	runTool(t, &ReadFileTool{}, ctx, map[string]any{"path": p})

	out, f := runTool(t, &EditFileTool{}, ctx, map[string]any{"path": p, "old_text": "- likes \"jazz\" - mostly", "new_text": "- likes \"blues\" - mostly"})
	if f["fuzzy"] != "true" {
		t.Fatalf("fixture did not take the fuzzy path:\n%s", out)
	}
	if f["view"] != "" {
		t.Fatalf("a fuzzy edit claimed a view:\n%s", out)
	}
	if st := set.Stale(); len(st) != 1 || st[0].State != "changed" {
		t.Fatalf("after a fuzzy edit the file must read as changed, got %+v", st)
	}
}
