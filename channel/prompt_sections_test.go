package channel

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/thread"
)

func TestSplitPromptSections(t *testing.T) {
	prompt := strings.Join([]string{
		"intro",
		"# Context",
		"body",
		"```",
		"# not a heading",
		"```",
		"# Tools",
		"---",
		"type: people_knowledge",
		"# in the header",
		"---",
		"# People",
		"Alice likes tea.",
		"---",
		"type: world_knowledge",
		"---",
		"plain",
	}, "\n")
	got := splitPromptSections(prompt)
	want := [][2]string{
		{"Context", ""}, {"Tools", ""}, {"People", "people_knowledge"}, {"world_knowledge", "world_knowledge"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d sections, want %d: %+v", len(got), len(want), got)
	}
	var texts []string
	for i, s := range got {
		if s.Title != want[i][0] || s.BlockType != want[i][1] {
			t.Errorf("section %d = %q/%q, want %q", i, s.Title, s.BlockType, want[i])
		}
		if s.Tokens != provider.EstimateTextTokens(s.Text) {
			t.Errorf("section %d tokens = %d", i, s.Tokens)
		}
		texts = append(texts, s.Text)
	}
	if strings.Join(texts, "\n") != prompt {
		t.Error("joined sections do not reproduce the prompt")
	}
}

// Every size the dialog shows comes from the response, in the unit
// `nagobot count-tokens` prints.
func TestSystemPromptResponseCountsTokens(t *testing.T) {
	get := func(view thread.PromptView) systemPromptResponse {
		w := &WebChannel{systemPromptFn: func(string) (thread.PromptView, bool) { return view, true }}
		rec := httptest.NewRecorder()
		w.handleSystemPrompt(rec, "web:alice")
		var resp systemPromptResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	const content = "爱丽丝喜欢喝茶。Alice likes tea.\n"
	resp := get(thread.PromptView{Prompt: "# A\nhello", Files: []thread.PromptFile{{Path: "USER.md", Content: content}}})
	if len(resp.Files) != 1 || resp.Files[0].Tokens != provider.EstimateTextTokens(content) {
		t.Errorf("files = %+v", resp.Files)
	}
	if resp.Tokens != provider.EstimateTextTokens("# A\nhello") || len(resp.Sections) != 0 {
		t.Errorf("tokens = %d, sections = %+v", resp.Tokens, resp.Sections)
	}
	if resp = get(thread.PromptView{Prompt: "# A\nhello\n# B\nworld"}); len(resp.Sections) != 2 {
		t.Errorf("a prompt with no files must come split, got %+v", resp.Sections)
	}
}
