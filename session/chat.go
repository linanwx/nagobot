package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const chatFileName = "chat.jsonl"

// Roles recognized by chat.jsonl. The file is a clean user/assistant log used
// by lightweight helper agents (e.g. pre-think) and intentionally excludes
// tool calls, reasoning, and YAML wake frontmatter.
const (
	ChatRoleUser      = "user"
	ChatRoleAssistant = "assistant"
)

// ChatEntry is one line in chat.jsonl.
// Sender is the structured attribution for the entry: for user entries the
// human speaker's display name (e.g. a group-chat username, also present as a
// "[Name]: " content prefix for the LLM); for assistant entries the origin
// that drove a bot-initiated message (a caller session key like
// "cron:lisbon-weekend-sunny-check", or a wake source like "cron"). Empty for
// plain replies and for entries written before the field existed.
type ChatEntry struct {
	Role    string    `json:"role"`
	Sender  string    `json:"sender,omitempty"`
	Content string    `json:"content"`
	Ts      time.Time `json:"ts"`
}

// chatMutexes lazily-creates a per-sessionDir mutex so writes to the same
// chat.jsonl are serialized while writes to different sessions stay parallel.
// Without this, large entries (>PIPE_BUF) under POSIX O_APPEND could interleave.
var chatMutexes sync.Map

