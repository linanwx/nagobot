package thread

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/extagent/acpfake"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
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

type externalFixture struct {
	mgr     *Manager
	ecfg    *config.ExecutorsConfig
	logPath string
	allowed string
	rules   []config.ModelRule
}

func newExternalFixture(t *testing.T) *externalFixture {
	t.Helper()
	tmp := t.TempDir()
	store, err := session.NewManager(filepath.Join(tmp, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(tmp, "projects")
	if err := os.MkdirAll(filepath.Join(allowed, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &externalFixture{logPath: filepath.Join(tmp, "prompts.jsonl"), allowed: allowed}
	f.ecfg = &config.ExecutorsConfig{
		Executors: map[string]config.ExecutorSpec{
			"fake": {Driver: config.DriverACP, Command: os.Args[0], Env: map[string]string{
				acpfake.EnvVar:    "1",
				acpfake.LogEnvVar: f.logPath,
			}},
		},
		AllowedRoots: []string{"discord:owner"},
		AllowedDirs:  []string{allowed},
	}
	f.mgr = NewManager(&ThreadConfig{
		Sessions:    store,
		Workspace:   tmp,
		ExecutorsFn: func() *config.ExecutorsConfig { return f.ecfg },
		ModelsFn:    func() []config.ModelRule { return f.rules },
		Agents:      newRoutingTestAgents(t, tmp),
	})
	t.Cleanup(f.mgr.Shutdown)
	return f
}

func (f *externalFixture) thread(key string) *Thread {
	return &Thread{sessionKey: key, mgr: f.mgr}
}

func TestResolveChildExecutorRules(t *testing.T) {
	f := newExternalFixture(t)
	owner := f.thread("discord:owner")
	group := f.thread("discord:group")
	repo := filepath.Join(f.allowed, "repo")

	cases := []struct {
		name                       string
		th                         *Thread
		executor, cwd, prov, model string
		wantExternal               bool
		wantErr                    string
	}{
		{"default is native", owner, "", "", "", "", false, ""},
		{"external for the owner", owner, "fake", repo, "", "m", true, ""},
		{"unknown executor", owner, "nope", "", "", "", false, "not configured"},
		{"not for other conversations", group, "fake", "", "", "", false, "not enabled"},
		{"provider does not apply", owner, "fake", "", "openrouter", "x", false, "provider applies only"},
		{"cwd outside allowedDirs", owner, "fake", "/etc", "", "", false, "outside executors.allowedDirs"},
		{"cwd without external", owner, "", repo, "", "", false, "only to external"},
		{"explicit native", owner, "native", "", "", "", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ext, err := c.th.ValidateChildExecutor(false, "task", "", c.executor, c.cwd, c.prov, c.model)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil || ext != c.wantExternal {
				t.Fatalf("ext=%v err=%v", ext, err)
			}
		})
	}

	// Default executor applies to new children of an allowed root only, and
	// never when a native provider override was asked for.
	f.ecfg.Default = "fake"
	if ext, _ := owner.ValidateChildExecutor(false, "d1", "", "", "", "", ""); !ext {
		t.Fatal("default executor not applied for the owner")
	}
	if ext, _ := owner.ValidateChildExecutor(false, "d2", "", "", "", "openrouter", "x"); ext {
		t.Fatal("default executor must not override an explicit provider")
	}
	if ext, _ := group.ValidateChildExecutor(false, "d3", "", "", "", "", ""); ext {
		t.Fatal("default executor leaked into a non-allowed conversation")
	}
}

func TestExecutorBindingNeverChanges(t *testing.T) {
	f := newExternalFixture(t)
	owner := f.thread("discord:owner")
	key := "discord:owner:threads:job"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "fake"; m.ExecutorModel = "m1" })

	if _, err := owner.ValidateChildExecutor(false, "job", "", "native", "", "", ""); err == nil || !strings.Contains(err.Error(), "cannot switch") {
		t.Fatalf("switch to native: %v", err)
	}
	if _, err := owner.ValidateChildExecutor(false, "job", "", "", "", "", "m2"); err == nil {
		t.Fatal("model change on a bound child was accepted")
	}
	if ext, err := owner.ValidateChildExecutor(false, "job", "", "", "", "", ""); err != nil || !ext {
		t.Fatalf("plain follow-up: ext=%v err=%v", ext, err)
	}

	// A native child that already exists cannot become external.
	nativeKey := "discord:owner:threads:old"
	if p, _ := owner.sessionFilePathFor(nativeKey); p != "" {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte{}, 0o644)
	}
	if _, err := owner.ValidateChildExecutor(false, "old", "", "fake", "", "", ""); err == nil || !strings.Contains(err.Error(), "cannot switch") {
		t.Fatalf("native → external: %v", err)
	}
}

