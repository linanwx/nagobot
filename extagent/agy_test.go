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
	want := []EventKind{EventSession, EventThought, EventText, EventToolCall, EventToolUpdate, EventText}
	if len(got) != len(want) {
		t.Fatalf("events = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v", got)
		}
	}
	if rec.events[3].ToolKind != "read" || !strings.Contains(rec.events[3].Input, "hello.txt") {
		t.Fatalf("tool call = %+v", rec.events[3])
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

// Shapes captured from agy 1.5.25 stream-json (2026-12-06): search_web's DONE
// line has no tool_info.output at all.
func TestAgyParserNamesMissingToolOutputAndAnnouncesID(t *testing.T) {
	var evs []Event
	var gotID string
	p := &agyParser{h: func(e Event) { evs = append(evs, e) }, tools: map[int]bool{}, onID: func(id string) { gotID = id }}
	p.line([]byte(`{"event":"init","conversation_id":"conv-1"}`))
	if gotID != "conv-1" {
		t.Fatalf("id not announced at init: %q", gotID)
	}
	p.line([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"search_web","tool_info":{"name":"search_web","parameters":{"query":"go"}}}}`))
	p.line([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"search_web","duration_seconds":1.8,"tool_info":{"name":"search_web","parameters":{"query":"go"}}}}`))
	p.line([]byte(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":3,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/x"},"output":"1 lines, 3 bytes"}}}`))
	var sessions int
	var outs []string
	for _, e := range evs {
		switch e.Kind {
		case EventSession:
			sessions++
		case EventToolUpdate:
			outs = append(outs, e.Output)
		}
	}
	if sessions != 1 {
		t.Fatalf("session events = %d, want 1 (only on change)", sessions)
	}
	if len(outs) != 2 || !strings.Contains(outs[0], "does not report the output of search_web") || outs[1] != "1 lines, 3 bytes" {
		t.Fatalf("outputs = %q", outs)
	}
}

// Captured 2026-12-06: a resumed run's result.usage is the conversation total;
// only the step usage is this run's.
func TestAgyUsageIsThisRunNotTheConversationTotal(t *testing.T) {
	p := &agyParser{tools: map[int]bool{}}
	p.line([]byte(`{"event":"step_update","step_update":{"conversation_id":"c","step_index":7,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":2368,"output_tokens":15,"thinking_tokens":13,"cache_read_tokens":9237,"total_tokens":2383}}}`))
	p.line([]byte(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"ok","usage":{"input_tokens":15703,"output_tokens":310,"thinking_tokens":170,"cache_read_tokens":18035,"total_tokens":16013}}}`))
	if p.usage.InputTokens != 2368 || p.usage.OutputTokens != 15 || p.usage.CachedReadTokens != 9237 || p.usage.ThoughtTokens != 13 {
		t.Fatalf("usage = %+v", p.usage)
	}
}

// TestAgyPromptArgSpillsLargePromptsToAFile: Linux refuses one argv string over
// 128 KiB, and a new agent session's first prompt carries the whole native
// system prompt, so a large prompt must not ride -p inline.
func TestAgyPromptArgSpillsLargePromptsToAFile(t *testing.T) {
	small, cleanup, err := agyPromptArg("hello")
	if err != nil || small != "hello" {
		t.Fatalf("small prompt = %q, %v; want it inline", small, err)
	}
	cleanup()

	big := strings.Repeat("a", 200*1024)
	arg, cleanup, err := agyPromptArg(big)
	if err != nil {
		t.Fatal(err)
	}
	if len(arg) > agyArgMaxBytes {
		t.Fatalf("arg is %d bytes, want a short pointer", len(arg))
	}
	i := strings.Index(arg, os.TempDir())
	if i < 0 {
		t.Fatalf("arg %q does not name the prompt file", arg)
	}
	path := strings.Fields(arg[i:])[0]
	data, err := os.ReadFile(path)
	if err != nil || string(data) != big {
		t.Fatalf("prompt file holds %d bytes (%v), want the full prompt", len(data), err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("prompt file %s survived cleanup", path)
	}
}
