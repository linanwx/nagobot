// Package agent provides prompt builders.
package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/prompts"
)

const dateLayout = "2006-01-02 (Monday)"

// calendarNightEndHour is the local hour until which the calendar ends with
// the note about what "today" and "tomorrow" usually mean at night.
const calendarNightEndHour = 4

// Agent builds a system prompt for a thread run.
type Agent struct {
	Name      string
	workspace string
	loc       *time.Location   // session timezone; nil = local
	vars      map[string]any   // lazy placeholder overrides, applied at Build time
	meta      TemplateMeta     // parsed frontmatter (includes Sections)
	sections  *SectionRegistry // shared core section registry
}

// SetSections sets the shared SectionRegistry for core section assembly.
func (a *Agent) SetSections(s *SectionRegistry) {
	a.sections = s
}

// SetLocation sets the timezone used for {{DATE}} and {{CALENDAR}} resolution.
func (a *Agent) SetLocation(loc *time.Location) {
	a.loc = loc
}

// Set records a placeholder replacement applied lazily at Build time.
// Supported value types: string, time.Time, []string.
func (a *Agent) Set(key string, value any) *Agent {
	if a.vars == nil {
		a.vars = make(map[string]any)
	}
	a.vars[key] = value
	return a
}

// Prompt is a built system prompt split by how often its text changes.
//
// Static is the agent template, the core sections and GLOBAL.md: it changes
// only when a template or a deployment-wide instruction is edited, so it is
// byte-identical across turns, sessions and days. Dynamic is everything that
// moves on its own: the date and calendar, world and people knowledge, the
// session summaries, and the per-session sections (USER.md, memory index,
// clarify, file-track). Every provider caches by prefix, so the
// split is what keeps a nightly USER.md edit or a date rollover from
// invalidating the static part as well; see "Prompt layout and caching" in
// CLAUDE.md.
type Prompt struct {
	Static  string
	Dynamic string
}

// Joined renders the prompt as one string, static first. It is the text a
// provider that receives a single system message sees, byte for byte.
func (p Prompt) Joined() string {
	switch {
	case strings.TrimSpace(p.Dynamic) == "":
		return p.Static
	case strings.TrimSpace(p.Static) == "":
		return p.Dynamic
	}
	return p.Static + "\n\n" + p.Dynamic
}

// Build returns the whole system prompt as one string (BuildParts joined).
func (a *Agent) Build() string {
	return a.BuildParts().Joined()
}

// BuildParts constructs the system prompt in two parts:
//
// Static:
//  1. Agent personality (read template)
//  2. Core sections (auto-append from SectionRegistry)
//  3. GLOBAL.md
//
// Dynamic, least volatile first:
//  4. Current date and calendar
//  5. World knowledge, people knowledge, active-session summaries
//  6. Per-session sections (those declared in frontmatter Sections)
//
// Placeholders are resolved in both parts afterwards.
func (a *Agent) BuildParts() Prompt {
	if a == nil {
		return Prompt{}
	}
	now := a.now()

	// ── Stages 1–3: identity, core sections, GLOBAL.md ──
	// IdentityBlock reads the template, which populates a.meta for the rest.
	static := a.rawIdentityBlock()
	if core := a.rawCoreBlock((*SectionRegistry).Assemble); core != "" {
		static = strings.TrimSpace(static) + "\n\n" + core
	}
	if a.workspace != "" {
		if globalContent := buildGlobal(a.workspace); globalContent != "" {
			globalPath, _ := filepath.Abs(filepath.Join(a.workspace, "system", "GLOBAL.md"))
			globalHeader := fmt.Sprintf("---\ntype: global_instruction\nfile_path: %s\nprompt: %s\n---", globalPath, promptHeaderGlobalInstruction.Text())
			static += "\n\n" + globalHeader + "\n\n" + globalContent
		}
	}

	// ── Stage 4: Current date. It used to sit in the first core section,
	// which made every midnight rewrite the prompt from that point on. ──
	var dyn []string
	dyn = append(dyn, a.rawCurrentContextBlock(now))

	// ── Stage 5: Deployment-wide blocks rewritten by nightly jobs ──
	if a.workspace != "" {
		// World Knowledge — written by cron, updated periodically.
		if wkContent := buildWorldKnowledge(a.workspace); wkContent != "" {
			wkPath, _ := filepath.Abs(filepath.Join(a.workspace, "system", "world_knowledge.md"))
			wkHeader := fmt.Sprintf("---\ntype: world_knowledge\nfile_path: %s\nprompt: %s\n---", wkPath, promptHeaderWorldKnowledge.Text())
			dyn = append(dyn, wkHeader+"\n\n"+wkContent)
		}

		// People Knowledge — cross-session, time-sensitive knowledge about people
		// (recent activity, upcoming plans, with confidence), written nightly by
		// the people-knowledge cron. Injected for any agent that grounds on the
		// user's world (declares user_memory_section): the agents that read
		// USER.md to disambiguate and personalize — soul, search, the media
		// previewers — benefit from knowing who the people are too.
		// Tool/cron agents without user memory are left clean.
		if a.declaresSection(SectionUserMemory) {
			if pkContent := buildPeopleKnowledge(a.workspace); pkContent != "" {
				pkPath, _ := filepath.Abs(filepath.Join(a.workspace, "system", "people_knowledge.md"))
				pkHeader := fmt.Sprintf("---\ntype: people_knowledge\nfile_path: %s\nprompt: %s\n---", pkPath, promptHeaderPeopleKnowledge.Text())
				dyn = append(dyn, pkHeader+"\n\n"+pkContent)
			}
		}

		// Active sessions — one line per session, rewritten whenever any
		// session's dream updates its summary.
		dyn = append(dyn, a.rawSessionsBlock())
	}

	// ── Stage 6: Per-session sections (frontmatter opt-in) ──
	consumed := a.sectionVarsConsumed()
	for _, name := range a.meta.Sections {
		if val, ok := a.vars[name]; ok {
			formatted := formatVar(val)
			if strings.TrimSpace(formatted) != "" {
				dyn = append(dyn, formatted)
			}
		}
	}

	return Prompt{
		Static:  a.resolvePlaceholders(static, now, consumed),
		Dynamic: a.resolvePlaceholders(strings.Join(dyn, "\n\n"), now, consumed),
	}
}

