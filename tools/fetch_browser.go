package tools

import (
	"context"
	"io"
	"net/http"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

// browserProfile is the TLS/HTTP2 fingerprint that browserGet presents. The
// Chrome version in browserHeaders must match it: a handshake from one version
// under a User-Agent from another is itself a bot signal.
var browserProfile = profiles.Chrome_154

// browserHeaders are what Chrome sends when a person opens a link, in Chrome's
// order.
var browserHeaders = [][2]string{
	{"sec-ch-ua", `"Chromium";v="154", "Google Chrome";v="154", "Not A(Brand";v="99"`},
	{"sec-ch-ua-mobile", "?0"},
	{"sec-ch-ua-platform", `"macOS"`},
	{"upgrade-insecure-requests", "1"},
	{"user-agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36"},
	{"accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"},
	{"sec-fetch-site", "none"},
	{"sec-fetch-mode", "navigate"},
	{"sec-fetch-user", "?1"},
	{"sec-fetch-dest", "document"},
	{"accept-encoding", "gzip, deflate, br, zstd"},
	{"accept-language", "en-US,en;q=0.9"},
	{"priority", "u=0, i"},
}

// browserGet fetches rawURL with Chrome's TLS and HTTP/2 fingerprint instead of
// Go's, which many sites reject before looking at the request. The body is
// already decompressed. The caller closes it, which also closes the connection.
func browserGet(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := fhttp.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for _, h := range browserHeaders {
		req.Header.Set(h[0], h[1])
		req.Header[fhttp.HeaderOrderKey] = append(req.Header[fhttp.HeaderOrderKey], h[0])
	}

	opts := []tlsclient.HttpClientOption{
		tlsclient.WithClientProfile(browserProfile),
		tlsclient.WithTimeoutMilliseconds(int(webFetchHTTPTimeout.Milliseconds())),
	}
	// net/http reads HTTP(S)_PROXY and NO_PROXY by itself; tls-client does not.
	proxyURL, err := http.ProxyFromEnvironment(&http.Request{URL: req.URL})
	if err != nil {
		return nil, err
	}
	if proxyURL != nil {
		opts = append(opts, tlsclient.WithProxyUrl(proxyURL.String()))
	}
	client, err := tlsclient.NewHttpClient(tlsclient.NewNoopLogger(), opts...)
	if err != nil {
		return nil, err
	}

	resp, err := client.Do(req)
	if err != nil {
		client.Close()
		return nil, err
	}
	return &http.Response{
		Status:     resp.Status,
		StatusCode: resp.StatusCode,
		Header:     http.Header(resp.Header),
		Body:       &browserBody{ReadCloser: resp.Body, client: client},
	}, nil
}

// browserBody closes the one-request client together with the body.
type browserBody struct {
	io.ReadCloser
	client tlsclient.HttpClient
}

func (b *browserBody) Close() error {
	err := b.ReadCloser.Close()
	b.client.Close()
	return err
}
