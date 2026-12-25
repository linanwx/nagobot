package tools

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The point of browserGet is the bytes of the handshake, and a fetch that falls
// back to net/http still succeeds everywhere except on the sites that block it.
// Chrome offers a GREASE cipher suite (0x?A?A) first; Go never sends one.
func TestDirectSourcesPresentChromeHandshake(t *testing.T) {
	for _, p := range []FetchProvider{&DirectFetchProvider{}, &ReadabilityFetchProvider{}} {
		t.Run(p.Name(), func(t *testing.T) {
			hellos := make(chan *tls.ClientHelloInfo, 1)
			srv := httptest.NewUnstartedServer(http.NotFoundHandler())
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
				select {
				case hellos <- h:
				default:
				}
				return nil, nil
			}}
			srv.StartTLS()
			defer srv.Close()

			// The test certificate is untrusted, so the fetch must fail; the
			// hello has been captured by then.
			if _, err := p.Fetch(context.Background(), srv.URL); err == nil {
				t.Fatal("an untrusted certificate was accepted")
			}
			select {
			case h := <-hellos:
				if len(h.CipherSuites) == 0 || h.CipherSuites[0]&0x0f0f != 0x0a0a {
					t.Errorf("first cipher suite is not GREASE, so this is not Chrome's handshake: %#x", h.CipherSuites)
				}
			default:
				t.Fatal("no TLS handshake reached the server")
			}
		})
	}
}

func TestBrowserHeadersMatchProfileVersion(t *testing.T) {
	version := browserProfile.GetClientHelloId().Version
	major := regexp.MustCompile(`^\d+`).FindString(version)
	if major == "" {
		t.Fatalf("profile version %q has no major number", version)
	}
	headers := map[string]string{}
	for _, h := range browserHeaders {
		headers[h[0]] = h[1]
	}
	if want := "Chrome/" + major + "."; !strings.Contains(headers["user-agent"], want) {
		t.Errorf("user-agent %q does not contain %q", headers["user-agent"], want)
	}
	if want := fmt.Sprintf(`"Google Chrome";v="%s"`, major); !strings.Contains(headers["sec-ch-ua"], want) {
		t.Errorf("sec-ch-ua %q does not contain %q", headers["sec-ch-ua"], want)
	}
}

// We ask for compressed bodies explicitly, so nothing but this test would
// notice if they started arriving undecoded.
func TestBrowserGetDecompresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			t.Errorf("Accept-Encoding = %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, "<p>hello</p>")
		gz.Close()
	}))
	defer srv.Close()

	got, err := (&DirectFetchProvider{}).Fetch(context.Background(), srv.URL)
	if err != nil || got != "<p>hello</p>" {
		t.Fatalf("Fetch = %q, %v", got, err)
	}
}
