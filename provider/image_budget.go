package provider

import (
	"encoding/base64"
	"os"
	"strings"

	"github.com/linanwx/nagobot/logger"
)

// openRouterImageBytes bounds the base64 image bytes of one OpenRouter
// request. OpenRouter answers 413 "Downloaded image content cannot exceed
// 30MB" for the sum over all messages, and every image still in the history is
// sent again on every request. The margin covers the limit's undocumented
// unit; a 20MB file, the largest a channel accepts, still fits.
const openRouterImageBytes = 28_000_000

func imageOverBudgetNote(path string) string {
	return "[image not attached: the images in this conversation exceed the request size limit. To see it, read it again with read_file; if the file is over 20MB, shrink it first: " + path + "]"
}

// limitImageBytes replaces the oldest images with a note naming the file, so
// that the remaining ones fit in limit. The input messages are not modified.
//
// It replays the history in order and, each time the running total passes the
// limit, drops down to half of it. The same images therefore stay dropped
// until the next overflow, which keeps the request prefix stable for prompt
// caching; trimming just enough would change it on every new image.
func limitImageBytes(messages []Message, limit int) []Message {
	type imageRef struct {
		msg     int
		inMedia bool
		marker  MediaMarker
		size    int
	}
	var kept, dropped []imageRef
	total := 0
	dropOldest := func() {
		dropped = append(dropped, kept[0])
		total -= kept[0].size
		kept = kept[1:]
	}
	add := func(msg int, inMedia bool, markers []MediaMarker) {
		for _, marker := range markers {
			if !strings.HasPrefix(marker.MimeType, "image/") {
				continue
			}
			info, err := os.Stat(compactPNG(marker.FilePath))
			if err != nil {
				continue // unreadable files are not sent
			}
			size := base64.StdEncoding.EncodedLen(int(info.Size()))
			kept = append(kept, imageRef{msg, inMedia, marker, size})
			total += size
			if total <= limit {
				continue
			}
			for len(kept) > 1 && total > limit/2 {
				dropOldest()
			}
			if total > limit {
				dropOldest() // a single image over the limit
			}
		}
	}
	for i, m := range messages {
		// The same places toOpenAIChatMessages takes images from.
		if m.Role == "tool" {
			_, markers := ParseMediaMarkers(m.Content)
			add(i, false, markers)
		}
		if m.Role == "tool" || m.Role == "user" {
			_, markers := ParseMediaMarkers(strings.Join(m.Media, "\n"))
			add(i, true, markers)
		}
	}
	if len(dropped) == 0 {
		return messages
	}

	out := append([]Message(nil), messages...)
	for _, ref := range dropped {
		m := &out[ref.msg]
		raw := "<<media:" + ref.marker.MimeType + ":" + ref.marker.FilePath + ">>"
		note := imageOverBudgetNote(ref.marker.FilePath)
		if !ref.inMedia {
			m.Content = strings.Replace(m.Content, raw, note, 1)
			continue
		}
		m.Media = []string{strings.Replace(strings.Join(m.Media, "\n"), raw, "", 1)}
		m.Content = strings.TrimSpace(m.Content + "\n\n" + note)
	}
	logger.Info("old images left out of the request", "dropped", len(dropped), "kept", len(kept), "keptBytes", total)
	return out
}
