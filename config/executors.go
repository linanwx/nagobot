package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// ExecutorNative is the built-in executor: the thread's own Runner driving a
// configured provider. It always exists and needs no config entry.
const ExecutorNative = "native"

// Executor drivers. A driver is the wire protocol nagobot speaks to the
// external program; the executor NAME is what dispatch and meta.json use.
const (
	DriverACP       = "acp"        // Agent Client Protocol over stdio (any ACP agent)
	DriverAgyCLI    = "agy-cli"    // `agy -p --output-format stream-json`, one process per turn
	DriverClaudeCLI = "claude-cli" // `claude -p --output-format stream-json`, one process per turn
	DriverCodexApp  = "codex-app"  // `codex app-server` JSON-RPC, one process per child
)

// ExecutorsConfig configures external agents that can run a subagent's turns
// in place of the native Runner. An external executor is the user's own
// membership-backed agent CLI. AllowedRoots can restrict it to the owner's own
// sessions; left empty, every session (group chats included) may use it.
type ExecutorsConfig struct {
	// Default is the executor a new subagent gets when dispatch names none.
	// Empty means native.
	Default string `json:"default,omitempty" yaml:"default,omitempty"`
	// Executors maps an executor name (antigravity, claude, codex, ...) to how
	// it is launched.
	Executors map[string]ExecutorSpec `json:"executors,omitempty" yaml:"executors,omitempty"`
	// AllowedRoots lists root session keys whose subagents may use an external
	// executor. A child key is matched by its root (the part before the first
	// :threads: / :fork:). Empty, or a "*" entry, means every session may use
	// one, group chats included: the owner's membership quota is then shared
	// with everyone who talks to the bot.
	AllowedRoots []string `json:"allowedRoots,omitempty" yaml:"allowedRoots,omitempty"`
	// AllowedDirs lists directories an external executor may be pointed at as
	// its working directory, and may write under. Empty means only the
	// per-session scratch directory.
	AllowedDirs []string `json:"allowedDirs,omitempty" yaml:"allowedDirs,omitempty"`
	// MaxConcurrent bounds external agent processes alive at once. Default 2.
	MaxConcurrent int `json:"maxConcurrent,omitempty" yaml:"maxConcurrent,omitempty"`
	// IdleTimeout closes an agent process that has had no turn for this long.
	// Go duration string, default 10m.
	IdleTimeout string `json:"idleTimeout,omitempty" yaml:"idleTimeout,omitempty"`
	// TurnTimeout cancels a turn that runs longer than this. Default 30m.
	TurnTimeout string `json:"turnTimeout,omitempty" yaml:"turnTimeout,omitempty"`
}

// ExecutorSpec describes one external executor.
type ExecutorSpec struct {
	Driver  string            `json:"driver" yaml:"driver"`
	Command string            `json:"command" yaml:"command"`
	Args    []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	// Model, when set, is selected on every new agent session (if the agent
	// supports model selection). A dispatch-level model overrides it.
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
}

const (
	defaultExecutorMaxConcurrent = 2
	defaultExecutorIdleTimeout   = 10 * time.Minute
	defaultExecutorTurnTimeout   = 30 * time.Minute
)

// Validate checks the executors block. Called from Load so a bad block fails
// the daemon at start rather than at the first dispatch.
func (e *ExecutorsConfig) Validate() error {
	if e == nil {
		return nil
	}
	for name, spec := range e.Executors {
		if name == "" || name == ExecutorNative {
			return fmt.Errorf("executors: %q is reserved", name)
		}
		if strings.ContainsAny(name, " \t:/") {
			return fmt.Errorf("executors: name %q must not contain spaces, ':' or '/'", name)
		}
		switch spec.Driver {
		case DriverACP, DriverAgyCLI, DriverClaudeCLI, DriverCodexApp:
		default:
			return fmt.Errorf("executors.%s: unknown driver %q (supported: %s, %s, %s, %s)", name, spec.Driver, DriverACP, DriverAgyCLI, DriverClaudeCLI, DriverCodexApp)
		}
		if strings.TrimSpace(spec.Command) == "" {
			return fmt.Errorf("executors.%s: command is required", name)
		}
	}
	if d := e.Default; d != "" && d != ExecutorNative {
		if _, ok := e.Executors[d]; !ok {
			return fmt.Errorf("executors.default: %q is not a configured executor", d)
		}
	}
	for _, s := range []struct{ k, v string }{{"idleTimeout", e.IdleTimeout}, {"turnTimeout", e.TurnTimeout}} {
		if s.v == "" {
			continue
		}
		if d, err := time.ParseDuration(s.v); err != nil || d <= 0 {
			return fmt.Errorf("executors.%s: %q is not a positive duration", s.k, s.v)
		}
	}
	for _, d := range e.AllowedDirs {
		if !filepath.IsAbs(d) {
			return fmt.Errorf("executors.allowedDirs: %q must be an absolute path", d)
		}
	}
	return nil
}

// Names returns the configured external executor names, sorted.
func (e *ExecutorsConfig) Names() []string {
	if e == nil {
		return nil
	}
	out := make([]string, 0, len(e.Executors))
	for n := range e.Executors {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Spec returns the spec for name.
func (e *ExecutorsConfig) Spec(name string) (ExecutorSpec, bool) {
	if e == nil {
		return ExecutorSpec{}, false
	}
	s, ok := e.Executors[name]
	return s, ok
}

// RootAllowed reports whether a session rooted at rootKey may use an external
// executor.
func (e *ExecutorsConfig) RootAllowed(rootKey string) bool {
	if e == nil {
		return false
	}
	return len(e.AllowedRoots) == 0 || slices.Contains(e.AllowedRoots, "*") || slices.Contains(e.AllowedRoots, rootKey)
}

// DirAllowed reports whether dir is inside one of AllowedDirs.
func (e *ExecutorsConfig) DirAllowed(dir string) bool {
	if e == nil {
		return false
	}
	dir = filepath.Clean(dir)
	for _, root := range e.AllowedDirs {
		root = filepath.Clean(root)
		if dir == root || strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// MaxConcurrentOrDefault returns MaxConcurrent or its default.
func (e *ExecutorsConfig) MaxConcurrentOrDefault() int {
	if e == nil || e.MaxConcurrent <= 0 {
		return defaultExecutorMaxConcurrent
	}
	return e.MaxConcurrent
}

// IdleTimeoutOrDefault returns IdleTimeout or its default.
func (e *ExecutorsConfig) IdleTimeoutOrDefault() time.Duration {
	if e != nil {
		if d, err := time.ParseDuration(e.IdleTimeout); err == nil && d > 0 {
			return d
		}
	}
	return defaultExecutorIdleTimeout
}

// TurnTimeoutOrDefault returns TurnTimeout or its default.
func (e *ExecutorsConfig) TurnTimeoutOrDefault() time.Duration {
	if e != nil {
		if d, err := time.ParseDuration(e.TurnTimeout); err == nil && d > 0 {
			return d
		}
	}
	return defaultExecutorTurnTimeout
}
