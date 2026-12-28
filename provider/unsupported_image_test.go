package provider

import (
	"strings"
	"testing"
)

// An avif in history was attached as an image; the API rejected the whole
// request, and since the marker stays in history every later turn of that
// session failed. ParseMediaMarkers is the one door every provider goes
// through, so the filter lives there.
func TestParseMediaMarkersDropsUnsupportedImages(t *testing.T) {
	text := "ok\n<<media:image/avif:/w/media/a.avif>>\n<<media:image/png:/w/media/b.png>>\n<<media:audio/ogg:/w/media/c.ogg>>"
	cleaned, markers := ParseMediaMarkers(text)
	if len(markers) != 2 || markers[0].MimeType != "image/png" || markers[1].MimeType != "audio/ogg" {
		t.Fatalf("markers = %+v, want png and ogg only", markers)
	}
	if !strings.Contains(cleaned, "image not attached: image/avif") || !strings.Contains(cleaned, "/w/media/a.avif") {
		t.Fatalf("cleaned text lacks the avif note: %q", cleaned)
	}
	if strings.Contains(cleaned, "<<media:") {
		t.Fatalf("a marker survived in cleaned text: %q", cleaned)
	}
}

// The error of a stream "error" event is read from the top level of the event
// and from a nested "error" object alike.
func TestStreamErrorEventFails(t *testing.T) {
	const limit = "subscription_sharing_usage_limit_exceeded"
	cases := []struct {
		name, event string
		want        []string
	}{
		{"top level", `{"type":"error","code":"invalid_image_format","message":"bad image"}`,
			[]string{"[invalid_image_format]", "bad image"}},
		{"nested", `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_image_format","message":"bad image"}}`,
			[]string{"[invalid_image_format]", "bad image"}},
		{"nested null code", `{"type":"error","error":{"type":"invalid_request_error","code":null,"message":"bad image"}}`,
			[]string{"bad image"}},
		{"nested subscription limit", `{"type":"error","error":{"code":"` + limit + `","message":"limit reached"}}`,
			[]string{subscriptionErrorHints[limit], limit, "limit reached"}},
		{"no error fields", `{"type":"error"}`, []string{"API stream error"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &responseAssembler{adapter: &streamAdapter{resp: &Response{}}, resp: &Response{}}
			_, err := a.handleEvent([]byte(tc.event))
			if err == nil {
				t.Fatal("want a stream error, got nil")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
		})
	}
}
