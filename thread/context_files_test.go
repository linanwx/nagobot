package thread

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/linanwx/nagobot/agent"
	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
	"github.com/linanwx/nagobot/thread/msg"
	"github.com/linanwx/nagobot/tools"
)

// contextFixture is a workspace with a soul-like agent (tools, user memory)
// and a tool-less one, and a session with a USER.md.
func contextFixture(t *testing.T) (ws string, newThread func(agentName, key string) *Thread) {
	t.Helper()
	ws = t.TempDir()
	agents := filepath.Join(ws, "agents")
	os.MkdirAll(agents, 0o755)
	os.WriteFile(filepath.Join(agents, "friend.md"), []byte("---\nname: friend\nsections:\n  - user_memory_section\n  - clarify_section\n---\n# Friend\n\nYou talk like a friend. Workspace: {{WORKSPACE}}\n"), 0o644)
	os.WriteFile(filepath.Join(agents, "quoter.md"), []byte("---\nname: quoter\ndisable_tools: true\n---\nQuote it.\n"), 0o644)
	os.MkdirAll(filepath.Join(ws, "system"), 0o755)
	os.WriteFile(filepath.Join(ws, "system", "world_knowledge.md"), []byte("- something happened\n"), 0o644)

	sessionsDir := filepath.Join(ws, "sessions")
	sm, err := session.NewManager(sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	reg := agent.NewRegistry(ws)
	mgr := NewManager(&ThreadConfig{Agents: reg, Workspace: ws, Sessions: sm})
	newThread = func(agentName, key string) *Thread {
		a, err := reg.New(agentName)
		if err != nil {
			t.Fatal(err)
		}
		return &Thread{Agent: a, sessionKey: key, mgr: mgr, tools: tools.NewRegistry()}
	}
	return ws, newThread
}

func TestFileContextModeOnlyForAgentsThatCanRead(t *testing.T) {
	_, newThread := contextFixture(t)
	if !newThread("friend", "discord:alice").fileContextMode() {
		t.Fatal("an agent with tools should read its context from files")
	}
	if newThread("quoter", "web:abc:quote").fileContextMode() {
		t.Fatal("a tool-less agent cannot read; it must keep the injected prompt")
	}
	th := newThread("friend", "discord:alice")
	th.mgr.cfg.InjectedContextFn = func() bool { return true }
	if th.fileContextMode() {
		t.Fatal("thread.injectedContext must restore the injected prompt")
	}
}

func TestBoundContextFilesAndFirstTurnReminder(t *testing.T) {
	ws, newThread := contextFixture(t)
	th := newThread("friend", "discord:alice")
	dir := th.mgr.SessionDir("discord:alice")
	os.MkdirAll(dir, 0o755)
	userMD := filepath.Join(dir, "USER.md")
	os.WriteFile(userMD, []byte("- prefers short replies\n"), 0o644)

	set := th.contextFileSet(nil)
	paths := strings.Join(set.Paths(), "\n")
	for _, want := range []string{vfAgent, vfGuide, vfSession, vfCalendar, vfSessions, userMD, filepath.Join(ws, "system", "world_knowledge.md")} {
		if !strings.Contains(paths, want) {
			t.Errorf("bound files miss %s:\n%s", want, paths)
		}
	}
	if strings.Contains(paths, "heartbeat.md") {
		t.Errorf("heartbeat.md bound for an agent that does not declare it:\n%s", paths)
	}

	f, _ := set.Lookup(vfAgent)
	if got, _ := ctxfiles.Content(f); !strings.Contains(got, "You talk like a friend. Workspace: "+ws) {
		t.Fatalf("nagobot://agent does not render the resolved template:\n%s", got)
	}
	f, _ = set.Lookup(vfSession)
	if got, _ := ctxfiles.Content(f); !strings.Contains(got, "session_key: discord:alice") || !strings.Contains(got, "user-facing") {
		t.Fatalf("nagobot://session:\n%s", got)
	}

	// clarify.md does not exist yet, so it is not offered.
	stale := set.Stale()
	for _, e := range stale {
		if strings.HasSuffix(e.Path, "clarify.md") {
			t.Fatal("a missing file was offered")
		}
		if e.State != "unread" {
			t.Fatalf("first turn: %+v", e)
		}
	}

	wake := buildWakePayload(WakeDiscord, "hi", "t1", "discord:alice", dir, "", "p/m", "friend", time.UTC, "user", "alice", "discord:1", "", "", "", time.Time{}, "", true)
	wake = withContextFiles(wake, stale)
	mapping, body, ok := msg.ParseFrontmatter(wake)
	if !ok || strings.TrimSpace(body) != "hi" {
		t.Fatalf("wake broken:\n%s", wake)
	}
	if !strings.Contains(wake, "context_files:") || !strings.Contains(wake, "- "+vfAgent) || !strings.Contains(wake, "note:") {
		t.Fatalf("context_files missing:\n%s", wake)
	}
	// The field comes before the message, so a first turn reads before it answers.
	if strings.Index(wake, "context_files:") > strings.Index(wake, "\nhi") {
		t.Fatal("context_files after the message")
	}
	_ = mapping

	// Once everything is read, nothing is listed.
	var history []provider.Message
	for i, e := range stale {
		f, _ := set.Lookup(e.Path)
		c, _ := ctxfiles.Content(f)
		id := fmt.Sprintf("call_%d", i)
		history = append(history, provider.Message{Role: "assistant", ToolCalls: []provider.ToolCall{{
			ID: id, Type: "function", Function: provider.FunctionCall{Name: "read_file", Arguments: `{"path":"x"}`}}}})
		history = append(history, provider.Message{Role: "tool", Name: "read_file", ToolCallID: id,
			Content: "---\ntool: read_file\nstatus: ok\npath: " + e.Path + "\nview: full\ncontent_sha: " + ctxfiles.SHA(c) + "\n---\n"})
	}
	if again := th.contextFileSet(history).Stale(); len(again) != 0 {
		t.Fatalf("read files still listed: %+v", again)
	}
	if got := withContextFiles(wake, nil); got != wake {
		t.Fatal("an empty list changed the wake")
	}
}

func TestSlimWakeHeaderKeepsOnlyWhatChanges(t *testing.T) {
	wake := buildWakePayload(WakeDiscord, "hello", "t1", "discord:alice", "/tmp/s", "via discord", "openrouter/google/gemini-3.8-flash", "soul", time.UTC, "user", "alice", "discord:1", "", "", "", time.Time{}, "", true)
	for _, gone := range []string{"thread:", "session:", "session_dir:", "agent:", "delivery:", "action:", "supports_vision:"} {
		if strings.Contains(wake, gone) {
			t.Errorf("slim wake still carries %s\n%s", gone, wake)
		}
	}
	for _, kept := range []string{"source: discord", "time:", "model: openrouter/google/gemini-3.8-flash", "sender: user", "sender_name: alice", "sender_id: discord:1"} {
		if !strings.Contains(wake, kept) {
			t.Errorf("slim wake lost %s\n%s", kept, wake)
		}
	}
	peer := buildWakePayload(WakeSession, "do x", "t1", "cron:job", "", "", "p/m", "soul", time.UTC, "system", "", "", "", "", "discord:alice", time.Time{}, "", true)
	if !strings.Contains(peer, "caller_session_key: discord:alice") {
		t.Errorf("slim wake lost the caller:\n%s", peer)
	}
}

func TestTier1LeavesBoundReadsAlone(t *testing.T) {
	body := strings.Repeat("- a line of USER.md\n", 400)
	bound := provider.Message{Role: "tool", Name: "read_file", Timestamp: time.Now().Add(-5 * time.Hour),
		Content: "---\ntool: read_file\nstatus: ok\npath: /x/USER.md\nview: full\ncontent_sha: abc\n---\n" + body}
	if got := computeToolCompressed(&bound); got != "" {
		t.Fatalf("a bound read was rewritten:\n%.200s", got)
	}
	plain := bound
	plain.Content = "---\ntool: read_file\nstatus: ok\npath: /x/notes.md\n---\n" + body
	if got := computeToolCompressed(&plain); got == "" {
		t.Fatal("an ordinary old read was not compressed; the exemption is too wide")
	}
}

func TestWakeSourcesBlockCarriesEveryAction(t *testing.T) {
	block := (&Thread{}).wakeSourcesBlock()
	for _, text := range []string{promptWakeUser.Text(), promptWakeHeartbeat.Text(), promptWakeCompression.Text(), promptWakeProgress.Text()} {
		if !strings.Contains(block, text) {
			t.Errorf("guide lost an action: %q", text)
		}
	}
}

// The context-budget trim drops the oldest turns from what is sent. A bound
// read in a dropped turn is gone from the model's view, so the wake must list
// the file again; the history on disk still holding it does not count.
func TestTrimmedBoundReadIsListedAgain(t *testing.T) {
	ws, newThread := contextFixture(t)
	th := newThread("friend", "discord:alice")
	th.mgr.cfg.ContextWindowTokens = 40000

	set := th.contextFileSet(nil)
	f, _ := set.Lookup(vfAgent)
	c, _ := ctxfiles.Content(f)
	read := func(id string) []provider.Message {
		return []provider.Message{
			provider.UserMessage("hi"),
			{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: id, Type: "function", Function: provider.FunctionCall{Name: "read_file", Arguments: `{}`}}}},
			{Role: "tool", Name: "read_file", ToolCallID: id,
				Content: "---\ntool: read_file\nstatus: ok\npath: " + vfAgent + "\nview: full\ncontent_sha: " + ctxfiles.SHA(c) + "\n---\n" + c},
			{Role: "assistant", Content: "ok"},
		}
	}
	filler := strings.Repeat("words to fill the context window ", 400)
	history := read("call_old")
	for i := 0; i < 12; i++ {
		history = append(history, provider.UserMessage(filler), provider.Message{Role: "assistant", Content: filler})
	}
	_ = ws
	sess := &session.Session{Messages: history}

	var got *ctxfiles.Set
	wake := buildWakePayload(WakeDiscord, "hello", "t1", th.sessionKey, "", "", "p/m", "friend", time.UTC, "user", "alice", "discord:1", "", "", "", time.Time{}, "", true)
	msgs, turn := th.buildMessageHistory(t.Context(), agent.Prompt{Static: "You are nagobot."}, wake, "", nil, sess, th.contextFilesAnnotator(&got))
	for _, m := range msgs {
		if m.ToolCallID == "call_old" {
			t.Fatal("fixture did not trigger the trim")
		}
	}
	if !strings.Contains(turn[0].Content, "- "+vfAgent) || msgs[len(msgs)-1].Content != turn[0].Content {
		t.Fatalf("a read the trim dropped must be listed again:\n%.600s", turn[0].Content)
	}

	// Without the trim the same read counts.
	th.mgr.cfg.ContextWindowTokens = 1000000
	msgs, _ = th.buildMessageHistory(t.Context(), agent.Prompt{Static: "You are nagobot."}, wake, "", nil, sess, th.contextFilesAnnotator(&got))
	kept := false
	for _, m := range msgs {
		kept = kept || m.ToolCallID == "call_old"
	}
	if !kept {
		t.Fatal("fixture trimmed at a large window")
	}
	if got.View(vfAgent) != ctxfiles.SHA(c) {
		t.Fatalf("a read that is sent was listed anyway:\n%.600s", turn[0].Content)
	}
}