func (a *Agent) now() time.Time {
	now := time.Now()
	if a.loc != nil {
		now = now.In(a.loc)
	}
	return now
}

// sectionVarsConsumed marks the per-session section vars this agent renders
// as blocks of their own, so placeholder resolution leaves them alone.
func (a *Agent) sectionVarsConsumed() map[string]bool {
	consumed := make(map[string]bool, len(a.meta.Sections))
	for _, name := range a.meta.Sections {
		if _, ok := a.vars[name]; ok {
			consumed[name] = true
		}
	}
	return consumed
}

func (a *Agent) rawIdentityBlock() string {
	body := a.readTemplate()
	header := fmt.Sprintf("---\ntype: agent_identity\nfile_path: %s\nprompt: %s\n---", a.templatePath(), promptHeaderAgentIdentity.Text())
	return header + "\n\n" + strings.TrimSpace(body)
}

func (a *Agent) rawCoreBlock(assemble func(*SectionRegistry) string) string {
	if a.sections == nil {
		return ""
	}
	a.sections.Reload()
	if a.sections.Count() == 0 {
		return ""
	}
	coreHeader := "---\ntype: core_mechanism\nfile_path: internal\nprompt: " + promptHeaderCoreMechanism.Text() + "\n---"
	return coreHeader + "\n\n" + assemble(a.sections)
}

func (a *Agent) rawCurrentContextBlock(now time.Time) string {
	return "---\ntype: current_context\nfile_path: internal\nprompt: " + promptHeaderCurrentContext.Text() + "\n---\n\n" +
		"- Date: " + now.Format(dateLayout) + "\n- Calendar:\n" + formatCalendar(now)
}

func (a *Agent) rawSessionsBlock() string {
	ssPath, _ := filepath.Abs(filepath.Join(a.workspace, "system", "sessions_summary.json"))
	ssHeader := fmt.Sprintf("---\ntype: active_sessions\nfile_path: %s\nprompt: %s\n---", ssPath, promptHeaderActiveSessions.Text())
	return ssHeader + "\n\n" + buildSessionsSummary(a.workspace)
}

// The blocks below are the same text BuildParts assembles, one at a time,
// for a session that binds them as virtual context files instead of
// receiving them in its system prompt.

// IdentityBlock is the agent template (its identity and working rules).
func (a *Agent) IdentityBlock() string {
	block := a.rawIdentityBlock()
	return a.resolvePlaceholders(block, a.now(), a.sectionVarsConsumed())
}

// sectionSkills is the core section that carries the skill list.
const sectionSkills = "skills"

// CoreBlock is the core sections, how nagobot works for every agent, without
// the skill list, which SkillsBlock renders.
func (a *Agent) CoreBlock() string {
	a.readTemplate()
	block := a.rawCoreBlock(func(r *SectionRegistry) string { return r.AssembleWithout(sectionSkills) })
	return a.resolvePlaceholders(block, a.now(), a.sectionVarsConsumed())
}

