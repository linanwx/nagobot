// Package config handles configuration loading and saving.
package config

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	cronpkg "github.com/linanwx/nagobot/cron"
	"gopkg.in/yaml.v3"
)

const (
	configFileName = "config.yaml"
)

var configDirOverride string

// SetConfigDir overrides the config directory for the current process.
// Empty value clears the override.
func SetConfigDir(dir string) {
	configDirOverride = strings.TrimSpace(dir)
}

// Config is the root configuration structure.
type Config struct {
	Thread    ThreadConfig      `json:"thread" yaml:"thread"`
	Providers ProvidersConfig   `json:"providers" yaml:"providers"`
	Tools     ToolsConfig       `json:"tools,omitempty" yaml:"tools,omitempty"`
	Channels  *ChannelsConfig   `json:"channels" yaml:"channels"`
	Logging   LoggingConfig     `json:"logging,omitempty" yaml:"logging,omitempty"`
	Cron      []cronpkg.Job     `json:"cron,omitempty" yaml:"cron,omitempty"`
	SkillHub  SkillHubConfig    `json:"skillHub,omitempty" yaml:"skillHub,omitempty"`
	R2        *R2Config         `json:"r2,omitempty" yaml:"r2,omitempty"`               // Cloudflare R2 object storage for upload-html and other public file hosting
	Executors *ExecutorsConfig  `json:"executors,omitempty" yaml:"executors,omitempty"` // external agent executors (Antigravity, Claude Code, Codex) for subagents
	Env       map[string]string `json:"env,omitempty" yaml:"env,omitempty"`             // injected into os.Environ on Load; overrides existing env

	// Hot-reload support for sessionTimezones.
	sessionTimezonesMu       sync.Mutex        `yaml:"-" json:"-"`
	sessionTimezonesCache    map[string]string `yaml:"-" json:"-"`
	sessionTimezonesFileTime time.Time         `yaml:"-" json:"-"`
}

// SessionTimezone returns the IANA timezone for the given session key.
// It lazily reloads sessionTimezones from config.yaml when the file changes on disk.
// Falls back to the machine's local timezone if no per-session timezone is configured.
func (c *Config) SessionTimezone(key string) string {
	if c == nil {
		return localTimezone()
	}
	c.sessionTimezonesMu.Lock()
	defer c.sessionTimezonesMu.Unlock()

	path, err := ConfigPath()
	if err != nil {
		if c.Channels == nil {
			return localTimezone()
		}
		if tz := c.Channels.SessionTimezones[key]; tz != "" {
			return tz
		}
		return localTimezone()
	}

	info, err := os.Stat(path)
	if err != nil || info.ModTime().Equal(c.sessionTimezonesFileTime) {
		if tz := c.sessionTimezonesCache[key]; tz != "" {
			return tz
		}
		return localTimezone()
	}

	c.reloadSessionTimezones(path, info.ModTime())
	if tz := c.sessionTimezonesCache[key]; tz != "" {
		return tz
	}
	return localTimezone()
}

// localTimezone returns the machine's local IANA timezone name.
// Falls back to a UTC offset string if the IANA name is not available.
func localTimezone() string {
	zone := time.Now().Location().String()
	if zone != "Local" {
		return zone
	}
	// "Local" means Go couldn't determine the IANA name.
	// Read from /etc/localtime symlink (macOS/Linux) or fall back to UTC offset.
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		// e.g. /usr/share/zoneinfo/Europe/Lisbon → Europe/Lisbon
		const prefix = "zoneinfo/"
		if i := strings.LastIndex(target, prefix); i >= 0 {
			return target[i+len(prefix):]
		}
	}
	_, offset := time.Now().Zone()
	h := offset / 3600
	m := (offset % 3600) / 60
	if m < 0 {
		m = -m
	}
	return fmt.Sprintf("UTC%+03d:%02d", h, m)
}

