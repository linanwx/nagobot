package cmd

import (
	"testing"
	"time"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/thread"
)

// dreamState builds what a dream predicate would see on a scan. Times are anchored
// to the local zone so the 00:00–06:00 check is deterministic on any CI machine.
func dreamState(now time.Time, index int, fired ...firedRecord) pulseState {
	return pulseState{
		SessionKey: "test:dream",
		Index:      index,
		Now:        now,
		Trigger:    now,
		LastActive: now.Add(-time.Duration(index) * time.Hour),
		Fired:      fired,
		Loc:        time.Local,
	}
}

func eligible(t *testing.T, name string, p pulseState) bool {
	t.Helper()
	for _, task := range heartbeatTasks {
		if task.Name == name {
			return task.Eligible(p)
		}
	}
	t.Fatalf("no task named %q in the roster", name)
	return false
}

func TestDreamEligibility_Conditions(t *testing.T) {
	night := time.Date(2026, 5, 31, 3, 0, 0, 0, time.Local) // 03:00 local
	noon := time.Date(2026, 5, 31, 12, 0, 0, 0, time.Local) // 12:00 local

	if eligible(t, hbTaskDream, dreamState(noon, 3)) {
		t.Error("daytime (12:00) must not dream at any pulse index")
	}
	if !eligible(t, hbTaskDream, dreamState(night, 2)) {
		t.Fatal("03:00 with no prior dream should dream")
	}
	// The window is what schedules a dream, not the pulse count.
	if !eligible(t, hbTaskDream, dreamState(night, 9)) {
		t.Error("a late pulse inside the night window should still dream")
	}

	for _, c := range []struct {
		h, m, s int
		want    bool
	}{{23, 59, 59, false}, {0, 0, 0, true}, {5, 59, 59, true}, {6, 0, 0, false}} {
		at := time.Date(2026, 5, 31, c.h, c.m, c.s, 0, time.Local)
		if got := eligible(t, hbTaskDream, dreamState(at, 3)); got != c.want {
			t.Errorf("dream eligible at %s = %v, want %v", at.Format("15:04:05"), got, c.want)
		}
	}
}

// The dedup is per calendar night, not a per-quiet-period flag, so a 48h
// silence dreams on both nights it spans.
func TestDreamRunsOncePerNightNotPerEpoch(t *testing.T) {
	night := time.Date(2026, 5, 31, 0, 0, 0, 0, time.Local)
	ran := firedRecord{Task: hbTaskDream, At: night, Pulse: 3, Epoch: night.Add(-3 * time.Hour)}

	if eligible(t, hbTaskDream, dreamState(night.Add(6*time.Hour-time.Second), 4, ran)) {
		t.Error("must not dream twice in one night, however far apart")
	}

	// Next night, same uninterrupted silence, so the same epoch. A per-epoch
	// guard would wrongly suppress this one.
	nextNight := time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local)
	p := dreamState(nextNight, 9, ran)
	p.LastActive = ran.Epoch
	if !eligible(t, hbTaskDream, p) {
		t.Error("a 48h silence must dream on the second night too")
	}
}

// A record from the future (clock skew, a hand-edited state file) must not be
// read as "already dreamed" forever.
func TestDreamDedupIgnoresFutureRecords(t *testing.T) {
	night := time.Date(2026, 5, 31, 3, 0, 0, 0, time.Local)
	future := firedRecord{Task: hbTaskDream, At: night.Add(time.Hour), Pulse: 3, Epoch: night}
	if !eligible(t, hbTaskDream, dreamState(night, 3, future)) {
		t.Error("a fired record dated in the future must not suppress the current pulse")
	}
}

// Reflect used to be `pulse_index == 4`, so a dream landing on pulse 4 destroyed
// that quiet period's reflect outright, with no catch-up because the index passes 4 exactly once.
// The floor plus the per-epoch guard is what turns that loss into a delay.
func TestReflectDisplacedByDreamRunsOnTheNextPulse(t *testing.T) {
	// 22:00 last message → pulse 4 lands at 02:00, inside the night window.
	lastActive := time.Date(2026, 5, 30, 22, 0, 0, 0, time.Local)
	sched := newPulseSchedule(lastActive)

	base := func(index int, fired []firedRecord) pulseState {
		return pulseState{
			SessionKey: "test:displaced",
			Index:      index,
			Due:        true,
			Now:        sched.at(index),
			Trigger:    sched.at(index),
			LastActive: lastActive,
			Fired:      fired,
			Loc:        time.Local,
		}
	}

	p4 := base(4, nil)
	if got := nightHour(p4.Now, time.Local); !got {
		t.Fatalf("fixture broken: pulse 4 at %s is not in the night window", p4.Now.Format("15:04"))
	}
	if got := selectHeartbeatTask(p4); got != hbTaskDream {
		t.Fatalf("pulse 4 selected %q, want dream to win on priority", got)
	}

	// The dream ran; reflect has not. The next pulse must pick it up.
	fired := []firedRecord{{Task: hbTaskDream, At: p4.Now, Pulse: 4, Epoch: lastActive}}
	if got := selectHeartbeatTask(base(5, fired)); got != hbTaskReflect {
		t.Fatalf("pulse 5 selected %q, want the displaced reflect to run", got)
	}
}

