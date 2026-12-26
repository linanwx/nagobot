package channel

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/linanwx/nagobot/config"
)

// The built-in maintenance jobs digest what humans did. On a deployment nobody
// is talking to, they used to run anyway — 2, 3 and 9 days of silence across
// three of four live deployments on 2026-08-02, with all three jobs still
// firing nightly.
func TestShouldSkipJob(t *testing.T) {
	const builtin = "world-knowledge"

	tests := []struct {
		name string
		id   string
		fn   func() (time.Time, error)
		want bool
	}{
		{
			name: "built-in job, human spoke an hour ago",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Now().Add(-time.Hour), nil },
			want: false,
		},
		{
			name: "built-in job, human spoke 23h ago — still inside the window",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Now().Add(-23 * time.Hour), nil },
			want: false,
		},
		{
			name: "built-in job, human spoke 25h ago",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Now().Add(-25 * time.Hour), nil },
			want: true,
		},
		{
			name: "built-in job, nine days of silence (bot-c on 2026-08-02)",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Now().Add(-9 * 24 * time.Hour), nil },
			want: true,
		},
		{
			// A successful scan that found no human at all is idle by
			// definition — not an error, and not a reason to run.
			name: "built-in job, scan found no human ever",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Time{}, nil },
			want: true,
		},
		{
			// Fail open: an unreadable session tree must not quietly disable
			// maintenance for good.
			name: "built-in job, scan failed",
			id:   builtin,
			fn:   func() (time.Time, error) { return time.Time{}, errors.New("sessions unreadable") },
			want: false,
		},
		{
			// Same, for a deployment where nothing injected the clock.
			name: "built-in job, no clock injected",
			id:   builtin,
			fn:   nil,
			want: false,
		},
		{
			// Custom jobs are the user's own schedule. Several on the live
			// deployments push weekly reports to people who are deliberately not
			// daily chat users; gating those would stop the reports for exactly
			// their intended audience.
			name: "custom job is never gated, however quiet the deployment",
			id:   "weekly-bidding-wednesday",
			fn:   func() (time.Time, error) { return time.Now().Add(-90 * 24 * time.Hour), nil },
			want: false,
		},
		{
			name: "unnamed job is not a built-in",
			id:   "",
			fn:   func() (time.Time, error) { return time.Time{}, nil },
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &CronChannel{lastUserActive: tc.fn}
			if got := c.shouldSkipJob(tc.id); got != tc.want {
				t.Errorf("shouldSkipJob(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

// Every shipped seed must be gated, not just the three that exist today. A
// fourth seed added to defaultCronSeeds and forgotten here would otherwise run
// on idle deployments forever, silently — which is the failure this whole
// change exists to remove.
func TestEveryBuiltinSeedIsGated(t *testing.T) {
	c := &CronChannel{lastUserActive: func() (time.Time, error) {
		return time.Now().Add(-30 * 24 * time.Hour), nil
	}}
	cfg := config.DefaultConfig()
	if len(cfg.Cron) == 0 {
		t.Fatal("DefaultConfig carries no cron seeds; the gate would be untested")
	}
	for _, seed := range cfg.Cron {
		if !config.IsBuiltinCronJob(seed.ID) {
			t.Errorf("seed %q is not recognized as built-in", seed.ID)
		}
		if !c.shouldSkipJob(seed.ID) {
			t.Errorf("seed %q still fires after 30 days of silence", seed.ID)
		}
	}
}

func TestPeopleKnowledgeRunsAfterCooldownWhenIdle(t *testing.T) {
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	tests := []struct {
		name     string
		lastRun  time.Time
		lastUser time.Time
		want     bool // skip
	}{
		{"never ran, idle", time.Time{}, ago(16 * time.Minute), false},
		{"cooled down, idle", ago(4*time.Hour + time.Minute), ago(16 * time.Minute), false},
		{"cooled down, user wrote recently", ago(4*time.Hour + time.Minute), ago(14 * time.Minute), true},
		{"long overdue, user wrote recently", ago(20 * time.Hour), ago(time.Minute), true},
		{"cooling down, idle", ago(4*time.Hour - time.Minute), ago(3 * time.Hour), true},
		{"cooled down, deployment quiet for over a day", ago(20 * time.Hour), ago(25 * time.Hour), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &CronChannel{
				peopleKnowledgeLastRun: tc.lastRun,
				lastUserActive:         func() (time.Time, error) { return tc.lastUser, nil },
			}
			if got := c.shouldSkipJob(config.PeopleKnowledgeJobID); got != tc.want {
				t.Errorf("skip = %v, want %v", got, tc.want)
			}
		})
	}

	// The other built-in jobs have neither the cooldown nor the idle check.
	c := &CronChannel{
		peopleKnowledgeLastRun: time.Now(),
		lastUserActive:         func() (time.Time, error) { return time.Now(), nil },
	}
	if c.shouldSkipJob("world-knowledge") {
		t.Error("world-knowledge must not be held back by the people-knowledge conditions")
	}
}

func TestPeopleKnowledgeCooldownSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "system", "last-run.json")
	idle := func() (time.Time, error) { return time.Now().Add(-time.Hour), nil }

	c := &CronChannel{peopleKnowledgeRunPath: path, lastUserActive: idle}
	c.loadPeopleKnowledgeRun()
	if c.shouldSkipJob(config.PeopleKnowledgeJobID) {
		t.Fatal("first run should not be skipped")
	}
	c.recordPeopleKnowledgeRun(time.Now())

	restarted := &CronChannel{peopleKnowledgeRunPath: path, lastUserActive: idle}
	restarted.loadPeopleKnowledgeRun()
	if !restarted.shouldSkipJob(config.PeopleKnowledgeJobID) {
		t.Error("cooldown was lost across a restart")
	}
}
