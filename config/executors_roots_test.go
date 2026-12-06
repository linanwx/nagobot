package config

import "testing"

func TestRootAllowed(t *testing.T) {
	var nilCfg *ExecutorsConfig
	if nilCfg.RootAllowed("discord:a") {
		t.Fatal("nil config must allow nothing")
	}
	cases := []struct {
		roots []string
		key   string
		want  bool
	}{
		{nil, "discord:group", true},
		{[]string{"*"}, "telegram:x", true},
		{[]string{"discord:owner"}, "discord:owner", true},
		{[]string{"discord:owner"}, "discord:group", false},
	}
	for _, c := range cases {
		e := &ExecutorsConfig{AllowedRoots: c.roots}
		if got := e.RootAllowed(c.key); got != c.want {
			t.Errorf("roots=%v key=%s: got %v want %v", c.roots, c.key, got, c.want)
		}
	}
}

func TestValidateExecutorRules(t *testing.T) {
	ex := &ExecutorsConfig{Executors: map[string]ExecutorSpec{"antigravity": {Driver: DriverAgyCLI, Command: "agy"}}}
	ok := ModelRule{Type: ModelRuleSpecialty, Name: "search", Executor: "antigravity", ModelType: "gemini-4-hydrogen-medium"}
	bad := []ModelRule{
		{Type: ModelRuleSession, Name: "discord:1", Executor: "antigravity"},
		{Type: ModelRuleAgent, Name: "search", Executor: "antigravity", Provider: "openrouter"},
		{Type: ModelRuleAgent, Name: "search", Executor: "codex"},
	}
	c := &Config{Executors: ex}
	c.Thread.Models = []ModelRule{ok}
	if err := c.validateExecutorRules(); err != nil {
		t.Fatalf("valid rule rejected: %v", err)
	}
	for _, r := range bad {
		c.Thread.Models = []ModelRule{r}
		if err := c.validateExecutorRules(); err == nil {
			t.Errorf("rule %+v should be rejected", r)
		}
	}
}
