package extagent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linanwx/nagobot/extagent/acpfake"
)

func claudeFake(t *testing.T) (ClaudeOptions, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log.jsonl")
	cfgDir := filepath.Join(dir, "claude-config")
	return ClaudeOptions{
		Name:      "claude",
		Command:   os.Args[0],
		Env:       map[string]string{acpfake.ClaudeEnvVar: "1", acpfake.LogEnvVar: log, "CLAUDE_CONFIG_DIR": cfgDir},
		Cwd:       dir,
		Model:     "opus",
		ReadRoots: []string{"/srv/root-session"},
	}, log
}

func claudeLog(t *testing.T, path string) []map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]string
		_ = json.Unmarshal([]byte(l), &m)
		out = append(out, m)
	}
	return out
}

func TestClaudePromptMapsStreamJSON(t *testing.T) {
	opts, log := claudeFake(t)
	c, err := DialClaude(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	var rec recorder
	res, err := c.Prompt(context.Background(), "do it\nmore", rec.handle)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "echo: do it" || res.StopReason != "end_turn" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage.CachedReadTokens != 20 || res.Usage.InputTokens != 13 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	got := strings.Join(kindStrings(rec.kinds()), ",")
	if got != "thought,text,tool_call,tool_update,text" {
		t.Fatalf("events = %s", got)
	}
	if rec.events[3].Output != "1: hi" || rec.events[3].ToolKind != "read" {
		t.Fatalf("tool update = %+v", rec.events[3])
	}
	for _, e := range rec.events {
		if strings.Contains(e.Text, "SUBAGENT") {
			t.Fatal("a Task subagent's text leaked into the reply")
		}
	}

	// The second prompt resumes the session the first one created.
	if _, err := c.Prompt(context.Background(), "again", nil); err != nil {
		t.Fatal(err)
	}
	l := claudeLog(t, log)
	if l[0]["mode"] != "new" || l[1]["mode"] != "resume" || l[0]["sessionId"] != l[1]["sessionId"] || l[0]["sessionId"] != c.SessionID() {
		t.Fatalf("session handling: %+v", l)
	}
	if l[0]["model"] != "opus" || !strings.Contains(l[0]["args"], "Read(//srv/root-session/**)") || !strings.Contains(l[0]["args"], "--permission-prompts none") {
		t.Fatalf("args: %s", l[0]["args"])
	}
}

func TestClaudeResumesOnlyAnExistingTranscript(t *testing.T) {
	opts, _ := claudeFake(t)
	opts.ResumeSessionID = "11111111-2222-3333-4444-555555555555"
	c, _ := DialClaude(context.Background(), opts)
	if c.Resumed() || c.SessionID() == opts.ResumeSessionID {
		t.Fatal("resumed a session whose transcript does not exist")
	}

	proj := filepath.Join(opts.Env["CLAUDE_CONFIG_DIR"], "projects", "-tmp-x")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.WriteFile(filepath.Join(proj, opts.ResumeSessionID+".jsonl"), []byte("{}\n"), 0o644)
	c, _ = DialClaude(context.Background(), opts)
	if !c.Resumed() || c.SessionID() != opts.ResumeSessionID {
		t.Fatal("did not resume an existing transcript")
	}
}

func TestClaudeErrorAndCancel(t *testing.T) {
	opts, _ := claudeFake(t)
	c, _ := DialClaude(context.Background(), opts)
	if _, err := c.Prompt(context.Background(), "FAIL", nil); err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatalf("error not surfaced: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.StopReason != "cancelled" || res.Text == "" {
		t.Fatalf("cancel: %+v %v", res, err)
	}
}
