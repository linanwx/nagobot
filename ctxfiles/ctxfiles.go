// Package ctxfiles is the session context the model reads for itself.
//
// Instead of injecting identity, memory and knowledge into the system prompt,
// a session BINDS a list of files: real files (USER.md, GLOBAL.md, the
// knowledge digests) and virtual ones (nagobot://agent, nagobot://calendar,
// ...) rendered on demand. Every turn the wake lists the bound files the model
// has not seen in their current version (`context_files`), and read_file
// answers a re-read of an already-seen file with "unchanged" or a diff.
//
// What the model "has seen" is derived from the history that will be sent,
// never stored separately: a full read of a bound file carries `view: full`
// and the content hash in its result header, a diff read carries the hash it
// was based on, and an edit or write carries the hash before and after. A
// result that compression removed or rewrote no longer carries those fields,
// so the file counts as unread again. See "Bound context files" in CLAUDE.md.
package ctxfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linanwx/nagobot/provider"
	"github.com/linanwx/nagobot/thread/msg"
)

// Scheme prefixes every virtual file path.
const Scheme = "nagobot://"

// IsVirtual reports whether path names a virtual file.
func IsVirtual(path string) bool {
	return strings.HasPrefix(strings.TrimSpace(path), Scheme)
}

// Result header fields. Shared with read_file / edit_file / write_file, which
// write them, and with compression, which must leave such results alone.
const (
	FieldView        = "view"
	FieldContentSHA  = "content_sha"
	FieldBaseSHA     = "base_sha"
	FieldAbout       = "about"
	ViewFull         = "full"
	ViewDiff         = "diff"
	ViewUnchanged    = "unchanged"
	ViewEdit         = "edit"
	ViewWrite        = "write"
	snapshotMaxAge   = 30 * 24 * time.Hour
	snapshotPruneOdd = 200 // prune old snapshots on roughly 1 in N saves
)

// File is one bound file.
type File struct {
	// Path is the absolute path of a real file, or nagobot://<name>.
	Path string
	// About is shown in the read result of a real file: what the file is and
	// how to treat it (virtual files carry their own header instead).
	About string
	// Gen renders a virtual file. Nil for a real file.
	Gen func() string
}

// Entry is one bound file that is not fresh in the model's view.
type Entry struct {
	Path  string
	State string // "unread" or "changed"
}

// Set is the bound files of one turn plus the model's current view of each.
// It is seeded from history at turn start and updated by the file tools as
// the turn reads and edits, so a second read in the same turn is answered
// against the first.
type Set struct {
	mu       sync.Mutex
	files    []File
	byPath   map[string]int
	view     map[string]string // path -> content sha the model holds
	viewsDir string            // content-addressed snapshots, for diffs
}

// NewSet binds files. viewsDir may be empty (no diffs: a changed file is
// always returned whole).
func NewSet(files []File, viewsDir string) *Set {
	s := &Set{byPath: map[string]int{}, view: map[string]string{}, viewsDir: viewsDir}
	for _, f := range files {
		f.Path = normalize(f.Path)
		if f.Path == "" {
			continue
		}
		if _, dup := s.byPath[f.Path]; dup {
			continue
		}
		s.byPath[f.Path] = len(s.files)
		s.files = append(s.files, f)
	}
	return s
}

func normalize(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || IsVirtual(path) {
		return path
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// Lookup returns the bound file for path.
func (s *Set) Lookup(path string) (File, bool) {
	if s == nil {
		return File{}, false
	}
	i, ok := s.byPath[normalize(path)]
	if !ok {
		return File{}, false
	}
	return s.files[i], true
}

// Paths lists the bound paths in binding order.
func (s *Set) Paths() []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s.files))
	for i, f := range s.files {
		out[i] = f.Path
	}
	return out
}

// Content returns a bound file's current content. ok is false for a file
// that does not exist or holds only whitespace, and the content is then ""
// so that such a file always has the one hash, SHA(""). It is not offered
// to a model that never read it, and is reported changed to one that did.
func Content(f File) (string, bool) {
	var c string
	if f.Gen != nil {
		c = f.Gen()
	} else if data, err := os.ReadFile(f.Path); err == nil {
		c = string(data)
	}
	if strings.TrimSpace(c) == "" {
		return "", false
	}
	return c, true
}

