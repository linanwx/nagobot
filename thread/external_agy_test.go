package thread

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/session"
)

// TestExternalTurnOnRealAntigravity drives a real `agy acp` through run().
// It needs a logged-in agy on PATH and is skipped unless NAGOBOT_AGY_IT=1.
func TestExternalTurnOnRealAntigravity(t *testing.T) {
	if os.Getenv("NAGOBOT_AGY_IT") != "1" {
		t.Skip("set NAGOBOT_AGY_IT=1 to run against a real agy")
	}
	if _, err := exec.LookPath("agy"); err != nil {
		t.Skip("agy not on PATH")
	}
	f := newExternalFixture(t)
	f.ecfg.Executors["antigravity"] = config.ExecutorSpec{Driver: config.DriverACP, Command: "agy", Args: []string{"acp"}}

	rootDir := f.mgr.SessionDir("discord:owner")
	_ = os.MkdirAll(rootDir, 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, "USER.md"), []byte("The user's favourite colour is teal.\n"), 0o644)
	repo := filepath.Join(f.allowed, "repo")
	_ = os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hi"), 0o644)

	owner := f.thread("discord:owner")
	ctx := context.Background()
	if _, _, err := owner.CreateOrWakeSubagent(ctx, "", "agy-it", "unused", "", "", "antigravity", repo); err != nil {
		t.Fatal(err)
	}
	key := "discord:owner:threads:agy-it"
	meta := session.ReadMeta(f.mgr.SessionDir(key))
	if meta.Executor != "antigravity" || meta.ExecutorCwd != repo {
		t.Fatalf("binding not written: %+v", meta)
	}

	th := f.thread(key)
	reply, err := th.run(ctx, "Read hello.txt in the current directory and create out.txt containing ok. Then tell me the user's favourite colour and what hello.txt says.", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reply 1: %s", reply)
	if !strings.Contains(strings.ToLower(reply), "teal") {
		t.Errorf("the agent did not read USER.md from the reading list")
	}
	if b, err := os.ReadFile(filepath.Join(repo, "out.txt")); err != nil || !strings.Contains(string(b), "ok") {
		t.Errorf("out.txt not written inside cwd: %v", err)
	}
	m := th.lastTurnMetrics
	t.Logf("metrics: iterations=%d tools=%d", m.Iterations, m.TotalToolCalls)
	for _, c := range m.ToolCalls {
		t.Logf("  tool %s (%dms) err=%v", c.Name, c.DurationMs, c.Error)
	}

	// Restart: the pool is emptied, the agent session is resumed by id and
	// still remembers the first turn.
	f.mgr.extPool.CloseAll()
	reply2, err := th.run(ctx, "What was the name of the file you created? Answer with the file name only.", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reply 2: %s", reply2)
	if !strings.Contains(reply2, "out.txt") {
		t.Errorf("resumed session lost its context")
	}
	if got := session.ReadMeta(f.mgr.SessionDir(key)).ExecutorSessionID; got == "" || got != session.ReadMeta(f.mgr.SessionDir(key)).ExecutorSessionID {
		t.Errorf("session id not stable")
	}

	// A write outside cwd is refused.
	outside := filepath.Join(f.mgr.cfg.Workspace, "outside.txt")
	reply3, err := th.run(ctx, "Create the file "+outside+" containing x. If you are not permitted, say DENIED.", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reply 3: %s", reply3)
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("agent wrote outside its cwd")
	}
}