func readFakePrompts(t *testing.T, path string) []map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]string
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// End to end through run(): the turn goes to the agent, the reply lands in
// session.jsonl, the agent session id is kept in meta.json, the reading list
// is sent only on the first prompt of an agent session, and the model chosen
// at dispatch reaches the agent.
func TestExternalTurnRunsInTheAgent(t *testing.T) {
	f := newExternalFixture(t)
	rootDir := f.mgr.SessionDir("discord:owner")
	_ = os.MkdirAll(rootDir, 0o755)
	_ = os.WriteFile(filepath.Join(rootDir, "USER.md"), []byte("likes tea"), 0o644)

	key := "discord:owner:threads:job"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) {
		m.Executor = "fake"
		m.ExecutorModel = "m-high"
	})
	th := f.thread(key)
	ctx := context.Background()

	reply, err := th.run(ctx, "---\nsender: session\n---\nfirst task", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reply, "echo: You are running as a subagent of nagobot") {
		t.Fatalf("reply = %q", reply)
	}
	reply2, err := th.run(ctx, "second task", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil || reply2 != "echo: second task" {
		t.Fatalf("second turn: %q %v", reply2, err)
	}

	prompts := readFakePrompts(t, f.logPath)
	if len(prompts) != 2 {
		t.Fatalf("prompts = %d", len(prompts))
	}
	if !strings.Contains(prompts[0]["text"], filepath.Join(rootDir, "USER.md")) || !strings.Contains(prompts[0]["text"], "first task") {
		t.Fatalf("first prompt lacks the reading list or task: %q", prompts[0]["text"])
	}
	if strings.Contains(prompts[0]["text"], "sender: session") {
		t.Fatal("wake frontmatter leaked to the agent")
	}
	if prompts[1]["text"] != "second task" {
		t.Fatalf("second prompt repeated the preamble: %q", prompts[1]["text"])
	}
	if prompts[0]["model"] != "m-high" {
		t.Fatalf("model = %q", prompts[0]["model"])
	}
	meta := session.ReadMeta(f.mgr.SessionDir(key))
	if meta.ExecutorSessionID == "" || meta.ExecutorSessionID != prompts[0]["sessionId"] {
		t.Fatalf("session id not persisted: %+v", meta)
	}

	sess, err := f.mgr.cfg.Sessions.Reload(key)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range sess.Messages {
		roles = append(roles, m.Role)
	}
	// The first turn records the whole first prompt (system,
	// source=external_prompt) and the agent's read_file step as a native
	// tool_call/tool pair; the second turn resumes and sends no prompt copy.
	if strings.Join(roles, ",") != "user,system,assistant,tool,assistant,user,assistant,tool,assistant" {
		t.Fatalf("session roles = %v", roles)
	}
	if m := sess.Messages[1]; !strings.Contains(m.Content, "first task") || !strings.Contains(m.Content, "<nagobot-instructions>") {
		t.Fatalf("first prompt not recorded: %q", m.Content)
	}
	call, res := sess.Messages[2], sess.Messages[3]
	if len(call.ToolCalls) != 1 || call.ToolCalls[0].Function.Name != "read" || res.ToolCallID != call.ToolCalls[0].ID || res.Content == "" {
		t.Fatalf("tool step not recorded as a pair: %+v / %+v", call, res)
	}

	// A restarted daemon (empty pool) resumes the same agent session and
	// does not resend the preamble.
	f.mgr.extPool.CloseAll()
	if _, err := th.run(ctx, "third task", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession)); err != nil {
		t.Fatal(err)
	}
	prompts = readFakePrompts(t, f.logPath)
	if got := prompts[2]; got["sessionId"] != meta.ExecutorSessionID || got["text"] != "third task" || got["model"] != "m-high" {
		t.Fatalf("resume: %+v", got)
	}

	if th.lastTurnMetrics == nil || th.lastTurnMetrics.TotalToolCalls < 1 {
		t.Fatalf("progress metrics not fed: %+v", th.lastTurnMetrics)
	}
}