// SHA is the content hash used in views: 12 hex digits of sha256.
func SHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])[:12]
}

// View returns the content hash the model holds for path ("" = unread).
func (s *Set) View(path string) string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view[normalize(path)]
}

// SetView records that the model now holds content sha for path.
func (s *Set) SetView(path, sha string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.view[normalize(path)] = sha
}

// Advance moves the view of path from base to next, and reports whether it
// did. A view that is not base stays as it is: the model never saw base, so
// a change made on top of it is not something it holds.
func (s *Set) Advance(path, base, next string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := normalize(path)
	if s.view[p] != base {
		return false
	}
	s.view[p] = next
	return true
}

// Stale lists the bound files whose current content the model does not hold,
// in binding order.
func (s *Set) Stale() []Entry {
	if s == nil {
		return nil
	}
	var out []Entry
	for _, f := range s.files {
		content, ok := Content(f)
		v := s.View(f.Path)
		switch {
		case v == "" && !ok:
			// Nothing to offer yet.
		case v == "":
			out = append(out, Entry{Path: f.Path, State: "unread"})
		case v != SHA(content):
			// Includes a file that was emptied or deleted after the model
			// read it: its old copy is no longer true, so it must hear so.
			out = append(out, Entry{Path: f.Path, State: "changed"})
		}
	}
	return out
}

// Seed rebuilds the model's view from the messages that will be sent. Only
// results that still carry their view fields count, so a result compression
// rewrote or a turn it dropped leaves the file unread.
func (s *Set) Seed(messages []provider.Message) {
	if s == nil {
		return
	}
	for _, m := range messages {
		if m.Role != "tool" {
			continue
		}
		switch m.Name {
		case "read_file", "edit_file", "write_file":
		default:
			continue
		}
		mapping, _, ok := msg.ParseFrontmatter(m.GetContent())
		if !ok || msg.LookupScalar(mapping, "status") != "ok" {
			continue
		}
		path := msg.LookupScalar(mapping, "path")
		if _, bound := s.Lookup(path); !bound {
			continue
		}
		sha := msg.LookupScalar(mapping, FieldContentSHA)
		base := msg.LookupScalar(mapping, FieldBaseSHA)
		switch msg.LookupScalar(mapping, FieldView) {
		case ViewFull, ViewWrite:
			s.SetView(path, sha)
		case ViewDiff, ViewEdit:
			if !s.Advance(path, base, sha) && m.Name == "read_file" {
				// A diff on a base the model no longer holds is a broken
				// chain: what it holds is neither version.
				s.SetView(path, "")
			}
		}
	}
}

// SaveSnapshot stores content under its hash so a later read can diff
// against exactly what the model was shown.
func (s *Set) SaveSnapshot(content string) {
	if s == nil || s.viewsDir == "" {
		return
	}
	if err := os.MkdirAll(s.viewsDir, 0o755); err != nil {
		return
	}
	path := filepath.Join(s.viewsDir, SHA(content))
	if _, err := os.Stat(path); err == nil {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	} else {
		_ = os.WriteFile(path, []byte(content), 0o644)
	}
	if rand.IntN(snapshotPruneOdd) == 0 {
		pruneSnapshots(s.viewsDir)
	}
}

// Snapshot returns the content stored under sha.
func (s *Set) Snapshot(sha string) (string, bool) {
	if s == nil || s.viewsDir == "" || sha == "" || strings.ContainsAny(sha, `/\.`) {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(s.viewsDir, sha))
	if err != nil {
		return "", false
	}
	return string(data), true
}

func pruneSnapshots(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-snapshotMaxAge)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// IsViewResult reports whether a tool result carries view fields. Compression
// must leave such a result exactly as it is: a rewritten copy would still
// look like a full read to Seed while the model holds only part of it.
func IsViewResult(content string) bool {
	mapping, _, ok := msg.ParseFrontmatter(content)
	if !ok {
		return false
	}
	return msg.LookupScalar(mapping, FieldContentSHA) != "" && msg.LookupScalar(mapping, FieldView) != ""
}
