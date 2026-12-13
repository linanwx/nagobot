package thread

import (
	"fmt"
	"strings"
	"time"
)

// sourceContextFull is the source of the notice injected when a request
// reaches the context line (contextLoopBudget).
const sourceContextFull = "context_full"

// buildContextFullPayload is the notice asking the model to compress its
// context and resume the task in a new turn.
func buildContextFullPayload(sessionFile string, now time.Time) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "source: %s\n", sourceContextFull)
	fmt.Fprintf(&sb, "time: %s\n", formatWakeTime(now))
	sb.WriteString("sender: system\n")
	if sessionFile != "" {
		fmt.Fprintf(&sb, "session_file: %s\n", sessionFile)
	}
	sb.WriteString("---\n\n")
	sb.WriteString(promptContextFull.Text())
	return markInjected(sb.String())
}

// RequestResume records the task a to=resume dispatch hands to the next turn
// and ends the current one.
func (t *Thread) RequestResume(body string) {
	t.mu.Lock()
	t.resumeBody = body
	t.haltLoop = true
	t.mu.Unlock()
}

// takeResume returns and clears the task recorded by RequestResume.
func (t *Thread) takeResume() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	body := t.resumeBody
	t.resumeBody = ""
	return body
}

// resumeWake is the wake that continues a turn ended by to=resume, delivered
// where the ended turn was. A silent turn keeps its source, so the
// continuation stays silent.
func resumeWake(ended *WakeMessage, body, traceparent string) *WakeMessage {
	source := WakeResume
	if isSilentSource(ended.Source) {
		source = ended.Source
	}
	return &WakeMessage{
		Source:           source,
		Message:          body,
		AgentName:        ended.AgentName,
		OverrideProvider: ended.OverrideProvider,
		OverrideModel:    ended.OverrideModel,
		Vars:             ended.Vars,
		Sinks:            ended.Sinks,
		Traceparent:      traceparent,
	}
}
