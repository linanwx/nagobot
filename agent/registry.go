package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/provider"
)

// AgentDef represents an agent template file under workspace/agents.
type AgentDef struct {
	Name        string   // Callable name used by dispatch(to=subagent|fork).agent
	Description string   // Short description shown in system prompt context
	Specialties []string // Agent specialty tags declared in frontmatter (e.g. ["chat"], ["cron","toolcall"]); model resolution tries them left-to-right
	// SourceSpecialties maps a wake source (e.g. "heartbeat") to specialty tags;
	// when the turn's wake source matches, these are tried before the agent rule
	// and the basic Specialties. nil when none declared.
	SourceSpecialties map[string][]string
	Provider          string // Provider name declared in frontmatter (optional, used for model-pinned agents)
	Path              string // Full path to the template file
	ContextWindowCap  int    // Parsed token cap; 0 = no cap
	TierLossyMode     string // "slide_window" | "stateless" | "" (disabled)
	TierLossyKeep     int    // slide_window: last N turns to retain (ignored for stateless)
	DisableTools      bool   // when true, the agent runs with no tools
	Hidden            bool   // when true, omitted from {{AGENTS}} prompt section
	ExternalBrief     string // frontmatter external_brief: guidance for an external executor
}

const agentsBuiltinDir = "agents-builtin"

// AgentRegistry loads agent templates from workspace/agents and workspace/agents-builtin.
type AgentRegistry struct {
	workspace    string
	agentsDirs   []string // scanned in order; later dirs override earlier on name conflict
	agents       map[string]*AgentDef
	lastSnapshot dirSnapshot // cached file modtimes for change detection
	mu           sync.RWMutex
}

// dirSnapshot records file modtimes for change detection.
type dirSnapshot struct {
	files map[string]int64 // path → modtime (UnixNano)
}

func takeDirSnapshot(dirs []string) dirSnapshot {
	snap := dirSnapshot{files: make(map[string]int64)}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if info, err := e.Info(); err == nil {
				snap.files[filepath.Join(dir, e.Name())] = info.ModTime().UnixNano()
			}
		}
	}
	return snap
}

func (s dirSnapshot) equals(other dirSnapshot) bool {
	if len(s.files) != len(other.files) {
		return false
	}
	for k, v := range s.files {
		if ov, ok := other.files[k]; !ok || v != ov {
			return false
		}
	}
	return true
}

// NewRegistry creates a registry and loads all templates.
// Scans agents/ (user) first, then agents-builtin/ (overrides stale user copies).
func NewRegistry(workspace string) *AgentRegistry {
	r := &AgentRegistry{
		workspace: workspace,
		agentsDirs: []string{
			filepath.Join(workspace, "agents"),         // user
			filepath.Join(workspace, agentsBuiltinDir), // builtin (overrides)
		},
		agents: make(map[string]*AgentDef),
	}
	r.load()
	return r
}

func (r *AgentRegistry) load() {
	snap := takeDirSnapshot(r.agentsDirs)
	r.mu.RLock()
	same := snap.equals(r.lastSnapshot)
	r.mu.RUnlock()
	if same {
		return
	}

	next := make(map[string]*AgentDef)
	for _, dir := range r.agentsDirs {
		loadAgentsFromDir(dir, next)
	}
	r.mu.Lock()
	r.agents = next
	r.lastSnapshot = snap
	r.mu.Unlock()
}

