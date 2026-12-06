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

func agyFake(t *testing.T) (AgyOptions, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log.jsonl")
	return AgyOptions{
		Name:    "agy",
		Command: os.Args[0],
		Env:     map[string]string{acpfake.AgyEnvVar: "1", acpfake.LogEnvVar: log},
		Cwd:     dir,
		Model:   "gemini-4-neon-high",
	}, log
}

func TestAgyPromptMapsStreamJSONAndResumes(t *testing.T) {
	opts, log := agyFake(t)
	c, err := DialAgy(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if c.SessionID() != "" || c.Resumed() {
		t.Fatalf("fresh conn: id=%q resumed=%v", c.SessionID(), c.Resumed())
	}
	var rec recorder
	res, err := c.Prompt(context.Background(), "-do it\nmore", rec.handle)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "echo: -do it" || res.StopReason != "end_turn" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage.CachedReadTokens != 20 || res.Usage.ThoughtTokens != 2 || res.Usage.TotalTokens != 37 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	got := rec.kinds()
	want := []EventKind{EventThought, EventText, EventToolCall, EventToolUpdate, EventText}
	if len(got) != len(want) {
		t.Fatalf("events = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v", got)
		}
	}
	if rec.events[2].ToolKind != "read" || !strings.Contains(rec.events[2].Input, "hello.txt") {
		t.Fatalf("tool call = %+v", rec.events[2])
	}
	id := c.SessionID()
	if !strings.HasPrefix(id, "conv-") {
		t.Fatalf("conversation id = %q", id)
	}
	if _, err := c.Prompt(context.Background(), "again", nil); err != nil {
		t.Fatal(err)
	}
	// A new process resumes the same conversation.
	opts.ResumeSessionID = id
	c2, _ := DialAgy(context.Background(), opts)
	if !c2.Resumed() || c2.SessionID() != id {
		t.Fatalf("resumed conn: %q %v", c2.SessionID(), c2.Resumed())
	}
	if _, err := c2.Prompt(context.Background(), "third", nil); err != nil {
		t.Fatal(err)
	}
	entries := claudeLog(t, log)
	if len(entries) != 3 || entries[0]["sessionId"] != "" || entries[1]["sessionId"] != id || entries[2]["sessionId"] != id {
		t.Fatalf("log = %v", entries)
	}
	for _, e := range entries {
		if !strings.Contains(e["args"], "--dangerously-skip-permissions") || e["model"] != "gemini-4-neon-high" {
			t.Fatalf("args = %v", e)
		}
	}
	if entries[0]["text"] != "-do it\nmore" {
		t.Fatalf("prompt = %q", entries[0]["text"])
	}
}

func TestAgyFailureAndDenial(t *testing.T) {
	opts, _ := agyFake(t)
	c, _ := DialAgy(context.Background(), opts)
	if _, err := c.Prompt(context.Background(), "FAIL", nil); err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatalf("fail: %v", err)
	}
	c, _ = DialAgy(context.Background(), opts)
	if _, err := c.Prompt(context.Background(), "DENY", nil); err == nil || !strings.Contains(err.Error(), "write_file") {
		t.Fatalf("deny: %v", err)
	}
}

func TestAgyCancel(t *testing.T) {
	opts, _ := agyFake(t)
	c, _ := DialAgy(context.Background(), opts)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.StopReason != "cancelled" {
		t.Fatalf("cancel: %+v, %v", res, err)
	}
	if c.SessionID() == "" {
		t.Fatal("conversation id lost on cancel")
	}
}

func steerUntilAccepted(c Steerer, text string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.Steer(context.Background(), text) == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAgySteerInterruptsAndResumes(t *testing.T) {
	opts, log := agyFake(t)
	c, _ := DialAgy(context.Background(), opts)
	if err := c.Steer(context.Background(), "x"); err != ErrNoActiveTurn {
		t.Fatalf("steer with no turn: %v", err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		steerUntilAccepted(c, "use the other file")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.Text != "steered: use the other file" || res.StopReason != "end_turn" {
		t.Fatalf("steer: %+v, %v", res, err)
	}
	if res.Usage.TotalTokens != 74 {
		t.Fatalf("usage not summed: %+v", res.Usage)
	}
	entries := claudeLog(t, log)
	if len(entries) != 2 || entries[1]["sessionId"] == "" || entries[1]["text"] != "use the other file" {
		t.Fatalf("log = %v", entries)
	}
}

func TestAgySteerBeforeConversationRestartsTheTask(t *testing.T) {
	opts, _ := agyFake(t)
	c, _ := DialAgy(context.Background(), opts)
	go func() {
		time.Sleep(150 * time.Millisecond)
		steerUntilAccepted(c, "smaller please")
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOWEARLY", nil)
	if err != nil || res.Text != "restarted: smaller please" {
		t.Fatalf("steer: %+v, %v", res, err)
	}
}