func chatMutexFor(dir string) *sync.Mutex {
	if m, ok := chatMutexes.Load(dir); ok {
		return m.(*sync.Mutex)
	}
	m, _ := chatMutexes.LoadOrStore(dir, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// AppendChat appends a single entry to {sessionDir}/chat.jsonl. Empty content
// is skipped. sender may be empty (see ChatEntry.Sender). Callers should pass
// a non-zero ts; errors are returned for logging — chat-log failures must not
// fail the main flow.
func AppendChat(sessionDir, role, sender, content string, ts time.Time) error {
	if sessionDir == "" {
		return fmt.Errorf("chat: empty sessionDir")
	}
	if strings.TrimSpace(content) == "" {
		return nil
	}

	data, err := json.Marshal(ChatEntry{Role: role, Sender: sender, Content: content, Ts: ts})
	if err != nil {
		return fmt.Errorf("chat: marshal entry: %w", err)
	}

	mu := chatMutexFor(sessionDir)
	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(sessionDir, 0755); err != nil {
		return fmt.Errorf("chat: mkdir %s: %w", sessionDir, err)
	}
	path := filepath.Join(sessionDir, chatFileName)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("chat: open %s: %w", path, err)
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("chat: write %s: %w", path, err)
	}
	return nil
}

// ReadChatEntries returns up to limit most-recent parsed chat.jsonl entries
// from sessionDir, oldest first (limit <= 0 means all). Returns os.ErrNotExist
// (wrapped) when the session has no chat.jsonl, so callers can distinguish
// "no user-facing chat log" from an empty one. Malformed lines are skipped.
func ReadChatEntries(sessionDir string, limit int) ([]ChatEntry, error) {
	if sessionDir == "" {
		return nil, fmt.Errorf("chat: empty sessionDir")
	}
	path := filepath.Join(sessionDir, chatFileName)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var entries []ChatEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e ChatEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		entries = append(entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("chat: scan %s: %w", path, err)
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// Per-entry preview keeps the head AND tail of the content: the opening shows
// what the message is about, the closing keeps the conclusion/action — which a
// head-only truncation dropped for assistant messages (the part pre-think most
// needs to read intent).
const (
	chatPreviewHead = 200
	chatPreviewTail = 200
)

// formatChatTime renders an entry timestamp relative to now, in loc, as one of:
//
//	"Today 23:29"
//	"Yesterday 11:30"
//	"2029-12-21 18:32"   (any other day, including future)
//
// Returns "" for a zero timestamp (legacy entries written before ts existed),
// so the caller can omit the prefix. loc nil falls back to the system local tz.
func formatChatTime(ts, now time.Time, loc *time.Location) string {
	if ts.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	t := ts.In(loc)
	n := now.In(loc)
	startOfDay := func(x time.Time) time.Time {
		return time.Date(x.Year(), x.Month(), x.Day(), 0, 0, 0, 0, loc)
	}
	days := int(startOfDay(n).Sub(startOfDay(t)).Hours() / 24)
	switch days {
	case 0:
		return "Today " + t.Format("15:04")
	case 1:
		return "Yesterday " + t.Format("15:04")
	default:
		return t.Format("2006-01-02 15:04")
	}
}

// ReadRecentChat returns up to n most-recent chat.jsonl entries from sessionDir,
// each rendered as "[<time>] role: content" on a single line — newlines collapsed
// to spaces, content previewed as head + tail (first chatPreviewHead and last
// chatPreviewTail runes, middle elided with " [...] "). The time prefix is
// relative ("Today HH:MM" / "Yesterday HH:MM" / "YYYY-MM-DD HH:MM" in loc) so a
// reader (e.g. pre-think) can weigh recency. Returns "" if the file is missing or
// empty. Output is chronological (oldest of the N first).
func ReadRecentChat(sessionDir string, n int, loc *time.Location) string {
	if sessionDir == "" || n <= 0 {
		return ""
	}
	now := time.Now()
	path := filepath.Join(sessionDir, chatFileName)
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	truncated := false
	if len(lines) > n {
		lines = lines[len(lines)-n:]
		truncated = true
	}

	var b strings.Builder
	// When older entries were dropped, tell the reader so it doesn't mistake
	// the preview for the entire conversation.
	if truncated {
		b.WriteString("[... earlier conversation history has been collapsed; only the most recent messages are shown below ...]")
	}
	for _, line := range lines {
		var e ChatEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		content := collapseSpaces(e.Content)
		content = headTailRunes(content, chatPreviewHead, chatPreviewTail)
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		if ts := formatChatTime(e.Ts, now, loc); ts != "" {
			b.WriteByte('[')
			b.WriteString(ts)
			b.WriteString("] ")
		}
		b.WriteString(e.Role)
		b.WriteString(": ")
		b.WriteString(content)
	}
	return b.String()
}

// collapseSpaces replaces any run of whitespace (including newlines) with a
// single space.
func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			prevSpace = true
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	out := b.String()
	return strings.TrimRight(out, " ")
}

// headTailRunes keeps the first head and last tail runes, eliding the middle
// with " [...] " when the content is longer than head+tail runes. Content that
// already fits is returned unchanged (no marker inserted).
func headTailRunes(s string, head, tail int) string {
	if head < 0 || tail < 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= head+tail {
		return s
	}
	return string(runes[:head]) + " [...] " + string(runes[len(runes)-tail:])
}

// ReadRecentChatSince returns chat.jsonl entries from sessionDir whose timestamp
// is within `since` of now, capped to the last `n` such entries, each rendered as
// "[YYYY-MM-DD HH:MM] role (sender): content" on a single line — newlines
// collapsed to spaces, content truncated to maxRunes runes (maxRunes <= 0 means
// no cap). Entries with no timestamp are skipped (recency cannot be confirmed).
// Returns "" if the file is missing or nothing is recent enough. loc nil falls
// back to the system local tz. Output is chronological (oldest first).
//
// The sender is rendered because this feeds the people-knowledge updater, whose
// entire job is per-person attribution. Only group chats carry the speaker
// inline in the content (preprocessMessage's "[Name]: " prefix, gated on
// chat_type); on web, CLI and DMs the structured Sender field is the ONLY
// attribution there is, and dropping it turned every one of those entries into
// an anonymous "user:" line. Entries written before the field existed, and
// ordinary bot replies, have no sender and render as a bare role.
//
// Note the sibling renderer ReadRecentChat deliberately does NOT do this: it
// feeds pre-think, whose destructive-classifier margins were swept against real
// messages in that exact format, so changing what it emits changes what gets
// embedded.
func ReadRecentChatSince(sessionDir string, n int, since time.Duration, maxRunes int, loc *time.Location) string {
	if sessionDir == "" || since <= 0 {
		return ""
	}
	cutoff := time.Now().Add(-since)
	return renderChatEntries(sessionDir, n, maxRunes, loc, func(ts time.Time) bool {
		return !ts.Before(cutoff)
	})
}

// ReadChatBetween renders, in the same format as ReadRecentChatSince, every
// chat.jsonl entry with after < ts <= until, uncapped. It backs the cursor mode
// of `recent-chat`: consecutive windows that share a boundary cover each entry
// exactly once.
func ReadChatBetween(sessionDir string, after, until time.Time, maxRunes int, loc *time.Location) string {
	if sessionDir == "" {
		return ""
	}
	return renderChatEntries(sessionDir, 0, maxRunes, loc, func(ts time.Time) bool {
		return ts.After(after) && !ts.After(until)
	})
}

func renderChatEntries(sessionDir string, n int, maxRunes int, loc *time.Location, keep func(time.Time) bool) string {
	if loc == nil {
		loc = time.Local
	}
	path := filepath.Join(sessionDir, chatFileName)
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	var entries []ChatEntry
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e ChatEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Ts.IsZero() || !keep(e.Ts) {
			continue
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return ""
	}
	if n > 0 && len(entries) > n {
		entries = entries[len(entries)-n:]
	}

	var b strings.Builder
	for _, e := range entries {
		content := collapseSpaces(e.Content)
		if maxRunes > 0 {
			if r := []rune(content); len(r) > maxRunes {
				content = string(r[:maxRunes])
			}
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteByte('[')
		b.WriteString(e.Ts.In(loc).Format("2006-01-02 15:04"))
		b.WriteString("] ")
		b.WriteString(e.Role)
		if sender := collapseSpaces(e.Sender); sender != "" {
			b.WriteString(" (")
			b.WriteString(sender)
			b.WriteByte(')')
		}
		b.WriteString(": ")
		b.WriteString(content)
	}
	return b.String()
}
