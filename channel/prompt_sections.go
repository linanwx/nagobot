package channel

import (
	"regexp"
	"strings"

	"github.com/linanwx/nagobot/thread"
)

// systemPromptSection is one piece of a rendered system prompt, for the
// inspector's collapsed view.
type systemPromptSection struct {
	// Title is the first H1 in the section, else the block type, else "".
	Title string `json:"title"`
	// BlockType is the `type:` of the injected block it belongs to, if any.
	BlockType string `json:"block_type"`
	Text      string `json:"text"`
	Tokens    int    `json:"tokens"`
}

var (
	promptFenceRe     = regexp.MustCompile("^\\s*(```|~~~)")
	promptBlockTypeRe = regexp.MustCompile(`^type:\s*(\S.*)$`)
)

// splitPromptSections splits a rendered system prompt into the pieces it was
// assembled from. Two boundaries exist in the text:
//
//   - an injected block's YAML header, a `---` line followed by `type: X`
//     (agent_identity, people_knowledge, user_preference, …);
//   - an H1 (`# Context`, `# Tools`, …), which is how system-prompt sections
//     and most block bodies open.
//
// A header and the H1 directly under it are ONE section: the header says what
// the block is, the H1 names it. So an H1 starts a new section only once the
// current one already has a heading. Lines inside a code fence never split.
//
// Sections are contiguous slices of the original lines, so joining every
// section's text with "\n" reproduces the prompt exactly.
func splitPromptSections(prompt string) []systemPromptSection {
	lines := strings.Split(prompt, "\n")
	var sections []systemPromptSection
	start, title, blockType := 0, "", ""
	inFence, inHeader := false, false

	flush := func(end int) {
		if end <= start {
			return
		}
		text := strings.Join(lines[start:end], "\n")
		s := systemPromptSection{Title: title, BlockType: blockType, Text: text, Tokens: thread.EstimateTextTokens(text)}
		if s.Title == "" {
			s.Title = blockType
		}
		sections = append(sections, s)
		start, title = end, ""
	}

	for i, line := range lines {
		if inHeader {
			inHeader = line != "---"
			continue
		}
		if promptFenceRe.MatchString(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if line == "---" && i+1 < len(lines) {
			if m := promptBlockTypeRe.FindStringSubmatch(lines[i+1]); m != nil {
				flush(i)
				blockType = strings.TrimSpace(m[1])
				inHeader = true
				continue
			}
		}
		if h1, ok := strings.CutPrefix(line, "# "); ok {
			if title != "" {
				flush(i)
			}
			title = strings.TrimSpace(h1)
		}
	}
	flush(len(lines))
	return sections
}