// SkillsBlock is the skills section: when to load a skill, and the list.
func (a *Agent) SkillsBlock() string {
	if a.sections == nil {
		return ""
	}
	a.readTemplate()
	a.sections.Reload()
	return a.resolvePlaceholders(a.sections.AssembleOnly(sectionSkills), a.now(), a.sectionVarsConsumed())
}

// CurrentContextBlock is today's date and the calendar around it.
func (a *Agent) CurrentContextBlock() string {
	return a.rawCurrentContextBlock(a.now())
}

// SessionsBlock is the one-line-per-session summary of the deployment.
func (a *Agent) SessionsBlock() string {
	if a.workspace == "" {
		return ""
	}
	return a.rawSessionsBlock()
}

// DeclaresSection reports whether the agent's frontmatter lists the named
// per-session section (it reads the template if it has not been read yet).
func (a *Agent) DeclaresSection(name string) bool {
	if a == nil {
		return false
	}
	a.readTemplate()
	return a.declaresSection(name)
}

// resolvePlaceholders fills the {{...}} placeholders in one part of the
// prompt. Substitution is single-pass per key, as before the split.
func (a *Agent) resolvePlaceholders(prompt string, now time.Time, consumed map[string]bool) string {
	if a.workspace != "" {
		prompt = strings.ReplaceAll(prompt, "{{WORKSPACE}}", a.workspace)
		if strings.Contains(prompt, "{{AGENTS}}") {
			prompt = strings.ReplaceAll(prompt, "{{AGENTS}}", buildAgentsPromptSection(a.workspace))
		}
		// A workspace whose sections predate the split still carries
		// active-sessions.md; it keeps working, only without the caching gain.
		if strings.Contains(prompt, "{{SESSIONS_SUMMARY}}") {
			prompt = strings.ReplaceAll(prompt, "{{SESSIONS_SUMMARY}}", buildSessionsSummary(a.workspace))
		}
	}
	prompt = strings.ReplaceAll(prompt, "{{DATE}}", now.Format(dateLayout))
	prompt = strings.ReplaceAll(prompt, "{{CALENDAR}}", formatCalendar(now))

	// Optional section slots: unset or empty leaves no trace, so a section can
	// carry guidance that only some sessions receive.
	for _, key := range optionalSectionVars {
		if v, ok := a.vars[key]; !ok || strings.TrimSpace(formatVar(v)) == "" {
			prompt = strings.ReplaceAll(prompt, "\n\n{{"+key+"}}", "")
			prompt = strings.ReplaceAll(prompt, "{{"+key+"}}", "")
		}
	}

	for key, value := range a.vars {
		if consumed != nil && consumed[key] {
			continue
		}
		placeholder := "{{" + key + "}}"
		if strings.Contains(prompt, placeholder) {
			prompt = strings.ReplaceAll(prompt, placeholder, formatVar(value))
		}
	}
	return prompt
}

// VarExternalExecutors is the dispatch section's slot for external-executor
// guidance, filled per session by the thread (empty where none may be used).
const VarExternalExecutors = "EXTERNAL_EXECUTORS"

// optionalSectionVars are section placeholders that resolve to nothing when
// the caller sets no value.
var optionalSectionVars = []string{VarExternalExecutors}

// formatVar converts a var value to its string representation.
func formatVar(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []string:
		return strings.Join(v, ", ")
	default:
		return fmt.Sprintf("%v", v)
	}
}

// declaresSection reports whether the agent's frontmatter opts into the named
// section (its `sections:` list). a.meta is populated by readTemplate during
// Stage 1 of Build, so this is valid from Stage 3 onward.
func (a *Agent) declaresSection(name string) bool {
	return slices.Contains(a.meta.Sections, name)
}

// newAgent creates an agent. Template path: workspace/agents/<name>.md.
func newAgent(name, workspace string) *Agent {
	return &Agent{
		Name:      name,
		workspace: workspace,
	}
}

func (a *Agent) templatePath() string {
	if a.workspace == "" {
		return ""
	}
	// Search builtin first (higher priority), then user agents.
	dirs := []string{
		filepath.Join(a.workspace, agentsBuiltinDir),
		filepath.Join(a.workspace, "agents"),
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, a.Name+".md")
		if _, err := os.Stat(path); err == nil {
			return path
		}
		lower := filepath.Join(dir, strings.ToLower(a.Name)+".md")
		if _, err := os.Stat(lower); err == nil {
			return lower
		}
	}
	return filepath.Join(a.workspace, "agents", a.Name+".md") // fallback for error reporting
}

