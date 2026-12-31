package agent

import (
	"strings"
	"testing"
	"time"
)

func TestCalendarTodayStartsAtFour(t *testing.T) {
	cases := []struct {
		name  string
		now   time.Time
		lines []string
	}{
		{"midnight", time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), []string{
			"-7d: 2029-12-24 (Monday)",
			"-1d: 2029-12-30 (Yesterday, Sunday)",
			"+0d: 2029-12-31 (Today, Monday)",
			"+1d: 2030-01-01 (Tomorrow, Tuesday)",
			"+7d: 2030-01-07 (Monday)",
		}},
		{"just before four", time.Date(2030, 1, 1, 3, 59, 59, 0, time.UTC), []string{
			"+0d: 2029-12-31 (Today, Monday)",
			"+1d: 2030-01-01 (Tomorrow, Tuesday)",
		}},
		{"four", time.Date(2030, 1, 1, 4, 0, 0, 0, time.UTC), []string{
			"-1d: 2029-12-31 (Yesterday, Monday)",
			"+0d: 2030-01-01 (Today, Tuesday)",
			"+1d: 2030-01-02 (Tomorrow, Wednesday)",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := formatCalendar(c.now)
			for _, want := range c.lines {
				if !strings.Contains(got+"\n", want+"\n") {
					t.Errorf("missing %q in:\n%s", want, got)
				}
			}
		})
	}
}

// The Date line stays the real date at every hour.
func TestCurrentContextDateIsTheRealDate(t *testing.T) {
	got := (&Agent{}).rawCurrentContextBlock(time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC))
	if !strings.Contains(got, "- Date: 2030-01-01 (Tuesday)\n") {
		t.Errorf("Date line is not the real date:\n%s", got)
	}
}
