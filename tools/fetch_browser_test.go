package tools

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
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
	if want := "Chrome/" + major + "."; !strings.Contains(headers["User-Agent"], want) {
		t.Errorf("user-agent %q does not contain %q", headers["User-Agent"], want)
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

// Over HTTP/1.1 header order and casing are visible to the site, and the order
// has to be asked for: left alone, the client puts Host last.
func TestBrowserGetHeadersOnTheWire(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	request := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 8192)
		n, _ := conn.Read(buf)
		request <- string(buf[:n])
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 2\r\n\r\nok")
	}()

	if _, err := (&DirectFetchProvider{}).Fetch(context.Background(), "http://"+ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	want := []string{"Host"}
	for _, h := range browserHeaders {
		want = append(want, h[0])
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(<-request), "\r\n")[1:] {
		name, _, _ := strings.Cut(line, ":")
		got = append(got, name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("headers on the wire:\n got %v\nwant %v", got, want)
	}
}
