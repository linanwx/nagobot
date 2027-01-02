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
	"github.com/linanwx/nagobot/skills"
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
	if !strings.Contains(wake, "context_files:") || !strings.Contains(wake, "- "+vfAgent) {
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

func TestContextFilesNoteOnlyWithUnread(t *testing.T) {
	const note = "These files are not in your context, possibly due to compression. You may make mistakes if you keep ignoring these files."
	const payload = "---\nsource: discord\nsender: user\n---\n\nhi"
	unread := ctxfiles.Entry{Path: vfAgent, State: "unread"}
	changed := ctxfiles.Entry{Path: vfCalendar, State: "changed"}

	for name, tc := range map[string]struct {
		stale []ctxfiles.Entry
		want  bool
	}{
		"unread only":        {[]ctxfiles.Entry{unread}, true},
		"unread and changed": {[]ctxfiles.Entry{unread, changed}, true},
		"changed only":       {[]ctxfiles.Entry{changed}, false},
	} {
		wake := withContextFiles(payload, tc.stale)
		t.Logf("%s:\n%s", name, wake)
		if !tc.want {
			if strings.Contains(wake, "note:") {
				t.Errorf("%s: note present:\n%s", name, wake)
			}
			continue
		}
		// The note is the last line of context_files, the header's last field.
		if !strings.Contains(wake, "    note: "+note+"\n---\n") {
			t.Errorf("%s: note missing or not last:\n%s", name, wake)
		}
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

// An external executor reads real files itself: their text stays out of the
// first prompt and their paths are listed, while virtual files are inlined.
func TestExternalPromptListsRealFilesInsteadOfInlining(t *testing.T) {
	ws, newThread := contextFixture(t)
	th := newThread("friend", "discord:alice:threads:job")
	rootDir := th.mgr.SessionDir("discord:alice")
	os.MkdirAll(rootDir, 0o755)
	userMD := filepath.Join(rootDir, "USER.md")
	os.WriteFile(userMD, []byte("- prefers short replies\n"), 0o644)

	instr := th.externalInstructions()
	if strings.Contains(instr, "prefers short replies") || strings.Contains(instr, "something happened") {
		t.Fatalf("real file text inlined:\n%s", instr)
	}
	if !strings.Contains(instr, "You talk like a friend. Workspace: "+ws) {
		t.Fatalf("agent template missing:\n%s", instr)
	}

	list := th.externalReadingList("discord:alice", rootDir)
	for _, want := range []string{userMD, filepath.Join(ws, "system", "world_knowledge.md")} {
		if strings.Count(list, want) != 1 {
			t.Errorf("reading list should name %s once:\n%s", want, list)
		}
	}
}

// The skills section is a bound file of its own: the guide no longer carries
// it, and an external agent's inlined instructions carry it once.
func TestSkillsAreBoundSeparatelyFromTheGuide(t *testing.T) {
	ws, newThread := contextFixture(t)
	dir := filepath.Join(ws, "system", "sections")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "dispatch.md"), []byte("---\nname: dispatch\npriority: 220\n---\n# Dispatch\n\nHow to dispatch.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "skills.md"), []byte("---\nname: skills\npriority: 500\n---\n# Skills\n\nCheck for a skill.\n\n{{SKILLS}}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "session-files.md"), []byte("---\nname: session-files\npriority: 600\n---\n# Session files\n\nWhat is where.\n"), 0o644)

	th := newThread("friend", "discord:alice")
	th.mgr.cfg.Sections = agent.NewSectionRegistry(dir)
	th.mgr.cfg.Skills = skills.NewRegistry()
	th.mgr.cfg.SkillsDir = filepath.Join(ws, "skills")
	os.MkdirAll(filepath.Join(ws, "skills", "make-tea"), 0o755)
	os.WriteFile(filepath.Join(ws, "skills", "make-tea", "SKILL.md"), []byte("---\nname: make-tea\ndescription: Brews tea.\n---\nBoil water.\n"), 0o644)

	set := th.contextFileSet(nil)
	content := func(path string) string {
		f, ok := set.Lookup(path)
		if !ok {
			t.Fatalf("%s is not bound", path)
		}
		c, _ := ctxfiles.Content(f)
		return c
	}
	guide, list := content(vfGuide), content(vfSkills)
	if strings.Contains(guide, "# Skills") || strings.Contains(guide, "make-tea") {
		t.Errorf("the guide still carries the skills section:\n%s", guide)
	}
	if !strings.Contains(guide, "How to dispatch.\n\n# Session files") {
		t.Errorf("the guide lost a section or its spacing:\n%s", guide)
	}
	if !strings.HasPrefix(list, "# Skills\n\nCheck for a skill.") || !strings.Contains(list, "make-tea") || strings.Contains(list, "How to dispatch.") {
		t.Errorf("nagobot://skills:\n%s", list)
	}
	if got := strings.Count(th.externalInstructions(), "# Skills"); got != 1 {
		t.Errorf("an external agent's instructions carry the skills section %d times, want 1", got)
	}
	if got := th.buildSystemPromptParts().Static; !strings.Contains(got, "How to dispatch.\n\n# Skills") {
		t.Errorf("the injected layout changed:\n%s", got)
	}
}
