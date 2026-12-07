package channel

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func getFile(ch *WebChannel, raw string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/file?path="+url.QueryEscape(raw), nil)
	rw := httptest.NewRecorder()
	ch.handleFile(rw, req)
	return rw
}

// The production case: a cron turn in a WeCom session linked a deliverable
// under its own session directory with a workspace-relative, CJK-named path.
func TestHandleFile_ServesSessionDeliverable(t *testing.T) {
	ch := newTestWebChannelWithSession(t, "wecom:PengJingYuan")
	rel := filepath.Join("sessions", "wecom", "PengJingYuan", "deliverables", "达威_面料画册_版式样例.pdf")
	abs := filepath.Join(ch.workspace, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("%PDF-1.4 test"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{rel, abs} {
		rw := getFile(ch, raw)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body=%s", raw, rw.Code, rw.Body.String())
		}
		if ct := rw.Header().Get("Content-Type"); ct != "application/pdf" {
			t.Errorf("%s: Content-Type = %q", raw, ct)
		}
		cd := rw.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, "inline;") || !strings.Contains(cd, "filename*=utf-8''") {
			t.Errorf("%s: Content-Disposition = %q", raw, cd)
		}
	}
}

func TestHandleFile_RefusesOutsideAndSystem(t *testing.T) {
	ch := newTestWebChannelWithSession(t, "web:test")
	sys := filepath.Join(ch.workspace, "system")
	if err := os.MkdirAll(sys, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sys, "persons.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ch.workspace, "media-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{
		"system/persons.json",
		filepath.Join(ch.workspace, "system", "persons.json"),
		"../secret.txt",
		outside,
		"media-link",
		".",
		"",
	} {
		if rw := getFile(ch, raw); rw.Code != http.StatusForbidden {
			t.Errorf("%q: status = %d, want 403", raw, rw.Code)
		}
	}
}

func TestHandleFile_ActiveContentIsInert(t *testing.T) {
	ch := newTestWebChannelWithSession(t, "web:test")
	p := filepath.Join(ch.workspace, "page.html")
	if err := os.WriteFile(p, []byte("<script>alert(1)</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	rw := getFile(ch, "page.html")
	if ct := rw.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
	if rw.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing nosniff")
	}
}
