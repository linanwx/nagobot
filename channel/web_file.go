package channel

import (
	"errors"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

// fileDeniedDirs are workspace subtrees /api/file never serves. system/ holds
// the auth state (persons.json with passkey credentials, web_sessions.json,
// identities) and the cron store — runtime bookkeeping, never a deliverable.
var fileDeniedDirs = []string{"system"}

// resolveWorkspaceFile turns a path the model wrote in a `[label](path)` link
// into an absolute path proven to live under the workspace, or reports why it
// does not.
//
// It is the doc-link counterpart of resolveMediaPath and resolves the same way
// dispatchDocRefs does (absolute stays, relative joins the workspace), so the
// file a WeCom/Discord user receives as an attachment and the file the web page
// serves for the same link are the same file by construction. The boundary is
// wider than media/ because send-docs lets a file live anywhere in the
// workspace — generated deliverables typically sit in the session directory
// (sessions/<channel>/<id>/deliverables/…). Every web viewer is already trusted
// to read every session's history, so the session tree is not a new exposure;
// system/ is excluded explicitly.
//
// Symlinks are evaluated on both sides, for the same reasons as media.
func resolveWorkspaceFile(workspace, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("missing path")
	}
	if workspace == "" {
		return "", errors.New("workspace unavailable")
	}

	p := raw
	if !filepath.IsAbs(p) {
		p = filepath.Join(workspace, p)
	}
	p = filepath.Clean(p)

	root := filepath.Clean(workspace)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}

	if !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", errors.New("path is outside the workspace")
	}
	rel := strings.TrimPrefix(p, root+string(filepath.Separator))
	first := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	for _, d := range fileDeniedDirs {
		if first == d {
			return "", errors.New("path is in a protected directory")
		}
	}
	return p, nil
}

// handleFile serves GET /api/file?path=… — a local file the bot linked in a
// reply with send-docs' `[label](path)` syntax. On WeCom and Discord that link
// triggers a native attachment upload; web renders markdown itself, so the link
// used to reach the browser as a bare relative href (`sessions/wecom/…/x.pdf`),
// which resolved against the site origin, fell through to the SPA file server
// and 404'd. The client now rewrites every non-URL href onto this endpoint
// verbatim (no path interpretation), exactly like images go to /api/media.
// Auth-protected (wrapped by protected() in Start).
func (w *WebChannel) handleFile(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path, err := resolveWorkspaceFile(w.workspace, r.URL.Query().Get("path"))
	if err != nil {
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}
	// Deliverables are regenerated under the same name ("v2 of the brochure"),
	// so always revalidate; ServeFile's Last-Modified makes that a 304.
	rw.Header().Set("Cache-Control", "private, no-cache")
	rw.Header().Set("X-Content-Type-Options", "nosniff")
	if activeContentExtensions[strings.ToLower(filepath.Ext(path))] {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	// inline: a PDF opens in the browser's viewer (which has its own download
	// button); anything the browser cannot display downloads anyway. The
	// RFC 5987 filename* keeps a CJK name intact on "Save as".
	rw.Header().Set("Content-Disposition",
		mime.FormatMediaType("inline", map[string]string{"filename": filepath.Base(path)}))
	http.ServeFile(rw, r, path)
}
