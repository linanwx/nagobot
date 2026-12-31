package cmd

import "time"

// Task names. These are the values the wake payload carries and the
// wake payload builder maps to the skill the model must call.
const (
	hbTaskDream   = "dream"
	hbTaskReflect = "reflect"
)

// firedRecord is one heartbeat task execution. Persisted with the session's
// heartbeat state so the dedup rules below survive a restart: a deploy at 03:00
// must not re-run a dream that already happened at 02:10.
type firedRecord struct {
	Task  string    `json:"task"`
	At    time.Time `json:"at"`
	Pulse int       `json:"pulse"`
	Epoch time.Time `json:"epoch"` // the lastActive this pulse was measured from
}

// pulseState is everything a task predicate is allowed to look at. It carries
// two independent clocks on purpose: Index answers "how long has the user been
// gone", in pulses, while Now answers "what time is it where they live". dream
// reads the second, reflect the first, and a future task may read either.
//
// Trigger is the moment this pulse was scheduled for, which can be earlier than
// Now when the daemon was busy or down. No predicate uses it today — dream
// deliberately tests Now, so that a catch-up after a nighttime outage cannot run
// a memory-rewriting turn in broad daylight.
//
// Due is false when the scan falls between two pulses, i.e. the pulse at Index
// was already evaluated. Dream may run then; reflect may not.
type pulseState struct {
	SessionKey string
	Index      int
	Due        bool
	Now        time.Time
	Trigger    time.Time
	LastActive time.Time
	Elapsed    time.Duration
	Fired      []firedRecord
	Loc        *time.Location
}

// firedToday reports whether task already ran on Now's calendar day in the
// session's timezone, ACROSS quiet periods. The dream window lies inside one
// calendar day, so for dream this means "already ran tonight".
func (p pulseState) firedToday(task string) bool {
	loc := p.Loc
	if loc == nil {
		loc = time.Local
	}
	y, m, d := p.Now.In(loc).Date()
	for _, f := range p.Fired {
		if f.Task != task || f.At.After(p.Now) {
			continue
		}
		if fy, fm, fd := f.At.In(loc).Date(); fy == y && fm == m && fd == d {
			return true
		}
	}
	return false
}

// firedThisEpoch reports whether task already ran during THIS quiet period. The
// epoch is identified by the anchor the roster was built from, so the next user
// message starts a fresh one.
func (p pulseState) firedThisEpoch(task string) bool {
	for _, f := range p.Fired {
		if f.Task == task && f.Epoch.Equal(p.LastActive) {
			return true
		}
	}
	return false
}

// nightHour reports whether t falls in the 00:00–06:00 window of loc.
func nightHour(t time.Time, loc *time.Location) bool {
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Hour() < 6
}

// heartbeatTask is one thing the heartbeat can decide to do when a pulse comes
// due. Eligible must be pure: it is called on every scan for every quiet session
// and may not touch IO.
type heartbeatTask struct {
	Name     string
	Eligible func(pulseState) bool
}

// heartbeatTasks is the roster, and ITS ORDER IS THE PRIORITY. At most one task
// runs per scan: the first eligible one wins, and the others stay eligible for
// a later pulse. That is not an optimization — it is the mechanism by which a
// reflect that loses its pulse to a dream comes back on the next one instead of
// being lost for the whole quiet period.
//
// Adding a condition means adding an entry here and its task-to-skill mapping
// in the wake payload builder. The scan loop needs no task-specific changes.
var heartbeatTasks = []heartbeatTask{
	{
		// Dream is scheduled by the CLOCK, not by the pulse count. It rewrites
		// memory summaries, the session summary and tracked work files, all of
		// which invalidate the cached prompt prefix — so it belongs in the dead
		// of night, when nothing is reading. Any scan inside the window will do.
		//
		// It does not wait for a pulse: the gaps between pulses grow past the
		// length of the window, so a long quiet period could step over a whole
		// night. The quiet requirement keeps a dream from rewriting the context
		// of a conversation the user may still be in.
		Name: hbTaskDream,
		Eligible: func(p pulseState) bool {
			if p.Now.Sub(p.LastActive) < hbDreamQuietMin {
				return false
			}
			if !nightHour(p.Now, p.Loc) {
				return false
			}
			// Cross-epoch on purpose: a 48h silence spans two nights and should
			// dream on both, so this asks the calendar rather than the quiet
			// period.
			return !p.firedToday(hbTaskDream)
		},
	},
	{
		// Reflect is scheduled by the pulse COUNT. It must run before
		// compression drops what it reflects on: pulse 1 (+15m) comes before
		// Tier 1 and Tier 2, which wait for 60m of idle.
		//
		// A FLOOR, not an equality. It used to be `== hbReflectPulse`, which
		// meant a dream taking pulse 4 destroyed that quiet period's reflect
		// outright, with no catch-up of any kind because the pulse index only
		// passes 4 once and resets when the user speaks.
		// With a floor the displaced reflect simply runs at pulse 5. The
		// once-per-epoch guard is what keeps the floor from re-firing it on
		// every later pulse, so the volume of reflects is unchanged.
		Name: hbTaskReflect,
		Eligible: func(p pulseState) bool {
			if !p.Due || p.Index < hbReflectMinPulse {
				return false
			}
			return !p.firedThisEpoch(hbTaskReflect)
		},
	},
}

// selectHeartbeatTask returns the highest-priority eligible task, or "" when the
// scan has nothing to do — which is most scans, and costs no LLM call.
func selectHeartbeatTask(p pulseState) string {
	for _, t := range heartbeatTasks {
		if t.Eligible(p) {
			return t.Name
		}
	}
	return ""
}

// pruneFired drops records that have aged out of the activity window. Past it a
// session is not pulsed at all, so no predicate can still be asking about them.
func pruneFired(records []firedRecord, now time.Time) []firedRecord {
	out := records[:0]
	for _, f := range records {
		if now.Sub(f.At) <= hbActivityWindow {
			out = append(out, f)
		}
	}
	return out
}