// reloadSessionTimezones reads only the channels.sessionTimezones section from config.yaml.
func (c *Config) reloadSessionTimezones(path string, modTime time.Time) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var raw struct {
		Channels struct {
			SessionTimezones map[string]string `yaml:"sessionTimezones"`
		} `yaml:"channels"`
	}
	if yaml.Unmarshal(data, &raw) == nil {
		c.sessionTimezonesCache = raw.Channels.SessionTimezones
	}
	c.sessionTimezonesFileTime = modTime
}

// SkillHubConfig contains skill hub configuration.
type SkillHubConfig struct {
	URL string `json:"url,omitempty" yaml:"url,omitempty"` // defaults to https://clawhub.ai
}

// ThreadConfig contains thread runtime defaults.
type ThreadConfig struct {
	Provider            string             `json:"provider" yaml:"provider"` // openrouter, deepseek, moonshot-cn, moonshot-global, xai
	ModelType           string             `json:"modelType" yaml:"modelType"`
	ModelName           string             `json:"modelName,omitempty" yaml:"modelName,omitempty"`                     // optional, defaults to modelType
	Workspace           string             `json:"workspace,omitempty" yaml:"workspace,omitempty"`                     // defaults to ~/.nagobot/workspace
	MaxTokens           int                `json:"maxTokens,omitempty" yaml:"maxTokens,omitempty"`                     // defaults to 16384
	Temperature         float64            `json:"temperature,omitempty" yaml:"temperature,omitempty"`                 // defaults to 1.0
	ContextWindowTokens int                `json:"contextWindowTokens,omitempty" yaml:"contextWindowTokens,omitempty"` // defaults to 300000
	Compression         *CompressionConfig `json:"compression,omitempty" yaml:"compression,omitempty"`                 // Tier 2 / Tier 3 trigger percents
	// InjectedContext restores the old layout: identity, memory and knowledge
	// injected into the system prompt instead of bound files the agent reads.
	InjectedContext bool           `json:"injectedContext,omitempty" yaml:"injectedContext,omitempty"`
	Models          []ModelRule    `json:"models,omitempty" yaml:"models,omitempty"`   // typed model-routing rules (session/agent/specialty → provider/model)
	Preview         *PreviewConfig `json:"preview,omitempty" yaml:"preview,omitempty"` // override preview provider/model
}

// CompressionConfig sets where the compression tiers fire, as a percent of the
// effective context window. Zero means "use the default". Every cache miss
// re-bills the whole history, so these are a cost dial: lower fires earlier and
// keeps sessions shorter.
type CompressionConfig struct {
	Tier2Percent int `json:"tier2Percent,omitempty" yaml:"tier2Percent,omitempty"` // idle AI compression; defaults to 50
	Tier3Percent int `json:"tier3Percent,omitempty" yaml:"tier3Percent,omitempty"` // turn-end compression; defaults to 75
}

// PreviewConfig overrides the default preview priority chain.
// Format: "provider/model" (e.g. "openrouter/google/gemini-3.5-flash-lite").
type PreviewConfig struct {
	Image string `json:"image,omitempty" yaml:"image,omitempty"` // override image preview
	Audio string `json:"audio,omitempty" yaml:"audio,omitempty"` // override audio preview
}

// ModelConfig is a resolved provider+model pair (the value model resolution
// returns and the provider factory consumes).
type ModelConfig struct {
	Provider  string `json:"provider" yaml:"provider"`
	ModelType string `json:"modelType" yaml:"modelType"`
	// Executor, instead of Provider, routes a dispatched subagent/fork of the
	// matching agent or specialty to an external executor (executors.executors
	// key); ModelType is then the agent's own model id (optional). Only agent
	// and specialty rules may carry it. It is not skipped by native
	// resolution: a session that would run the agent natively (a main
	// session) fails its turn instead of falling back to another rule.
	Executor string `json:"executor,omitempty" yaml:"executor,omitempty"`
}

// Label renders the rule's target for listings: "provider / model", or
// "executor:<name> / model" for an executor rule.
func (r ModelRule) Label() string {
	if r.Executor != "" {
		m := r.ModelType
		if m == "" {
			m = "(agent default)"
		}
		return "executor:" + r.Executor + " / " + m
	}
	return r.Provider + " / " + r.ModelType
}

