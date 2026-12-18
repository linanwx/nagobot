package thread

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/agent"
	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/session"
	"github.com/linanwx/nagobot/tools"
)

func newRoutingTestAgents(t *testing.T, workspace string) *agent.AgentRegistry {
	t.Helper()
	dir := filepath.Join(workspace, "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"search.md": "---\nname: search\ndescription: s\nspecialty: [search, toolcall]\n---\nbody\n",
		"coder.md":  "---\nname: coder\ndescription: c\nspecialty: [toolcall]\n---\nbody\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return agent.NewRegistry(workspace)
}

func TestExecutorRuleRoutesAgentBySpecialty(t *testing.T) {
	f := newExternalFixture(t)
	owner := f.thread("discord:owner")
	group := f.thread("discord:group")
	f.rules = []config.ModelRule{
		{Type: config.ModelRuleSpecialty, Name: "search", Executor: "fake", ModelType: "gemini-4-hydrogen-medium"},
		{Type: config.ModelRuleSpecialty, Name: "toolcall", Provider: "openrouter", ModelType: "x"},
	}

	ce, err := owner.resolveChildExecutor(owner.childKey(false, "s1"), "search", "", "", "", "")
	if err != nil || ce.name != "fake" || ce.model != "gemini-4-hydrogen-medium" || !ce.bind {
		t.Fatalf("search should route to fake with the rule's model, got %+v err=%v", ce, err)
	}
	// An explicit model wins over the rule's.
	ce, _ = owner.resolveChildExecutor(owner.childKey(false, "s2"), "search", "", "", "", "other")
	if ce.model != "other" {
		t.Fatalf("explicit model should win, got %q", ce.model)
	}
	// A native provider override bypasses the rule.
	if ce, _ := owner.resolveChildExecutor(owner.childKey(false, "s3"), "search", "", "", "openrouter", "x"); ce.external() {
		t.Fatal("provider override must stay native")
	}
	// coder hits the native toolcall rule.
	if ce, _ := owner.resolveChildExecutor(owner.childKey(false, "c1"), "coder", "", "", "", ""); ce.external() {
		t.Fatal("coder must stay native")
	}
	// Outside allowedRoots the executor rule does not fall back to the next
	// rule: the dispatch is refused and says how to run it natively.
	if _, err := group.resolveChildExecutor(group.childKey(false, "s4"), "search", "", "", "", ""); err == nil || !strings.Contains(err.Error(), "params.provider") {
		t.Fatalf("group search must be refused, got err=%v", err)
	}
	// Explicit native without a provider would hit the executor rule at run
	// time, so it is refused at dispatch.
	if _, err := owner.resolveChildExecutor(owner.childKey(false, "s6"), "search", config.ExecutorNative, "", "", ""); err == nil {
		t.Fatal("explicit native without provider must be refused for an executor-routed agent")
	}
	// An agent rule outranks the specialty rule.
	f.rules = append([]config.ModelRule{{Type: config.ModelRuleAgent, Name: "search", Provider: "openrouter", ModelType: "y"}}, f.rules...)
	if ce, _ := owner.resolveChildExecutor(owner.childKey(false, "s5"), "search", "", "", "", ""); ce.external() {
		t.Fatal("native agent rule must outrank executor specialty rule")
	}
}

// A session that runs natively (a main session) on an agent that
// thread.models routes to an executor fails the turn; it never falls back to
// the next rule.
func TestMainSessionOnExecutorRoutedAgentErrors(t *testing.T) {
	f := newExternalFixture(t)
	f.rules = []config.ModelRule{
		{Type: config.ModelRuleAgent, Name: "search", Executor: "fake"},
		{Type: config.ModelRuleSpecialty, Name: "search", Provider: "openrouter", ModelType: "x"},
	}
	th := f.thread("discord:owner")
	a, err := f.mgr.cfg.Agents.New("search")
	if err != nil {
		t.Fatal(err)
	}
	th.Agent = a
	th.tools = tools.NewRegistry()
	if mc := th.resolvedModelConfig(); mc != nil {
		t.Fatalf("executor rule must not resolve to a native model, got %+v", mc)
	}
	_, err = th.run(context.Background(), "hi", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeDiscord))
	if err == nil || !strings.Contains(err.Error(), "only run dispatched subagents") {
		t.Fatalf("main session must fail the turn, got %v", err)
	}
	// A provider override on the wake bypasses rules entirely.
	th.modelOverrideProvider, th.modelOverrideModel = "openrouter", "x"
	if err := th.executorRuleConflict(); err != nil {
		t.Fatalf("override must bypass the rule: %v", err)
	}
}

func TestExternalFirstPromptCarriesTheAgentsInstructions(t *testing.T) {
	f := newExternalFixture(t)
	key := "discord:owner:threads:find"
	session.UpdateMeta(f.mgr.SessionDir(key), func(m *session.Meta) { m.Executor = "fake" })
	th := f.thread(key)
	a, err := f.mgr.cfg.Agents.New("search")
	if err != nil {
		t.Fatal(err)
	}
	th.Agent = a
	th.tools = tools.NewRegistry()
	if _, err := th.run(context.Background(), "look it up", "", nil, SinkSet{}, SessionSink{}, MessageSink{}, "", nil, string(WakeSession)); err != nil {
		t.Fatal(err)
	}
	p := readFakePrompts(t, f.logPath)[0]["text"]
	if !strings.Contains(p, "\nbody\n") || !strings.Contains(p, "look it up") || !strings.Contains(p, "SESSIONKEY = "+key) {
		t.Fatalf("first prompt lacks the agent's instructions: %q", p)
	}
}

func TestNativeChildKeepsDispatchedModelOnLaterWakes(t *testing.T) {
	f := newExternalFixture(t)
	f.rules = []config.ModelRule{
		{Type: config.ModelRuleAgent, Name: "search", Executor: "fake"},
	}
	owner := f.thread("discord:owner")
	if _, _, err := owner.CreateOrWakeSubagent(context.Background(), "search", "pinned", "go", "openrouter", "x", "native", ""); err != nil {
		t.Fatal(err)
	}
	key := "discord:owner:threads:pinned"
	meta := session.ReadMeta(f.mgr.SessionDir(key))
	if meta.OverrideProvider != "openrouter" || meta.OverrideModel != "x" {
		t.Fatalf("override not written: %+v", meta)
	}
	th := f.thread(key)
	a, err := f.mgr.cfg.Agents.New("search")
	if err != nil {
		t.Fatal(err)
	}
	th.Agent = a
	// A follow-up (steer, compression) names no provider.
	th.applyModelOverride(&WakeMessage{Source: WakeSession, Message: "steer"})
	if err := th.executorRuleConflict(); err != nil {
		t.Fatalf("later wake lost the dispatched model: %v", err)
	}
	if mc := th.resolvedModelConfig(); mc == nil || mc.Provider != "openrouter" || mc.ModelType != "x" {
		t.Fatalf("resolved %+v, want openrouter/x", mc)
	}
}