func loadAgentsFromDir(dir string, dest map[string]*AgentDef) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		logger.Debug("agents directory not found", "dir", dir)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		path := filepath.Join(dir, entry.Name())
		fileName := strings.TrimSuffix(entry.Name(), ".md")

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			logger.Warn("failed to read agent template", "path", path, "err", readErr)
			continue
		}

		meta, _, _, parseErr := ParseTemplate(string(raw))
		if parseErr != nil {
			logger.Warn("invalid agent template front matter", "path", path, "err", parseErr)
		}

		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = fileName
		}

		capTokens := ParseTokenAmount(meta.ContextWindowCap)
		if strings.TrimSpace(meta.ContextWindowCap) != "" && capTokens <= 0 {
			logger.Warn("invalid context_window_cap, ignoring", "path", path, "value", meta.ContextWindowCap)
		}

		tierLossyMode := strings.TrimSpace(meta.TierLossyMode)
		tierLossyKeep := meta.TierLossyKeep
		if tierLossyMode != "" {
			switch tierLossyMode {
			case "slide_window":
				if tierLossyKeep <= 0 {
					logger.Warn("tier_lossy_mode requires positive tier_lossy_keep, ignoring", "path", path, "mode", tierLossyMode, "keep", tierLossyKeep)
					tierLossyMode = ""
					tierLossyKeep = 0
				}
			case "stateless":
				// no keep required — every idle wipes history
				tierLossyKeep = 0
			default:
				logger.Warn("invalid tier_lossy_mode, ignoring", "path", path, "value", tierLossyMode)
				tierLossyMode = ""
				tierLossyKeep = 0
			}
		}

		var sourceSpecialties map[string][]string
		if len(meta.SourceSpecialties) > 0 {
			sourceSpecialties = make(map[string][]string, len(meta.SourceSpecialties))
			for src, list := range meta.SourceSpecialties {
				sourceSpecialties[src] = []string(list)
			}
		}

		dest[normalizeAgentName(name)] = &AgentDef{
			Name:              name,
			Description:       strings.TrimSpace(meta.Description),
			Specialties:       []string(meta.Specialties),
			SourceSpecialties: sourceSpecialties,
			Provider:          strings.TrimSpace(meta.Provider),
			Path:              path,
			ContextWindowCap:  capTokens,
			TierLossyMode:     tierLossyMode,
			TierLossyKeep:     tierLossyKeep,
			DisableTools:      meta.DisableTools,
			Hidden:            meta.Hidden,
		}
	}
}

// New creates an agent by name. Defaults to "soul" if name is empty.
// Reloads templates from disk before resolving. Returns an error if an
// explicit name is provided but not found in the registry.
func (r *AgentRegistry) New(name string) (*Agent, error) {
	explicit := strings.TrimSpace(name)
	if explicit == "" {
		explicit = "soul"
	}

	if r == nil {
		return newAgent(explicit, ""), nil
	}

	r.load()

	r.mu.RLock()
	_, found := r.agents[normalizeAgentName(explicit)]
	r.mu.RUnlock()

	if !found && strings.TrimSpace(name) != "" {
		return nil, fmt.Errorf("agent %q not found", explicit)
	}

	return newAgent(explicit, r.workspace), nil
}

// specialtyCapability maps a specialty tag to the media capability its agents
// exist for. Used to flag routing gaps: an agent whose specialty demands a
// capability the resolved model lacks is broken until a rule is configured.
var specialtyCapability = map[string]string{
	"image": "vision",
	"audio": "audio",
}

// agentRoute is the statically resolved model routing for one agent
// (agent rule → specialty rules left-to-right → default). It mirrors
// thread.resolvedModelConfig minus the per-turn session/source steps.
type agentRoute struct {
	Provider string
	Model    string
	Via      string // "agent rule" | "specialty <name>" | "default"
	Gap      string // non-empty: capability the resolved model lacks ("vision"/"audio")
}

// ruleProvider names an executor rule's target as "executor:<name>", so a
// listing never shows an empty provider.
func ruleProvider(r *config.ModelRule) string {
	if r.Executor != "" {
		return "executor:" + r.Executor
	}
	return r.Provider
}

func resolveAgentRoute(def *AgentDef, rules []config.ModelRule, defProvider, defModel string) agentRoute {
	route := agentRoute{Provider: defProvider, Model: defModel, Via: "default"}
	if rule := config.FindModelRule(rules, "agent", def.Name); rule != nil {
		route = agentRoute{Provider: ruleProvider(rule), Model: rule.ModelType, Via: "agent rule"}
	} else {
		for _, s := range def.Specialties {
			if rule := config.FindModelRule(rules, "specialty", s); rule != nil {
				route = agentRoute{Provider: ruleProvider(rule), Model: rule.ModelType, Via: "specialty " + s}
				break
			}
		}
	}
	for _, s := range def.Specialties {
		capability, ok := specialtyCapability[s]
		if !ok {
			continue
		}
		var met bool
		switch capability {
		case "vision":
			met = provider.SupportsVision(route.Provider, route.Model)
		case "audio":
			met = provider.SupportsAudio(route.Provider, route.Model)
		}
		if !met {
			route.Gap = capability
			break
		}
	}
	return route
}