func (a *Agent) readTemplate() string {
	path := a.templatePath()
	if path == "" {
		return "You are nagobot, a helpful AI assistant."
	}
	tpl, err := os.ReadFile(path)
	if err != nil {
		logger.Warn("agent template read failed, using fallback prompt", "name", a.Name, "path", path, "err", err)
		return "You are nagobot, a helpful AI assistant."
	}
	meta, body, hasHeader, _ := ParseTemplate(string(tpl))
	if hasHeader {
		a.meta = meta
	}
	return strings.TrimLeft(body, "\n")
}

func formatCalendar(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}

	location := now.Location().String()
	offset := now.Format("-07:00")

	var sb strings.Builder
	sb.WriteString("Timezone: ")
	sb.WriteString(location)
	sb.WriteString(" (UTC")
	sb.WriteString(offset)
	sb.WriteString(")\n")

	for delta := -7; delta <= 7; delta++ {
		day := now.AddDate(0, 0, delta)

		label := ""
		switch delta {
		case -1:
			label = "Yesterday, "
		case 0:
			label = "Today, "
		case 1:
			label = "Tomorrow, "
		}

		sb.WriteString(formatOffset(delta))
		sb.WriteString(": ")
		sb.WriteString(day.Format("2006-01-02"))
		sb.WriteString(" (")
		sb.WriteString(label)
		sb.WriteString(day.Weekday().String())
		sb.WriteString(")")
		if delta < 7 {
			sb.WriteString("\n")
		}
	}

	// Someone still awake before calendarNightEndHour usually means the
	// previous date by "today".
	if now.Hour() < calendarNightEndHour {
		sb.WriteString("\n\n")
		sb.WriteString(promptCalendarNight.Render(prompts.Vars{
			"TODAY":    now.AddDate(0, 0, -1).Format(dateLayout),
			"TOMORROW": now.Format(dateLayout),
		}))
	}

	return sb.String()
}

func formatOffset(days int) string {
	abs := days
	sign := "+"
	if days < 0 {
		sign = "-"
		abs = -days
	}
	return sign + strconv.Itoa(abs) + "d"
}

func buildAgentsPromptSection(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	reg := NewRegistry(workspace)
	return reg.BuildPromptSection()
}

// buildWorldKnowledge reads system/world_knowledge.md and returns its content for prompt injection.
func buildWorldKnowledge(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return "(no world knowledge available)"
	}
	data, err := os.ReadFile(filepath.Join(workspace, "system", "world_knowledge.md"))
	if err != nil {
		return "(no world knowledge available)"
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return "(no world knowledge available)"
	}
	return content
}

// buildPeopleKnowledge reads system/people_knowledge.md and returns its content
// for prompt injection. Returns "" when absent/empty so no block is injected
// until the people-knowledge cron has written the file at least once.
func buildPeopleKnowledge(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(workspace, "system", "people_knowledge.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// buildGlobal reads system/GLOBAL.md and returns its content for prompt injection.
// This file is never overwritten by onboard --sync, providing a stable customization point.
func buildGlobal(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(workspace, "system", "GLOBAL.md"))
	if err != nil {
		return ""
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return ""
	}
	return content
}

// buildSessionsSummary reads system/sessions_summary.json and formats it for prompt injection.
// Child-thread keys (containing ":threads:") are excluded — only parent sessions get rendered.
// No time-based filtering: stability of the rendered output is critical for prompt caching.
func buildSessionsSummary(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return "(no session summaries available)"
	}
	data, err := os.ReadFile(filepath.Join(workspace, "system", "sessions_summary.json"))
	if err != nil {
		return "(no session summaries available)"
	}

	type entry struct {
		Summary string `json:"summary"`
	}
	var summaries map[string]entry
	if err := json.Unmarshal(data, &summaries); err != nil || len(summaries) == 0 {
		return "(no session summaries available)"
	}

	keys := make([]string, 0, len(summaries))
	for key := range summaries {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var sb strings.Builder
	for _, key := range keys {
		if strings.Contains(key, ":threads:") {
			continue
		}
		e := summaries[key]
		if strings.TrimSpace(e.Summary) == "" {
			continue
		}
		fmt.Fprintf(&sb, "- %s: %s\n", key, e.Summary)
	}
	result := strings.TrimSpace(sb.String())
	if result == "" {
		return "(no session summaries available)"
	}
	return result
}