// ModelRule is one entry in the typed model-routing list. Type selects how Name
// is matched during resolution; the highest-priority matching rule's
// provider/model wins. Resolution precedence is by type: session > agent >
// specialty (see config/models.go and thread.resolvedModelConfig).
type ModelRule struct {
	Type      string `json:"type" yaml:"type"` // "session" | "agent" | "specialty"
	Name      string `json:"name" yaml:"name"` // session key | agent name | specialty name
	Provider  string `json:"provider" yaml:"provider"`
	ModelType string `json:"modelType" yaml:"modelType"`
	// Executor, instead of Provider, routes a dispatched subagent/fork of the
	// matching agent or specialty to an external executor (executors.executors
	// key); ModelType is then the agent's own model id (optional). Only agent
	// and specialty rules may carry it. Native model resolution ignores such a
	// rule, so the same agent run as a main session keeps cascading.
	Executor string `json:"executor,omitempty" yaml:"executor,omitempty"`
}

// Rule type constants for ModelRule.Type.
const (
	ModelRuleSession   = "session"
	ModelRuleAgent     = "agent"
	ModelRuleSpecialty = "specialty"
)

// ProvidersConfig contains provider API configurations.
type ProvidersConfig struct {
	OpenRouter     *ProviderConfig   `json:"openrouter,omitempty" yaml:"openrouter,omitempty"`
	OpenCodeGo     *ProviderConfig   `json:"opencodeGo,omitempty" yaml:"opencodeGo,omitempty"`
	DeepSeek       *ProviderConfig   `json:"deepseek,omitempty" yaml:"deepseek,omitempty"`
	MoonshotCN     *ProviderConfig   `json:"moonshotCN,omitempty" yaml:"moonshotCN,omitempty"`
	MoonshotGlobal *ProviderConfig   `json:"moonshotGlobal,omitempty" yaml:"moonshotGlobal,omitempty"`
	ZhipuCN        *ProviderConfig   `json:"zhipuCN,omitempty" yaml:"zhipuCN,omitempty"`
	ZhipuGlobal    *ProviderConfig   `json:"zhipuGlobal,omitempty" yaml:"zhipuGlobal,omitempty"`
	OpenAI         *ProviderConfig   `json:"openai,omitempty" yaml:"openai,omitempty"`
	Qwen           *ProviderConfig   `json:"qwen,omitempty" yaml:"qwen,omitempty"` // image generation only
	OpenAIOAuth    *OAuthTokenConfig `json:"openaiOAuth,omitempty" yaml:"openaiOAuth,omitempty"`
}

// OAuthTokenConfig stores an OAuth token with optional refresh capability.
type OAuthTokenConfig struct {
	AccessToken  string `json:"accessToken" yaml:"accessToken"`
	RefreshToken string `json:"refreshToken,omitempty" yaml:"refreshToken,omitempty"`
	ExpiresAt    int64  `json:"expiresAt,omitempty" yaml:"expiresAt,omitempty"` // unix timestamp, 0 = no expiry
	TokenType    string `json:"tokenType,omitempty" yaml:"tokenType,omitempty"` // "bearer"
	// ClientID is the client id OpenAI issued to this install on its first
	// "Sign in with ChatGPT" (an oaiapp_… value returned in the callback).
	// Every refresh must present it; a token without one predates that flow
	// and cannot be refreshed, so it counts as not logged in.
	ClientID string `json:"clientId,omitempty" yaml:"clientId,omitempty"`
	// DeviceID is the stable per-install UUID sent as ext_agent_host_id, so a
	// re-login is recognised as the same agent host rather than a new one.
	DeviceID string `json:"deviceId,omitempty" yaml:"deviceId,omitempty"`
}

// ProviderConfig contains API credentials for a provider.
type ProviderConfig struct {
	APIKey  string `json:"apiKey" yaml:"apiKey"`
	APIBase string `json:"apiBase,omitempty" yaml:"apiBase,omitempty"` // optional custom base URL
}

