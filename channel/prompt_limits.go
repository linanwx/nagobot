package channel

import "strings"

// promptFileTokenLimits are the sizes the skills ask each maintained file to
// stay under, by file name. The skills are the rule; this copy is for display,
// and TestPromptFileTokenLimitsMatchTheSkills keeps the two equal.
var promptFileTokenLimits = map[string]int{
	"USER.md":             10000,
	"file-track.md":       6000,
	"people_knowledge.md": 5000,
	"world_knowledge.md":  2000,
	"clarify.md":          300,
}

// promptFileTokenLimit returns the suggested size of the file at path, or 0
// when no skill sets one.
func promptFileTokenLimit(path string) int {
	if strings.Contains(path, "://") {
		return 0
	}
	return promptFileTokenLimits[path[strings.LastIndexAny(path, `/\`)+1:]]
}
