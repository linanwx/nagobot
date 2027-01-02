package thread

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/linanwx/nagobot/agent"
	"github.com/linanwx/nagobot/ctxfiles"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/prompts"
	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/session"
	sysmsg "github.com/linanwx/nagobot/thread/msg"
)

var (
	promptBootstrap      = prompts.Declare("headers/bootstrap", prompts.OneLine())
	promptHeaderWakeSrc  = prompts.Declare("headers/wake-sources", prompts.OneLine())
	promptHeaderSessInfo = prompts.Declare("headers/session-info", prompts.OneLine())
	promptWakeUnread     = prompts.Declare("wake/context-files-unread", prompts.OneLine())
)

// Virtual context files. Each renders the same text the injected layout puts
// in the system prompt, so the two layouts tell the model the same things.
const (
	vfAgent       = ctxfiles.Scheme + "agent"
	vfGuide       = ctxfiles.Scheme + "guide"
	vfSkills      = ctxfiles.Scheme + "skills"
	vfSession     = ctxfiles.Scheme + "session"
	vfCalendar    = ctxfiles.Scheme + "calendar"
	vfSessions    = ctxfiles.Scheme + "sessions"
	vfMemoryIndex = ctxfiles.Scheme + "memory-index"
)

// fileContextMode reports whether this turn's agent reads its context from
// bound files rather than receiving it in the system prompt.
//
// Agents that cannot read (no tools) or forget every turn (stateless) keep
// the injected prompt: one cannot act on a reminder, the other would re-read
// everything on every turn. External executors bring their own context.
func (t *Thread) fileContextMode() bool {
	cfg := t.cfg()
	if cfg.InjectedContextFn != nil && cfg.InjectedContextFn() {
		return false
	}
	t.mu.Lock()
	a := t.Agent
	t.mu.Unlock()
	if a == nil || cfg.Agents == nil {
		return false
	}
	def := cfg.Agents.Def(a.Name)
	if def == nil || def.DisableTools || def.TierLossyMode == "stateless" {
		return false
	}
	if _, external := t.boundExecutor(); external {
		return false
	}
	return true
}

// turnPrompt is the system prompt the model receives this turn: the bootstrap
// line in file-context mode, the injected layout otherwise.
func (t *Thread) turnPrompt(fileMode bool) agent.Prompt {
	if fileMode {
		return agent.Prompt{Static: promptBootstrap.Text()}
	}
	return t.buildSystemPromptParts()
}

// prepareAgent sets the per-turn variables every rendering of the agent needs.
func (t *Thread) prepareAgent(a *agent.Agent) {
	a.SetLocation(t.location())
	a.SetSections(t.cfg().Sections)
	a.Set("TOOLS", t.toolsForTurn().Names())
	a.Set("SKILLS", t.buildSkillsSection())
	a.Set(agent.VarExternalExecutors, t.externalExecutorsGuide())
}

// boundContextFiles lists the files this session's agent reads its context
// from, in the order a first turn should read them.
func (t *Thread) boundContextFiles() []ctxfiles.File {
	t.mu.Lock()
	a := t.Agent
	t.mu.Unlock()
	if a == nil {
		return nil
	}
	t.prepareAgent(a)
	ws := t.cfg().Workspace
	sysFile := func(name string) string {
		p, _ := filepath.Abs(filepath.Join(ws, "system", name))
		return p
	}

	files := []ctxfiles.File{
		{Path: vfAgent, Gen: a.IdentityBlock},
		{Path: vfGuide, Gen: func() string { return joinBlocks(a.CoreBlock(), t.wakeSourcesBlock()) }},
		{Path: vfSkills, Gen: a.SkillsBlock},
		{Path: vfSession, Gen: t.sessionInfoBlock},
		{Path: vfCalendar, Gen: a.CurrentContextBlock},
	}
	if ws != "" {
		files = append(files,
			ctxfiles.File{Path: sysFile("GLOBAL.md"), About: agent.GlobalAbout()},
			ctxfiles.File{Path: sysFile("world_knowledge.md"), About: agent.WorldKnowledgeAbout()},
		)
		if a.DeclaresSection(agent.SectionUserMemory) {
			files = append(files, ctxfiles.File{Path: sysFile("people_knowledge.md"), About: agent.PeopleKnowledgeAbout()})
		}
		files = append(files, ctxfiles.File{Path: vfSessions, Gen: a.SessionsBlock})
	}

	sessionFile := func(name, about string) {
		if dir := t.sectionDir(name); dir != "" {
			files = append(files, ctxfiles.File{Path: filepath.Join(dir, name), About: about})
		}
	}
	if a.DeclaresSection(agent.SectionUserMemory) {
		sessionFile("USER.md", promptHeaderUserPreference.Text())
	}
	if a.DeclaresSection(agent.SectionMemoryIndex) {
		files = append(files, ctxfiles.File{Path: vfMemoryIndex, Gen: t.buildMemoryIndexSection})
	}
	if a.DeclaresSection(agent.SectionClarify) {
		sessionFile("clarify.md", promptHeaderClarify.Text())
	}
	if a.DeclaresSection(agent.SectionFileTrack) {
		sessionFile("file-track.md", promptHeaderFileTrack.Text())
	}
	return files
}