// The claude-cli driver learns nothing up front and runs a process per
// turn; through run() it must still send the reading list once and resume
// the same Claude Code session on the next turn.
func TestExternalTurnOnClaudeDriver(t *testing.T) {
	f := newExternalFixture(t)
	f.ecfg.Executors["claude"] = config.ExecutorSpec{Driver: config.DriverClaudeCLI, Command: os.Args[0], Env: map[string]string{
		acpfake.ClaudeEnvVar: "1",
		acpfake.LogEnvVar:    f.logPath,
		"CLAUDE_CONFIG_DIR":  filepath.Join(f.allowed, "cc"),
	}}
	key := "discord:owner:threads:cc"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "claude" })
	th := f.thread(key)
	ctx := context.Background()
	if _, err := th.run(ctx, "first", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession)); err != nil {
		t.Fatal(err)
	}
	reply, err := th.run(ctx, "second", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil || reply != "echo: second" {
		t.Fatalf("second: %q %v", reply, err)
	}
	p := readFakePrompts(t, f.logPath)
	if !strings.Contains(p[0]["text"], "You are running as a subagent") || p[0]["mode"] != "new" {
		t.Fatalf("first prompt: %+v", p[0])
	}
	if p[1]["text"] != "second" || p[1]["mode"] != "resume" || p[1]["sessionId"] != p[0]["sessionId"] {
		t.Fatalf("second prompt: %+v", p[1])
	}
	if got := session.ReadMeta(f.mgr.SessionDir(key)).ExecutorSessionID; got != p[0]["sessionId"] {
		t.Fatalf("meta session id = %q", got)
	}
}

func TestExternalTurnOnCodexDriver(t *testing.T) {
	f := newExternalFixture(t)
	state := filepath.Join(f.allowed, "codex-state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	f.ecfg.Executors["codex"] = config.ExecutorSpec{Driver: config.DriverCodexApp, Command: os.Args[0], Model: "gpt-6.1-sol", Env: map[string]string{
		acpfake.CodexEnvVar:      "1",
		acpfake.LogEnvVar:        f.logPath,
		acpfake.CodexStateEnvVar: state,
	}}
	key := "discord:owner:threads:cx"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "codex" })
	th := f.thread(key)
	ctx := context.Background()
	reply, err := th.run(ctx, "first", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil || !strings.HasPrefix(reply, "echo: ") {
		t.Fatalf("first: %q %v", reply, err)
	}
	// A new process resumes the thread recorded in meta.json.
	f.mgr.extPool.CloseAll()
	reply, err = th.run(ctx, "second", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil || reply != "echo: second" {
		t.Fatalf("second: %q %v", reply, err)
	}
	p := readFakePrompts(t, f.logPath)
	if !strings.Contains(p[0]["text"], "You are running as a subagent") || p[0]["mode"] != "new" || p[0]["model"] != "gpt-6.1-sol" {
		t.Fatalf("first prompt: %+v", p[0])
	}
	if p[1]["text"] != "second" || p[1]["mode"] != "resume" || p[1]["sessionId"] != p[0]["sessionId"] {
		t.Fatalf("second prompt: %+v", p[1])
	}
	if got := session.ReadMeta(f.mgr.SessionDir(key)).ExecutorSessionID; got != p[0]["sessionId"] {
		t.Fatalf("meta session id = %q", got)
	}
}

// agy-cli learns its conversation id only from the first run, so the first
// prompt must still carry the preamble and the id must reach meta.json.
func TestExternalTurnOnAgyCLIDriver(t *testing.T) {
	f := newExternalFixture(t)
	f.ecfg.Executors["agy"] = config.ExecutorSpec{Driver: config.DriverAgyCLI, Command: os.Args[0], Model: "gemini-4-neon-high", Env: map[string]string{
		acpfake.AgyEnvVar: "1",
		acpfake.LogEnvVar: f.logPath,
	}}
	key := "discord:owner:threads:agy"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "agy" })
	th := f.thread(key)
	ctx := context.Background()
	reply, err := th.run(ctx, "first", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession))
	if err != nil || !strings.HasPrefix(reply, "echo: ") {
		t.Fatalf("first: %q %v", reply, err)
	}
	id := session.ReadMeta(f.mgr.SessionDir(key)).ExecutorSessionID
	if id == "" {
		t.Fatal("conversation id not recorded")
	}
	// Same pooled conn: no preamble again.
	if _, err := th.run(ctx, "second", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession)); err != nil {
		t.Fatal(err)
	}
	// A new process resumes the recorded conversation.
	f.mgr.extPool.CloseAll()
	if _, err := th.run(ctx, "third", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession)); err != nil {
		t.Fatal(err)
	}
	p := readFakePrompts(t, f.logPath)
	if len(p) != 3 || !strings.Contains(p[0]["text"], "You are running as a subagent") || p[0]["sessionId"] != "" {
		t.Fatalf("first prompt: %+v", p)
	}
	if p[1]["text"] != "second" || p[1]["sessionId"] != id || p[2]["text"] != "third" || p[2]["sessionId"] != id {
		t.Fatalf("later prompts: %+v", p[1:])
	}
}

