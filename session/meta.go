package session

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxTokenRatioSamples bounds the per-(provider, model) ratio history.
const MaxTokenRatioSamples = 10

const metaFileName = "meta.json"

// AudioPreviewSessionSuffix is the session key suffix for audio-preview sibling
// sessions (upfront transcription of incoming voice messages).
const AudioPreviewSessionSuffix = ":audiopreview"

// ImagePreviewSessionSuffix is the session key suffix for image-preview sibling
// sessions (upfront description of incoming images).
const ImagePreviewSessionSuffix = ":imagepreview"

// ProgressSummarySessionSuffix is the session key suffix for progress-summary
// sibling sessions (summarizing a running turn's tool activity into a note).
const ProgressSummarySessionSuffix = ":progresssummary"

// QuoteSessionSuffix is the session key suffix for quote sibling sessions
// (condensing a message into a one-line markdown quote for the composer).
const QuoteSessionSuffix = ":quote"

// PinSessionSuffix is the session key suffix for pin sibling sessions
// (filing a pinned message into the parent session's pins/ directory).
const PinSessionSuffix = ":pin"

// IsInternalSiblingSession reports whether the key is an internal helper sibling
// session (media-preview / progress-summary / quote / pin). These run
// auxiliary agents on behalf of a parent session and carry no standalone
// conversation, so they must be excluded from session-summary and other "real
// session" enumerations.
func IsInternalSiblingSession(key string) bool {
	return strings.HasSuffix(key, AudioPreviewSessionSuffix) ||
		strings.HasSuffix(key, ImagePreviewSessionSuffix) ||
		strings.HasSuffix(key, ProgressSummarySessionSuffix) ||
		strings.HasSuffix(key, QuoteSessionSuffix) ||
		strings.HasSuffix(key, PinSessionSuffix)
}

// ForkSessionInfix is the infix used in fork session keys: {parent}:fork:{purpose}.
const ForkSessionInfix = ":fork:"

// ThreadsSessionInfix is the infix used in subagent child session keys:
// {parent}:threads:{taskID}.
const ThreadsSessionInfix = ":threads:"

// ImmediateParentKey returns the session that dispatched a child session, i.e.
// the key with its LAST child infix (:threads: or :fork:) and task ID removed,
// plus whether key is a child at all. A task ID cannot contain ':' (dispatch
// validates it against [a-z0-9_-]+), so the last infix is always the one that
// introduced this child: cli:threads:a:fork:b resolves to cli:threads:a, the
// session that forked it, not to the root.
func ImmediateParentKey(key string) (string, bool) {
	idx := max(strings.LastIndex(key, ThreadsSessionInfix), strings.LastIndex(key, ForkSessionInfix))
	if idx <= 0 {
		return "", false
	}
	return key[:idx], true
}

