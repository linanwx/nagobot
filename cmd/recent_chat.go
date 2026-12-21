package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/session"
	"github.com/linanwx/nagobot/tools"
	"github.com/spf13/cobra"
)

var (
	recentChatSince    time.Duration
	recentChatTail     int
	recentChatMaxChars int
	recentChatCursor   string
	recentChatCommit   bool
)

var recentChatCmd = &cobra.Command{
	Use:     "recent-chat",
	Short:   "Dump recent chat history across all sessions, time-filtered and readable",
	GroupID: "internal",
	Args:    cobra.NoArgs,
	RunE:    runRecentChat,
}

func init() {
	recentChatCmd.Flags().DurationVar(&recentChatSince, "since", 24*time.Hour, "Only include entries newer than this (e.g. 24h, 48h)")
	recentChatCmd.Flags().IntVar(&recentChatTail, "tail", 200, "Cap to the last N recent entries per session")
	recentChatCmd.Flags().IntVar(&recentChatMaxChars, "max-chars", 1000, "Truncate each entry to this many characters (0 = no cap)")
	recentChatCmd.Flags().StringVar(&recentChatCursor, "cursor", "", "Read only what is new since the last committed read under this name (state in system/<name>-cursor.json); --since applies to the first read only, --tail is ignored")
	recentChatCmd.Flags().BoolVar(&recentChatCommit, "commit", false, "With --cursor: mark the last read as processed, so the next read starts after it")
	rootCmd.AddCommand(recentChatCmd)
}

func runRecentChat(_ *cobra.Command, _ []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	workspace, err := cfg.WorkspacePath()
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}
	sessionsDir := filepath.Join(workspace, "sessions")

	var cur *chatCursor
	var cursorPath string
	if recentChatCommit && recentChatCursor == "" {
		return fmt.Errorf("--commit requires --cursor")
	}
	if recentChatCursor != "" {
		if !validCursorName(recentChatCursor) {
			return fmt.Errorf("invalid --cursor %q: use letters, digits, '-' or '_'", recentChatCursor)
		}
		cursorPath = filepath.Join(workspace, "system", recentChatCursor+"-cursor.json")
		cur, err = loadChatCursor(cursorPath)
		if err != nil {
			return err
		}
		if recentChatCommit {
			if cur.Pending == nil {
				return fmt.Errorf("nothing to commit: no read pending under cursor %q", recentChatCursor)
			}
			cur.Committed, cur.Pending = cur.Pending, nil
			if err := saveChatCursor(cursorPath, cur); err != nil {
				return err
			}
			fmt.Print(tools.CmdResult("recent-chat", map[string]any{
				"cursor":    recentChatCursor,
				"committed": cur.Committed.Format(time.RFC3339),
			}, "Committed."))
			return nil
		}
	}
	// until is taken before any file is read: chat.jsonl timestamps are the
	// write time, so everything written after this instant lands in the next
	// window, never in this one.
	until := time.Now()
	var from time.Time
	if cur != nil {
		if cur.Committed != nil {
			from = *cur.Committed
		} else {
			from = until.Add(-recentChatSince)
		}
	}

	// Find every chat.jsonl under the sessions directory.
	var dirs []string
	_ = filepath.WalkDir(sessionsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && d.Name() == "chat.jsonl" {
			dirs = append(dirs, filepath.Dir(path))
		}
		return nil
	})
	sort.Strings(dirs)

	var sb strings.Builder
	sessionsWithActivity := 0
	for _, dir := range dirs {
		var block string
		if cur != nil {
			block = session.ReadChatBetween(dir, from, until, recentChatMaxChars, time.Local)
		} else {
			block = session.ReadRecentChatSince(dir, recentChatTail, recentChatSince, recentChatMaxChars, time.Local)
		}
		if block == "" {
			continue
		}
		sessionsWithActivity++
		label := strings.TrimPrefix(dir, sessionsDir+string(filepath.Separator))
		fmt.Fprintf(&sb, "\n===== SESSION: %s =====\n%s\n", label, block)
	}

	body := strings.TrimSpace(sb.String())
	if body == "" {
		body = "No chat activity in the given window."
	}
	fields := map[string]any{
		"since":                  recentChatSince.String(),
		"sessions_with_activity": sessionsWithActivity,
	}
	if cur != nil {
		cur.Pending = &until
		if err := saveChatCursor(cursorPath, cur); err != nil {
			return err
		}
		delete(fields, "since")
		fields["cursor"] = recentChatCursor
		fields["from"] = from.Format(time.RFC3339)
		fields["until"] = until.Format(time.RFC3339)
	}
	fmt.Print(tools.CmdResult("recent-chat", fields, body))
	return nil
}

// chatCursor is the state behind `recent-chat --cursor`. Committed is the end
// of the last window the caller finished processing; Pending is the end of the
// last window handed out. A read always starts at Committed, so a caller that
// fails before --commit gets the same window again instead of losing it.
type chatCursor struct {
	Committed *time.Time `json:"committed,omitempty"`
	Pending   *time.Time `json:"pending,omitempty"`
}

func validCursorName(name string) bool {
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return name != ""
}

func loadChatCursor(path string) (*chatCursor, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &chatCursor{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read cursor: %w", err)
	}
	var c chatCursor
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse cursor %s: %w", path, err)
	}
	return &c, nil
}

func saveChatCursor(path string, c *chatCursor) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("write cursor: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0644); err != nil {
		return fmt.Errorf("write cursor: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write cursor: %w", err)
	}
	return nil
}