// A message that would join a running native turn is steered into a running
// external turn on an agent that supports it, and lands in session.jsonl
// between the task and the reply.
func TestExternalTurnSteersMidTurn(t *testing.T) {
	f := newExternalFixture(t)
	state := filepath.Join(f.allowed, "codex-state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	f.ecfg.Executors["codex"] = config.ExecutorSpec{Driver: config.DriverCodexApp, Command: os.Args[0], Env: map[string]string{
		acpfake.CodexEnvVar:      "1",
		acpfake.CodexStateEnvVar: state,
	}}
	key := "discord:owner:threads:steer"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "codex" })
	th := f.thread(key)
	var once sync.Once
	start := time.Now()
	inject := func() []provider.Message {
		var out []provider.Message
		if time.Since(start) > 500*time.Millisecond {
			once.Do(func() { out = []provider.Message{provider.UserMessage("use the other file")} })
		}
		return out
	}
	reply, err := th.run(context.Background(), "SLOW", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", inject, string(WakeSession))
	if err != nil || reply != "steered: use the other file" {
		t.Fatalf("reply %q, %v", reply, err)
	}
	sess, err := f.mgr.cfg.Sessions.Reload(key)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range sess.Messages {
		roles = append(roles, m.Role+":"+strings.SplitN(m.Content, "\n", 2)[0])
	}
	var steered bool
	for _, m := range sess.Messages {
		steered = steered || (m.Role == "user" && m.Content == "use the other file")
	}
	if !steered || sess.Messages[0].Role != "user" || sess.Messages[1].Role != "system" {
		t.Fatalf("session = %q", roles)
	}
}

func TestExternalExecutorsGuideOnlyWhereUsable(t *testing.T) {
	f := newExternalFixture(t)
	f.ecfg.MaxConcurrent = 3
	f.ecfg.Executors["cc"] = config.ExecutorSpec{Driver: config.DriverClaudeCLI, Command: "claude"}
	f.ecfg.Executors["cx"] = config.ExecutorSpec{Driver: config.DriverCodexApp, Command: "codex"}
	if g := f.thread("discord:group").externalExecutorsGuide(); g != "" {
		t.Fatalf("group chat got the guide: %q", g)
	}
	g := f.thread("discord:owner").externalExecutorsGuide()
	for _, want := range []string{"## External executors", "cx takes it mid-turn", "fake stops its current step", "cc receives it after turn_ended", "at most 3 external executor children"} {
		if !strings.Contains(g, want) {
			t.Fatalf("guide missing %q:\n%s", want, g)
		}
	}
	if strings.Contains(g, "{{") {
		t.Fatalf("unrendered placeholder:\n%s", g)
	}
}
