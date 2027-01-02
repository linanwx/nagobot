package channel

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestPromptFileTokenLimitsMatchTheSkills(t *testing.T) {
	// Each skill's sentence, with the number captured.
	rules := []struct{ file, skill, pattern string }{
		{"USER.md", "session-reflect", "([0-9,]+) tokens for `USER\\.md`"},
		{"file-track.md", "session-reflect", "([0-9,]+) tokens for `file-track\\.md`"},
		{"file-track.md", "file-track", "Keep `file-track\\.md` under ([0-9,]+) tokens"},
		{"clarify.md", "dream", "Keep `clarify\\.md` under ([0-9,]+) tokens"},
		{"people_knowledge.md", "people-knowledge-updater", "Keep the file under ([0-9,]+) tokens"},
		{"world_knowledge.md", "world-knowledge-updater", "Keep the file under ([0-9,]+) tokens"},
	}
	covered := map[string]bool{}
	for _, r := range rules {
		data, err := os.ReadFile(filepath.Join("..", "cmd", "templates", "skills", r.skill, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(r.pattern).FindSubmatch(data)
		if m == nil {
			t.Errorf("%s: no token limit for %s", r.skill, r.file)
			continue
		}
		want, err := strconv.Atoi(strings.ReplaceAll(string(m[1]), ",", ""))
		if err != nil {
			t.Fatal(err)
		}
		if got := promptFileTokenLimit("/workspace/" + r.file); got != want {
			t.Errorf("%s: limit = %d, %s says %d", r.file, got, r.skill, want)
		}
		covered[r.file] = true
	}
	for file := range promptFileTokenLimits {
		if !covered[file] {
			t.Errorf("%s has a limit no skill is checked for", file)
		}
	}
	for _, path := range []string{"nagobot://agent", "/workspace/system/GLOBAL.md"} {
		if got := promptFileTokenLimit(path); got != 0 {
			t.Errorf("%s: limit = %d, want none", path, got)
		}
	}
}
