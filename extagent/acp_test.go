package extagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linanwx/nagobot/extagent/acpfake"
)

func TestMain(m *testing.M) {
	if os.Getenv(acpfake.EnvVar) != "" {
		acpfake.Main()
	}
	if os.Getenv(acpfake.ClaudeEnvVar) != "" {
		acpfake.ClaudeMain()
		os.Exit(0)
	}
	if os.Getenv(acpfake.AgyEnvVar) != "" {
		acpfake.AgyMain()
		os.Exit(0)
	}
	if os.Getenv(acpfake.CodexEnvVar) != "" {
		acpfake.CodexMain()
	}
	os.Exit(m.Run())
}

func fakeOpts(t *testing.T) ACPOptions {
	t.Helper()
	dir := t.TempDir()
	return ACPOptions{
		Name:       "fake",
		Command:    os.Args[0],
		Env:        map[string]string{acpfake.EnvVar: "1"},
		Cwd:        dir,
		WriteRoots: []string{dir},
	}
}

type recorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *recorder) handle(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recorder) kinds() []EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []EventKind
	for _, e := range r.events {
		out = append(out, e.Kind)
	}
	return out
}

func TestACPPromptMapsUpdatesAndSkipsBanner(t *testing.T) {
	ctx := context.Background()
	c, err := DialACP(ctx, fakeOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var rec recorder
	res, err := c.Prompt(ctx, "hello there\nsecond line", rec.handle)
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "end_turn" || res.Text != "echo: hello there" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage.CachedReadTokens != 20 || res.Usage.TotalTokens != 35 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	got := rec.kinds()
	want := []EventKind{EventThought, EventToolCall, EventToolUpdate, EventPlan, EventText, EventText}
	if strings.Join(kindStrings(got), ",") != strings.Join(kindStrings(want), ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	upd := rec.events[2]
	if upd.Status != "completed" || upd.Output != "1: hi" {
		t.Fatalf("tool update = %+v", upd)
	}
}

func kindStrings(ks []EventKind) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

// The probed agy sends its own requests with STRING ids; the reply must echo
// the id as sent, and the edit is allowed only under a write root.
func TestACPPermissionFollowsWriteRoots(t *testing.T) {
	ctx := context.Background()
	opts := fakeOpts(t)
	c, err := DialACP(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	res, err := c.Prompt(ctx, "WRITE "+filepath.Join(opts.Cwd, "out.txt"), nil)
	if err != nil || res.Text != "permission:allow" {
		t.Fatalf("inside cwd: %+v %v", res, err)
	}
	res, err = c.Prompt(ctx, "WRITE /etc/passwd", nil)
	if err != nil || res.Text != "permission:deny" {
		t.Fatalf("outside cwd: %+v %v", res, err)
	}
}

func TestACPCancelEndsThePrompt(t *testing.T) {
	c, err := DialACP(context.Background(), fakeOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "cancelled" || res.Text == "" {
		t.Fatalf("result = %+v", res)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %s", time.Since(start))
	}
	// The session stays usable after a cancel.
	res, err = c.Prompt(context.Background(), "again", nil)
	if err != nil || res.Text != "echo: again" {
		t.Fatalf("after cancel: %+v %v", res, err)
	}
}

// session/load replays history before answering. The replay must not leak
// into the next prompt's reply.
func TestACPResumeDiscardsReplay(t *testing.T) {
	ctx := context.Background()
	opts := fakeOpts(t)
	opts.ResumeSessionID = "s-123"
	opts.Model = "m-high"
	c, err := DialACP(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Resumed() || c.SessionID() != "s-123" {
		t.Fatalf("resumed=%v id=%s", c.Resumed(), c.SessionID())
	}
	res, err := c.Prompt(ctx, "next", nil)
	if err != nil || res.Text != "echo: next" {
		t.Fatalf("result = %+v %v", res, err)
	}
}

func TestACPResumeFailureStartsFresh(t *testing.T) {
	opts := fakeOpts(t)
	opts.ResumeSessionID = "gone"
	c, err := DialACP(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Resumed() || c.SessionID() == "gone" || c.SessionID() == "" {
		t.Fatalf("resumed=%v id=%s", c.Resumed(), c.SessionID())
	}
}

func TestPoolReusesAndBounds(t *testing.T) {
	p := NewPool()
	dials := 0
	dial := func(ctx context.Context) (Conn, error) {
		dials++
		return DialACP(ctx, fakeOpts(t))
	}
	ctx := context.Background()
	l1, err := p.Acquire(ctx, "a", 1, dial)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire(ctx, "b", 1, dial); err != ErrBusy {
		t.Fatalf("over limit: %v", err)
	}
	l1.Release(time.Minute)
	l2, err := p.Acquire(ctx, "a", 1, dial)
	if err != nil {
		t.Fatal(err)
	}
	if l2.Conn != l1.Conn || l2.Fresh() || dials != 1 {
		t.Fatalf("not reused: dials=%d fresh=%v", dials, l2.Fresh())
	}
	l2.Release(10 * time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for l1.Conn.Alive() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if l1.Conn.Alive() {
		t.Fatal("idle connection was not closed")
	}
	p.CloseAll()
}

// ACP cannot add input to a running prompt, so a steer cancels the current
// step and continues the session with the correction as the next prompt.
func TestACPSteerCancelsAndContinues(t *testing.T) {
	opts := fakeOpts(t)
	log := filepath.Join(opts.Cwd, "log.jsonl")
	opts.Env[acpfake.LogEnvVar] = log
	c, err := DialACP(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Steer(context.Background(), "x"); err != ErrNoActiveTurn {
		t.Fatalf("steer with no prompt: %v", err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		if err := c.Steer(context.Background(), "steer: say hi"); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := c.Prompt(ctx, "SLOW", nil)
	if err != nil || res.StopReason != "end_turn" || !strings.HasSuffix(res.Text, "echo: steer: say hi") {
		t.Fatalf("steer: %+v, %v", res, err)
	}
	data, _ := os.ReadFile(log)
	if n := strings.Count(string(data), "\n"); n != 2 {
		t.Fatalf("want 2 prompts in the same session, log:\n%s", data)
	}
}