func joinBlocks(blocks ...string) string {
	var kept []string
	for _, b := range blocks {
		if strings.TrimSpace(b) != "" {
			kept = append(kept, strings.TrimSpace(b))
		}
	}
	return strings.Join(kept, "\n\n")
}

// wakeSourcesBlock is how to handle each wake source: the texts that ride a
// wake as its `action` in the injected layout, written down once.
func (t *Thread) wakeSourcesBlock() string {
	rows := []struct{ source, text string }{
		{"a channel user (telegram, discord, web, feishu, wecom, socket, cli)", promptWakeUser.Text()},
		{"session", promptWakeSession.Text()},
		{"progress", promptWakeProgress.Text()},
		{"cron", promptWakeCron.Text()},
		{"heartbeat", promptWakeHeartbeat.Text()},
		{"compression", promptWakeCompression.Text()},
		{"resume", promptWakeResume.Text()},
		{"anything else", promptWakeDefault.Text()},
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "---\ntype: wake_sources\nprompt: %s\n---\n", promptHeaderWakeSrc.Text())
	for _, r := range rows {
		fmt.Fprintf(&sb, "\n- %s: %s", r.source, r.text)
	}
	return sb.String()
}

// sessionInfoBlock is nagobot://session: what used to ride every wake as
// session / session_dir / delivery, stated once since it does not change.
func (t *Thread) sessionInfoBlock() string {
	dir := ""
	if t.mgr != nil {
		dir = t.mgr.SessionDir(t.sessionKey)
	}
	if dir != "" {
		dir, _ = filepath.Abs(dir)
	}
	ws, _ := filepath.Abs(t.cfg().Workspace)
	var sb strings.Builder
	fmt.Fprintf(&sb, "---\ntype: session_info\nprompt: %s\n---\n\n", promptHeaderSessInfo.Text())
	fmt.Fprintf(&sb, "- session_key: %s\n", t.sessionKey)
	if dir != "" {
		fmt.Fprintf(&sb, "- session_dir: %s\n", dir)
	}
	if ws != "" {
		fmt.Fprintf(&sb, "- workspace: %s\n", ws)
	}
	fmt.Fprintf(&sb, "- kind: %s\n", sessionKind(t.sessionKey))
	if loc := t.location(); loc != nil {
		fmt.Fprintf(&sb, "- timezone: %s\n", loc.String())
	}
	return strings.TrimRight(sb.String(), "\n")
}

// sessionKind names where a session's plain reply text goes, for the model.
func sessionKind(key string) string {
	switch {
	case strings.Contains(key, session.ThreadsSessionInfix) || strings.Contains(key, session.ForkSessionInfix):
		return "dispatched child (subagent or fork): your final reply text is your result; the session that dispatched you reads it when your turn ends"
	case isUserFacingKey(key):
		return "user-facing: your plain reply text reaches your human, except on heartbeat and compression turns"
	default:
		return "no human (e.g. a cron session): plain reply text reaches nobody; answer a peer that woke you with dispatch(to=caller:session)"
	}
}

// contextFilesField is the wake's context_files value. Note is set only when
// Unread is not empty.
type contextFilesField struct {
	Unread  []string `yaml:"unread,omitempty"`
	Changed []string `yaml:"changed,omitempty"`
	Note    string   `yaml:"note,omitempty"`
}

// withContextFiles adds the context_files field to a wake payload, listing
// the bound files the model does not hold in their current version. A wake
// with nothing stale is returned unchanged.
func withContextFiles(payload string, stale []ctxfiles.Entry) string {
	if len(stale) == 0 {
		return payload
	}
	mapping, body, ok := sysmsg.ParseFrontmatter(payload)
	if !ok {
		return payload
	}
	field := contextFilesField{}
	for _, e := range stale {
		if e.State == "changed" {
			field.Changed = append(field.Changed, e.Path)
		} else {
			field.Unread = append(field.Unread, e.Path)
		}
	}
	if len(field.Unread) > 0 {
		field.Note = promptWakeUnread.Text()
	}
	if err := sysmsg.AppendValue(mapping, "context_files", field); err != nil {
		logger.Warn("context_files: encode failed", "err", err)
		return payload
	}
	return sysmsg.BuildFrontmatter(mapping, body)
}

// contextFilesAnnotator returns buildMessageHistory's annotate step: it binds
// this turn's files against the history that will actually be sent, stores
// the set in *out for the turn's tools, and adds context_files to the wake.
func (t *Thread) contextFilesAnnotator(out **ctxfiles.Set) func([]provider.Message, string) string {
	return func(sent []provider.Message, wake string) string {
		*out = t.contextFileSet(sent)
		return withContextFiles(wake, (*out).Stale())
	}
}

// contextFileSet binds this turn's files and seeds the model's view of each
// from the history that will be sent.
func (t *Thread) contextFileSet(history []provider.Message) *ctxfiles.Set {
	viewsDir := ""
	if ws := t.cfg().Workspace; ws != "" {
		viewsDir = filepath.Join(ws, "system", "views")
	}
	set := ctxfiles.NewSet(t.boundContextFiles(), viewsDir)
	set.Seed(ApplyCompressed(provider.SanitizeMessages(history)))
	return set
}