// The floor must not turn reflect into a per-pulse job: once it has run for this
// quiet period, every later pulse leaves it alone.
func TestReflectRunsOncePerQuietPeriod(t *testing.T) {
	lastActive := time.Date(2026, 5, 30, 9, 0, 0, 0, time.Local) // daytime: no dream competes
	sched := newPulseSchedule(lastActive)
	fired := []firedRecord{{Task: hbTaskReflect, At: sched.at(4), Pulse: 4, Epoch: lastActive}}

	for _, idx := range []int{4, 5, 6, 7} {
		p := pulseState{
			SessionKey: "test:once", Index: idx, Due: true,
			Now: sched.at(idx), Trigger: sched.at(idx),
			LastActive: lastActive, Fired: fired, Loc: time.Local,
		}
		if got := selectHeartbeatTask(p); got != "" {
			t.Errorf("pulse %d selected %q after reflect already ran this quiet period", idx, got)
		}
	}

	// A new user message starts a new epoch, and reflect is owed again.
	next := lastActive.Add(8 * time.Hour)
	p := pulseState{
		SessionKey: "test:once", Index: 4, Due: true,
		Now: newPulseSchedule(next).at(4), Trigger: newPulseSchedule(next).at(4),
		LastActive: next, Fired: fired, Loc: time.Local,
	}
	if got := selectHeartbeatTask(p); got != hbTaskReflect {
		t.Errorf("new quiet period selected %q, want reflect", got)
	}
}

// Once reflect has run for the quiet period, daytime pulses run nothing, which
// is what keeps the overwhelming majority of pulses free of any LLM call.
func TestMostPulsesSelectNothing(t *testing.T) {
	noon := time.Date(2026, 5, 31, 12, 0, 0, 0, time.Local)
	lastActive := noon.Add(-2 * time.Hour)
	fired := []firedRecord{{Task: hbTaskReflect, At: lastActive.Add(hbQuietMin), Pulse: 1, Epoch: lastActive}}
	for _, idx := range []int{2, 3, 4} {
		p := pulseState{SessionKey: "k", Index: idx, Due: true, Now: noon, Trigger: noon,
			LastActive: lastActive, Fired: fired, Loc: time.Local}
		if got := selectHeartbeatTask(p); got != "" {
			t.Errorf("daytime pulse %d selected %q, want nothing", idx, got)
		}
	}
}

// The state a restart reloads is what the predicates read, so a dream recorded
// before the restart must still suppress one after it.
func TestFiredRecordsSurviveAStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	night := time.Date(2026, 5, 31, 3, 0, 0, 0, time.Local)
	key := "test:persist"

	s1 := &heartbeatScheduler{
		sessions:  map[string]*hbSessionState{},
		statePath: dir + "/heartbeat-state.json",
	}
	s1.recordFired(key, hbTaskDream, night, 3, night.Add(-3*time.Hour))
	s1.saveState()

	s2 := &heartbeatScheduler{
		sessions:  map[string]*hbSessionState{},
		statePath: s1.statePath,
	}
	s2.loadState()

	st := s2.sessions[key]
	if st == nil || len(st.Fired) != 1 {
		t.Fatalf("reloaded state = %+v, want one fired record", st)
	}
	p := dreamState(night.Add(time.Hour), 4, st.Fired...)
	if eligible(t, hbTaskDream, p) {
		t.Error("after a restart, a session that already dreamed tonight must not re-dream")
	}
}

// Records age out with the activity window — past it the session is not pulsed
// at all, so nothing can still be asking about them.
func TestPruneFiredDropsRecordsPastTheActivityWindow(t *testing.T) {
	now := time.Date(2026, 5, 31, 3, 0, 0, 0, time.Local)
	in := []firedRecord{
		{Task: hbTaskDream, At: now.Add(-hbActivityWindow - time.Hour)},
		{Task: hbTaskReflect, At: now.Add(-time.Hour)},
	}
	got := pruneFired(in, now)
	if len(got) != 1 || got[0].Task != hbTaskReflect {
		t.Fatalf("pruneFired = %+v, want only the recent reflect", got)
	}
}

// Late in a long silence the next pulse can lie past the end of the night, so
// the scan has to fire the dream although the current pulse was already
// evaluated, and has to fire it once.
func TestScanFiresDreamBetweenPulses(t *testing.T) {
	const key = "test:between"
	midnight := time.Date(2026, 5, 31, 0, 0, 0, 0, time.Local)
	lastActive := midnight.Add(-20 * time.Hour)
	s := &heartbeatScheduler{
		mgr:      thread.NewManager(nil),
		cfgFn:    func() *config.Config { return &config.Config{} },
		sessions: map[string]*hbSessionState{key: {LastPulse: midnight.Add(-30 * time.Second)}},
	}
	dir := t.TempDir()

	for i := range 3 {
		s.maybeFirePulse(key, midnight.Add(time.Duration(i)*30*time.Second), lastActive, dir)
	}
	fired := s.sessions[key].Fired
	if len(fired) != 1 || fired[0].Task != hbTaskDream || !fired[0].At.Equal(midnight) {
		t.Fatalf("fired = %+v, want one dream at midnight", fired)
	}
}
