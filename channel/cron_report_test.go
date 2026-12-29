package channel

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	cronpkg "github.com/linanwx/nagobot/cron"
	"github.com/linanwx/nagobot/thread/msg"
)

// An independent-mode fire records the job's report session before it wakes the
// cron session; an inject-mode fire records nothing.
// A cron session is never a report session.
func TestCronFireRecordsReportTarget(t *testing.T) {
	ch := &CronChannel{storePath: filepath.Join(t.TempDir(), "cron.jsonl"), done: make(chan struct{})}
	events := make(chan string, 8)
	ch.SetReportTarget(func(key, target string) { events <- "report " + key + " -> " + target })
	ch.SetDirectWake(func(key string, _ msg.WakeSource, _, _, _ string) { events <- "wake " + key })
	if err := ch.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer ch.Stop()

	fire := func(job cronpkg.Job, want ...string) {
		t.Helper()
		at := time.Now().Add(1500 * time.Millisecond)
		job.Kind, job.AtTime = cronpkg.JobKindAt, &at
		if _, err := ch.AddJob(job); err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			select {
			case got := <-events:
				if got != w {
					t.Fatalf("got %q, want %q", got, w)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("timed out waiting for %q", w)
			}
		}
	}
	fire(cronpkg.Job{ID: "brief", Task: "t", Agent: "general", WakeSession: "telegram:99"},
		"report cron:brief -> telegram:99", "wake cron:brief")
	fire(cronpkg.Job{ID: "quiet", Task: "t", Agent: "general"},
		"report cron:quiet -> ", "wake cron:quiet")
	fire(cronpkg.Job{ID: "chained", Task: "t", Agent: "general", WakeSession: "cron:brief"},
		"report cron:chained -> ", "wake cron:chained")
	fire(cronpkg.Job{ID: "nudge", Task: "t", WakeSession: "telegram:99", DirectWake: true},
		"wake telegram:99")
}
