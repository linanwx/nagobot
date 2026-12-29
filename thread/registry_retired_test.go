package thread

import (
	"testing"

	"github.com/linanwx/nagobot/tools"
)

func TestModelToolRegistries(t *testing.T) {
	r := tools.NewRegistry()
	r.RegisterDefaultTools(t.TempDir(), tools.DefaultToolsConfig{})
	th := &Thread{mgr: NewManager(&ThreadConfig{Tools: r})}
	for stage, reg := range map[string]*tools.Registry{"default": r, "thread": th.buildTools()} {
		seen := map[string]bool{}
		for _, def := range reg.Defs() {
			seen[def.Function.Name] = true
		}
		if seen["health"] || seen["check_session"] || !seen["read_file"] || (stage == "thread" && !seen["dispatch"]) {
			t.Errorf("%s unexpected tools: %v", stage, reg.Names())
		}
	}
}