// R2Config holds Cloudflare R2 object storage credentials. The endpoint is
// derived from AccountID; PublicBaseURL is the bucket's public origin (the
// auto-generated pub-<hash>.r2.dev or a connected custom domain).
type R2Config struct {
	AccountID       string `json:"accountId" yaml:"accountId"`
	AccessKeyID     string `json:"accessKeyId" yaml:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey" yaml:"secretAccessKey"`
	Bucket          string `json:"bucket" yaml:"bucket"`
	PublicBaseURL   string `json:"publicBaseURL" yaml:"publicBaseURL"`
}

// GetProviderConfig returns the provider config for a given name, or nil if not found.
func (p *ProvidersConfig) GetProviderConfig(name string) *ProviderConfig {
	switch name {
	case "openai", "openai-oauth":
		return p.OpenAI
	case "openrouter":
		return p.OpenRouter
	case "opencode-go":
		return p.OpenCodeGo
	case "deepseek":
		return p.DeepSeek
	case "moonshot-cn":
		return p.MoonshotCN
	case "moonshot-global":
		return p.MoonshotGlobal
	case "zhipu-cn":
		return p.ZhipuCN
	case "zhipu-global":
		return p.ZhipuGlobal
	case "qwen":
		return p.Qwen
	}
	return nil
}

// ToolsConfig contains tool-related configuration.
type ToolsConfig struct {
	Web  WebToolsConfig  `json:"web,omitempty" yaml:"web,omitempty"`
	Exec ExecToolsConfig `json:"exec,omitempty" yaml:"exec,omitempty"`
}

// LoggingConfig contains logging configuration.
type LoggingConfig struct {
	Enabled *bool  `json:"enabled,omitempty" yaml:"enabled,omitempty"`
	Level   string `json:"level,omitempty" yaml:"level,omitempty"`   // debug, info, warn, error
	Stdout  bool   `json:"stdout,omitempty" yaml:"stdout,omitempty"` // log to stdout
	File    string `json:"file,omitempty" yaml:"file,omitempty"`     // log file path

	// Tracing writes one span per pipeline stage to {workspace}/metrics/traces.jsonl.
	// Defaults to ON: spans carry no message content (see package obs) and the
	// file runs a few MB over its 7-day retention, so there is no cost that
	// would justify making an operator opt in. The flag is a kill switch.
	Tracing *bool `json:"tracing,omitempty" yaml:"tracing,omitempty"`
}

// TracingEnabled reports whether span recording is on. Absent means on.
func (c *Config) TracingEnabled() bool {
	if c == nil || c.Logging.Tracing == nil {
		return true
	}
	return *c.Logging.Tracing
}

// WebToolsConfig contains web tool configuration.
type WebToolsConfig struct {
	Search SearchConfig `json:"search,omitempty" yaml:"search,omitempty"`
	Fetch  FetchConfig  `json:"fetch,omitempty" yaml:"fetch,omitempty"`
}

// FetchConfig contains web fetch configuration.
type FetchConfig struct {
	JinaKey string `json:"jinaKey,omitempty" yaml:"jinaKey,omitempty"`
}

// SearchConfig contains web search configuration.
type SearchConfig struct {
	Keys       map[string]string `json:"keys,omitempty" yaml:"keys,omitempty"` // provider_name -> API key
	MaxResults int               `json:"maxResults,omitempty" yaml:"maxResults,omitempty"`
}

// ExecToolsConfig contains exec tool configuration.
type ExecToolsConfig struct {
	Timeout             int  `json:"timeout,omitempty" yaml:"timeout,omitempty"`                         // seconds
	RestrictToWorkspace bool `json:"restrictToWorkspace,omitempty" yaml:"restrictToWorkspace,omitempty"` // restrict to workspace
}

