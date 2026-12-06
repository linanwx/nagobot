package extagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linanwx/nagobot/extagent/acpfake"
)

func codexFake(t *testing.T) (CodexOptions, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log.jsonl")
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	return CodexOptions{
		Name:       "codex",
		Command:    os.Args[0],
		Env:        map[string]string{acpfake.CodexEnvVar: "1", acpfake.LogEnvVar: log, acpfake.CodexStateEnvVar: state},
		Cwd:        dir,
		Model:      "gpt-6.1-sol",
		WriteRoots: []string{dir},
	}, log
}

func TestCodexPromptMapsAppServerEvents(t *testing.T) {
	opts, log := codexFake(t)
	c, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var rec recorder
	res, err := c.Prompt(context.Background(), "do it\nmore", rec.handle)
	if err != nil {
		t.Fatal(err)
	}
	// The reply is the final agent message, not the commentary before it.
	if res.Text != "echo: do it" || res.StopReason != "end_turn" {
		t.Fatalf("result = %+v", res)
	}
	want := Usage{InputTokens: 10, CachedReadTokens: 20, OutputTokens: 5, ThoughtTokens: 2, TotalTokens: 35}
	if res.Usage != want {
		t.Fatalf("usage = %+v, want %+v", res.Usage, want)
	}
	got := strings.Join(kindStrings(rec.kinds()), ",")
	if got != "thought,text,tool_call,tool_update,plan,text,text" {
		t.Fatalf("events = %s", got)
	}
	if e := rec.events[3]; e.Output != "hi" || e.ToolKind != "execute" || e.Status != "completed" || e.Title != "cat hello.txt" {
		t.Fatalf("tool update = %+v", e)
	}
	if rec.events[5].Text != "\n\n" {
		t.Fatalf("messages are not separated: %q", rec.events[5].Text)
	}

	// A second turn on the same process reports only its own usage.
	res, err = c.Prompt(context.Background(), "again", nil)
	if err != nil || res.Usage != want {
		t.Fatalf("second turn: %+v, %v", res.Usage, err)
	}

	l := claudeLog(t, log)
	if l[0]["jsonrpc"] != "false" {
		t.Fatal(`codex app-server messages must omit "jsonrpc"`)
	}
	if l[0]["initialized"] != "true" || l[0]["model"] != "gpt-6.1-sol" || l[0]["sessionId"] != c.SessionID() {
		t.Fatalf("log = %+v", l[0])
	}
}

func TestCodexResumesThreadInANewProcess(t *testing.T) {
	opts, log := codexFake(t)
	c, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prompt(context.Background(), "one", nil); err != nil {
		t.Fatal(err)
	}
	id := c.SessionID()
	c.Close()

	opts.ResumeSessionID = id
	c2, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !c2.Resumed() || c2.SessionID() != id {
		t.Fatalf("resumed=%v id=%s want %s", c2.Resumed(), c2.SessionID(), id)
	}
	res, err := c2.Prompt(context.Background(), "two", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The resumed thread's cumulative total includes turn one; the turn's
	// own usage must not.
	if res.Usage.InputTokens != 10 || res.Usage.TotalTokens != 35 {
		t.Fatalf("usage after resume = %+v", res.Usage)
	}
	if l := claudeLog(t, log); l[1]["mode"] != "resume" {
		t.Fatalf("log = %+v", l)
	}

	// An unknown thread starts fresh.
	opts.ResumeSessionID = "thr-gone"
	c3, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	if c3.Resumed() || c3.SessionID() == "thr-gone" || c3.SessionID() == "" {
		t.Fatalf("resumed=%v id=%s", c3.Resumed(), c3.SessionID())
	}
}

func TestCodexInterruptAndFailure(t *testing.T) {
	opts, _ := codexFake(t)
	c, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.StopReason != "cancelled" {
		t.Fatalf("cancel: %+v, %v", res, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("interrupt took too long")
	}
	if res.Text == "" {
		t.Fatal("partial text was lost")
	}
	if !c.Alive() {
		t.Fatal("interrupt must leave the process usable")
	}

	if _, err := c.Prompt(context.Background(), "FAIL", nil); err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatalf("failure: %v", err)
	}

	// A file change asking for write access outside the working directory
	// is declined.
	res, err = c.Prompt(context.Background(), "APPROVE", nil)
	if err != nil || res.Text != "decision: decline" {
		t.Fatalf("approval: %+v, %v", res, err)
	}
}

func TestCodexSteerJoinsTheRunningTurn(t *testing.T) {
	opts, _ := codexFake(t)
	c, err := DialCodex(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Steer(context.Background(), "x"); err != ErrNoActiveTurn {
		t.Fatalf("steer with no turn: %v", err)
	}
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if c.Steer(context.Background(), "use the other file") == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.Text != "steered: use the other file" || res.StopReason != "end_turn" {
		t.Fatalf("steer: %+v, %v", res, err)
	}
}