// BuildPromptSection renders the callable agents with their statically
// resolved model routing, flagging capability gaps that need configuration.
func (r *AgentRegistry) BuildPromptSection() string {
	r.mu.RLock()
	defs := make([]*AgentDef, 0, len(r.agents))
	for _, def := range r.agents {
		if def.Hidden || strings.HasPrefix(strings.ToLower(def.Name), "fixed-to") {
			continue
		}
		defs = append(defs, def)
	}
	r.mu.RUnlock()

	var rules []config.ModelRule
	var defProvider, defModel string
	if cfg, err := config.Load(); err == nil {
		rules = cfg.Thread.Models
		defProvider = cfg.Thread.Provider
		defModel = cfg.Thread.ModelType
	}
	return buildAgentsPrompt(defs, rules, defProvider, defModel, r.workspace)
}

// buildAgentsPrompt is the pure renderer behind BuildPromptSection.
// Output must be deterministic (sorted agents, stable phrasing): this text
// lands in every system prompt and participates in prefix caching.
func buildAgentsPrompt(defs []*AgentDef, rules []config.ModelRule, defProvider, defModel, workspace string) string {
	if len(defs) == 0 {
		return ""
	}

	sort.Slice(defs, func(i, j int) bool {
		return strings.ToLower(defs[i].Name) < strings.ToLower(defs[j].Name)
	})

	cli := filepath.Join(workspace, "bin", "nagobot")

	var sb strings.Builder
	fmt.Fprintf(&sb, "Available agents (use with dispatch to=subagent|subagent_fork, agent=<name>). Each entry shows its model routing, resolved as agent rule → specialty rules → default (%s/%s):\n", defProvider, defModel)
	var gaps []*AgentDef
	gapRoutes := map[string]agentRoute{}
	for _, def := range defs {
		if def.Description != "" {
			fmt.Fprintf(&sb, "- %s: %s\n", def.Name, def.Description)
		} else {
			fmt.Fprintf(&sb, "- %s\n", def.Name)
		}
		route := resolveAgentRoute(def, rules, defProvider, defModel)
		if route.Via == "default" {
			if len(def.Specialties) > 0 {
				fmt.Fprintf(&sb, "  routing: default (no rule for specialty %s)\n", strings.Join(def.Specialties, "/"))
			} else {
				sb.WriteString("  routing: default\n")
			}
		} else {
			fmt.Fprintf(&sb, "  routing: %s/%s (via %s)\n", route.Provider, route.Model, route.Via)
		}
		if route.Gap != "" {
			fmt.Fprintf(&sb, "  ⚠ requires a %s-capable model; the resolved model has no %s support — this agent is BROKEN until configured\n", route.Gap, route.Gap)
			gaps = append(gaps, def)
			gapRoutes[def.Name] = route
		}
	}

	sb.WriteString("\n")
	if len(gaps) > 0 {
		sb.WriteString("Routing gaps needing configuration (surface this to the user when it blocks a request, e.g. an image or voice message arrives):\n")
		for _, def := range gaps {
			route := gapRoutes[def.Name]
			specialty := ""
			for _, s := range def.Specialties {
				if specialtyCapability[s] == route.Gap {
					specialty = s
					break
				}
			}
			fmt.Fprintf(&sb, "- %s: fix via exec: %s set-model --type %s --provider <provider> --model <%s-capable model>\n", def.Name, cli, specialty, route.Gap)
		}
	}
	fmt.Fprintf(&sb, "Routing is adjustable at runtime via exec: %s set-model --list (inspect) / set-model --type <specialty> --provider <p> --model <m> (upsert). Agents without capability requirements work fine on the default model.", cli)
	return strings.TrimSpace(sb.String())
}

// ClampContextWindow applies the agent's ContextWindowCap to base.
// Nil-safe; returns base unchanged when no cap is set or base is already smaller.
// A base of 0 (unknown) is replaced by the cap.
func (d *AgentDef) ClampContextWindow(base int) int {
	if d == nil || d.ContextWindowCap <= 0 {
		return base
	}
	if base == 0 || d.ContextWindowCap < base {
		return d.ContextWindowCap
	}
	return base
}

// Def returns the AgentDef for the given name, or nil if not found.
func (r *AgentRegistry) Def(name string) *AgentDef {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.agents[normalizeAgentName(name)]
}

func normalizeAgentName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
