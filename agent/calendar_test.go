package agent

import (
	"strings"
	"testing"
	"time"
)

func TestCalendarNightNote(t *testing.T) {
	const (
		rows = "-1d: 2029-12-31 (Yesterday, Monday)\n+0d: 2030-01-01 (Today, Tuesday)\n+1d: 2030-01-02 (Tomorrow, Wednesday)\n"
		last = "+7d: 2030-01-08 (Tuesday)"
		note = "\n\nIt is now 0-4am. When the user says \"today\" or \"tomorrow\", they usually mean 2029-12-31 (Monday) and 2030-01-01 (Tuesday)."
	)
	cases := []struct {
		name string
		now  time.Time
		end  string
	}{
		{"midnight", time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), last + note},
		{"just before four", time.Date(2030, 1, 1, 3, 59, 59, 0, time.UTC), last + note},
		{"four", time.Date(2030, 1, 1, 4, 0, 0, 0, time.UTC), last},
		{"late evening", time.Date(2030, 1, 1, 23, 59, 59, 0, time.UTC), last},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := formatCalendar(c.now)
			if !strings.Contains(got, rows) {
				t.Errorf("calendar rows changed:\n%s", got)
			}
			if !strings.HasSuffix(got, c.end) {
				t.Errorf("calendar does not end with %q:\n%s", c.end, got)
			}
		})
	}
}
