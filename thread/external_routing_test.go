package thread

import (
	"context"
	"os"
	"strings"
	"path/filepath"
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
	// Outside allowedRoots the executor rule is absent and the cascade
	// reaches the native toolcall rule.
	if ce, err := group.resolveChildExecutor(group.childKey(false, "s4"), "search", "", "", "", ""); err != nil || ce.external() {
		t.Fatalf("group search must cascade to native, got %+v err=%v", ce, err)
	}
	// An agent rule outranks the specialty rule.
	f.rules = append([]config.ModelRule{{Type: config.ModelRuleAgent, Name: "search", Provider: "openrouter", ModelType: "y"}}, f.rules...)
	if ce, _ := owner.resolveChildExecutor(owner.childKey(false, "s5"), "search", "", "", "", ""); ce.external() {
		t.Fatal("native agent rule must outrank executor specialty rule")
	}
	// Native resolution never sees executor rules.
	if r := config.FindModelRule(f.rules, config.ModelRuleSpecialty, "search"); r != nil {
		t.Fatalf("FindModelRule returned an executor rule: %+v", r)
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