// ChannelsConfig contains channel configurations.
type ChannelsConfig struct {
	SessionTimezones map[string]string      `json:"sessionTimezones,omitempty" yaml:"sessionTimezones,omitempty"` // sessionKey → IANA timezone (e.g. "Asia/Shanghai")
	Telegram         *TelegramChannelConfig `json:"telegram" yaml:"telegram"`
	Feishu           *FeishuChannelConfig   `json:"feishu,omitempty" yaml:"feishu,omitempty"`
	Discord          *DiscordChannelConfig  `json:"discord,omitempty" yaml:"discord,omitempty"`
	Web              *WebChannelConfig      `json:"web,omitempty" yaml:"web,omitempty"`
	WeCom            *WeComChannelConfig    `json:"wecom,omitempty" yaml:"wecom,omitempty"`
}

// TelegramChannelConfig contains Telegram bot configuration.
type TelegramChannelConfig struct {
	Token      string  `json:"token" yaml:"token"`           // Bot token from BotFather
	AllowedIDs []int64 `json:"allowedIds" yaml:"allowedIds"` // Allowed user/chat IDs
}

// FeishuChannelConfig contains Feishu (Lark) bot configuration.
// Uses WebSocket long connection (no public URL needed).
type FeishuChannelConfig struct {
	AppID          string   `json:"appId" yaml:"appId"`
	AppSecret      string   `json:"appSecret" yaml:"appSecret"`
	AdminOpenID    string   `json:"adminOpenId,omitempty" yaml:"adminOpenId,omitempty"`
	AllowedOpenIDs []string `json:"allowedOpenIds,omitempty" yaml:"allowedOpenIds,omitempty"` // empty = allow all
}

// DiscordChannelConfig contains Discord bot configuration.
type DiscordChannelConfig struct {
	Token           string   `json:"token" yaml:"token"`
	AllowedGuildIDs []string `json:"allowedGuildIds,omitempty" yaml:"allowedGuildIds,omitempty"`
	AllowedUserIDs  []string `json:"allowedUserIds,omitempty" yaml:"allowedUserIds,omitempty"`
}

// WebChannelConfig contains Web chat configuration.
type WebChannelConfig struct {
	Addr string         `json:"addr,omitempty" yaml:"addr,omitempty"` // default: 127.0.0.1:18080
	Auth *WebAuthConfig `json:"auth,omitempty" yaml:"auth,omitempty"`
}

// WebAuthConfig controls web login. Auth is ON by default: browsers must
// bootstrap via a one-time login link (`nagobot login-link`) and then hold a
// passkey. There is no implicit exemption, loopback included — local
// tooling that needs unauthenticated API access opts in via ExemptCIDRs.
type WebAuthConfig struct {
	Disabled bool `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	// RPID is the WebAuthn relying-party ID (a registrable domain, not an
	// IP). Defaults to "localhost". Passkeys are bound to this domain —
	// changing it strands existing credentials.
	RPID string `json:"rpId,omitempty" yaml:"rpId,omitempty"`
	// Origins are the exact browser origins allowed in WebAuthn ceremonies,
	// e.g. ["https://bot.example.ts.net"]. Defaults to localhost variants
	// derived from Addr.
	Origins []string `json:"origins,omitempty" yaml:"origins,omitempty"`
	// ExemptCIDRs skip auth by source IP (RemoteAddr only, proxy headers are
	// never trusted). Empty by default — add "127.0.0.0/8" to exempt local
	// curl/tooling if a deployment wants that.
	ExemptCIDRs []string `json:"exemptCidrs,omitempty" yaml:"exemptCidrs,omitempty"`
	// PublicURL is the externally reachable base URL used when printing
	// login links, e.g. "https://bot.example.ts.net". Defaults to
	// http://localhost:{port}.
	PublicURL string `json:"publicUrl,omitempty" yaml:"publicUrl,omitempty"`
}

// WeComChannelConfig contains WeCom (WeChat Work) AI Bot configuration.
// Uses WebSocket long connection (no public URL needed).
type WeComChannelConfig struct {
	BotID          string   `json:"botId" yaml:"botId"`
	Secret         string   `json:"secret" yaml:"secret"`
	AllowedUserIDs []string `json:"allowedUserIds,omitempty" yaml:"allowedUserIds,omitempty"` // empty = allow all
}
