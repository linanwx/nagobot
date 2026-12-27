package thread

import (
	"io/fs"
	"path/filepath"
	"time"

	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/session"
)

// LoadRecentSessions creates an idle thread for every session on disk whose
// last message is younger than tier1IdleMin. The compression scan only sees
// loaded threads, so without this a restart leaves a session uncompressed until
// something wakes it again. lastActiveAt is the last message's time, not now,
// so a restart does not start the idle clock over.
//
// Call it at startup after the default agent, default sink and shared tools are
// set (a thread takes them when it is created) and before any wake can arrive.
func (m *Manager) LoadRecentSessions(sessionsDir string) {
	cutoff := time.Now().Add(-tier1IdleMin)
	loaded := 0
	err := filepath.WalkDir(sessionsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || d.Name() != session.SessionFileName {
			return nil
		}
		// A file untouched since the cutoff cannot hold a newer message.
		if fi, err := d.Info(); err != nil || fi.ModTime().Before(cutoff) {
			return nil
		}
		last, err := session.ReadUpdatedAt(path)
		if err != nil || last.Before(cutoff) {
			return nil
		}
		key := session.DeriveKeyFromPath(path)
		t, err := m.NewThread(key, "")
		if err != nil {
			logger.Warn("load recent session failed", "sessionKey", key, "err", err)
			return nil
		}
		m.mu.Lock()
		t.lastActiveAt = last
		t.lastUserActiveAt = last
		m.mu.Unlock()
		loaded++
		return nil
	})
	if err != nil {
		logger.Warn("load recent sessions: scan failed", "err", err)
	}
	logger.Info("recent sessions loaded", "count", loaded)
}