// Meta holds per-session metadata persisted to {sessionDir}/meta.json.
type Meta struct {
	Agent     string         `json:"agent,omitempty"`      // Explicitly assigned agent name.
	DiscordDM *DiscordDMMeta `json:"discord_dm,omitempty"` // Discord DM routing.

	// ClientTimezone is the IANA timezone last reported by an external client
	// that can observe the human's device (currently only the web UI, which
	// reads Intl.DateTimeFormat().resolvedOptions().timeZone). It takes priority
	// over the server-side channels.sessionTimezones config when rendering wake
	// frontmatter times, so a phone in Asia/Shanghai talking to a server in
	// Europe/Lisbon sees times in its own zone. Only the timezone is trusted —
	// the timestamp value itself always stays the authoritative server clock.
	ClientTimezone string `json:"clientTimezone,omitempty"`

	// TokenEstimateRatios records the last MaxTokenRatioSamples observations of
	// (real total tokens) / (estimated total tokens) per "provider/model" key.
	// Used for calibrating estimation accuracy and (eventually) compression
	// trigger correction.
	TokenEstimateRatios map[string][]TokenRatioSample `json:"tokenEstimateRatios,omitempty"`

	// Executor binds the session to the external agent that runs its turns
	// (e.g. "antigravity"). Empty means native. Set once, at the dispatch that
	// creates the session, and never changed: an external agent's session
	// cannot be handed to another agent or back to the native runner.
	Executor string `json:"executor,omitempty"`
	// ExecutorCwd is the working directory the external agent runs in.
	ExecutorCwd string `json:"executorCwd,omitempty"`
	// ExecutorModel is the agent-side model id chosen at dispatch, if any.
	ExecutorModel string `json:"executorModel,omitempty"`
	// ExecutorSessionID is the agent-side session id, resumed on the next
	// process start so the agent keeps its own conversation context.
	ExecutorSessionID string `json:"executorSessionId,omitempty"`
	// OverrideProvider / OverrideModel are the native model a dispatch pinned
	// for this child (params.provider + params.model). The last pair given is
	// kept, and a later wake that names none runs on it.
	OverrideProvider string `json:"overrideProvider,omitempty"`
	OverrideModel    string `json:"overrideModel,omitempty"`

	// CronReportTo is the session notified when a turn of this independent-mode
	// cron session ends (the job's wake_session). Written on every fire. It is
	// kept here because a one-time job leaves the scheduler as soon as it fires,
	// before its turn has ended.
	CronReportTo string `json:"cronReportTo,omitempty"`
}

// TokenRatioSample is one observation of estimation accuracy for a given
// provider/model: the ratio of real tokens to our estimated tokens.
type TokenRatioSample struct {
	Ratio     float64   `json:"ratio"`
	CreatedAt time.Time `json:"created_at"`
}

// DiscordDMMeta holds Discord DM routing metadata.
type DiscordDMMeta struct {
	ReplyTo string `json:"reply_to"`
	UserID  string `json:"user_id,omitempty"`
}

// ReadMeta loads meta.json from the session directory.
// Returns zero Meta if the file doesn't exist or is unreadable.
func ReadMeta(sessionDir string) Meta {
	if sessionDir == "" {
		return Meta{}
	}
	data, err := os.ReadFile(filepath.Join(sessionDir, metaFileName))
	if err != nil {
		return Meta{}
	}
	var m Meta
	_ = json.Unmarshal(data, &m)
	return m
}

// WriteMeta atomically writes meta.json to the session directory.
func WriteMeta(sessionDir string, m Meta) {
	if sessionDir == "" {
		return
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(sessionDir, 0755)
	_ = os.WriteFile(filepath.Join(sessionDir, metaFileName), raw, 0644)
}

// UpdateMeta reads, applies fn, and writes back meta.json.
// Safe for concurrent use via a package-level lock.
func UpdateMeta(sessionDir string, fn func(*Meta)) {
	metaMu.Lock()
	defer metaMu.Unlock()

	m := ReadMeta(sessionDir)
	fn(&m)
	WriteMeta(sessionDir, m)
}

// MetaAgent is a convenience to read just the agent field.
func MetaAgent(sessionDir string) string {
	return strings.TrimSpace(ReadMeta(sessionDir).Agent)
}

// AppendTokenRatioSample appends a ratio observation for the given
// provider+model bucket and trims the bucket to MaxTokenRatioSamples (FIFO).
// Skips silently when sessionDir/provider/model is empty or ratio is non-finite.
func AppendTokenRatioSample(sessionDir, providerName, modelName string, ratio float64) {
	if sessionDir == "" || providerName == "" || modelName == "" {
		return
	}
	if ratio <= 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return
	}
	key := providerName + "/" + modelName
	UpdateMeta(sessionDir, func(m *Meta) {
		if m.TokenEstimateRatios == nil {
			m.TokenEstimateRatios = map[string][]TokenRatioSample{}
		}
		samples := append(m.TokenEstimateRatios[key], TokenRatioSample{
			Ratio:     ratio,
			CreatedAt: time.Now(),
		})
		if len(samples) > MaxTokenRatioSamples {
			samples = samples[len(samples)-MaxTokenRatioSamples:]
		}
		m.TokenEstimateRatios[key] = samples
	})
}

var metaMu sync.Mutex
