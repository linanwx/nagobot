package agent

import "github.com/linanwx/nagobot/prompts"

// Headers of the blocks Build() assembles: the `prompt:` value of each block's
// YAML header, so one line. The text lives in prompts/templates/headers/.
var (
	promptHeaderAgentIdentity     = prompts.Declare("headers/agent-identity", prompts.OneLine())
	promptHeaderCoreMechanism     = prompts.Declare("headers/core-mechanism", prompts.OneLine())
	promptHeaderWorldKnowledge    = prompts.Declare("headers/world-knowledge", prompts.OneLine())
	promptHeaderGlobalInstruction = prompts.Declare("headers/global-instruction", prompts.OneLine())
	promptHeaderPeopleKnowledge   = prompts.Declare("headers/people-knowledge", prompts.OneLine())
	promptHeaderCurrentContext    = prompts.Declare("headers/current-context", prompts.OneLine())
	promptHeaderActiveSessions    = prompts.Declare("headers/active-sessions", prompts.OneLine())
)

// promptCalendarNight ends the calendar between 00:00 and 04:00.
var promptCalendarNight = prompts.Declare("headers/calendar-night", prompts.OneLine(), prompts.WithVars("TODAY", "TOMORROW"))

// GlobalAbout, WorldKnowledgeAbout and PeopleKnowledgeAbout are the header
// lines of those blocks, for a session that binds the files instead of
// receiving them injected (shown in the read result).
func GlobalAbout() string          { return promptHeaderGlobalInstruction.Text() }
func WorldKnowledgeAbout() string  { return promptHeaderWorldKnowledge.Text() }
func PeopleKnowledgeAbout() string { return promptHeaderPeopleKnowledge.Text() }
