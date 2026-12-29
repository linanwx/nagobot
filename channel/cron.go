package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/linanwx/nagobot/prompts"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linanwx/nagobot/config"
	cronpkg "github.com/linanwx/nagobot/cron"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/thread"
	"github.com/linanwx/nagobot/thread/msg"
)

// CronChannel wraps a cron.Scheduler as a Channel. Each fired job wakes a
// target session via onDirectWake — independent mode runs cron:<ID> with the
// configured agent; inject mode wakes WakeSession directly without overriding
// its agent. Send is a no-op. When an independent-mode turn ends, WakeSession is
// notified (ProgressScanner.ReportTurnEnd).
type CronChannel struct {
	storePath    string
	seedJobs     []cronpkg.Job // config-defined seeds
	scheduler    *cronpkg.Scheduler
	messages     chan *Message
	done         chan struct{}
	onDirectWake func(sessionKey string, source msg.WakeSource, message, agentName, deliveryLabel string)

	// onReportTarget records which session is notified when the turns of an
	// independent-mode cron session end. "" means none.
	onReportTarget func(sessionKey, target string)

	// lastUserActive reports when a real human last spoke ANYWHERE in this
	// deployment. Injected, because computing it means scanning every
	// session.jsonl and channel/ has no business knowing how sessions are
	// stored — the same seam SetDirectWake uses.
	lastUserActive func() (time.Time, error)

	// peopleKnowledgeLastRun is when the people-knowledge job last fired. It is
	// persisted in peopleKnowledgeRunPath so the cooldown survives a restart.
	runMu                  sync.Mutex
	peopleKnowledgeLastRun time.Time
	peopleKnowledgeRunPath string

	// worldKnowledgePath is the file the world-knowledge job writes.
	worldKnowledgePath string
}

// builtinCronQuietWindow is how long a deployment must go without a real human
// message before its built-in maintenance jobs stop firing.
const builtinCronQuietWindow = 24 * time.Hour

// The people-knowledge job ticks every minute. A tick runs it only when the
// previous run started at least peopleKnowledgeCooldown ago and no real user
// has written in any session for peopleKnowledgeIdle. It also needs a real user
// message newer than the previous run's start; without one there is nothing to
// digest.
const (
	peopleKnowledgeCooldown = 4 * time.Hour
	peopleKnowledgeIdle     = 15 * time.Minute
)

// worldKnowledgeMaxAgeDays is how many calendar days old world_knowledge.md
// must be before the world-knowledge job runs again.
const worldKnowledgeMaxAgeDays = 3

// NewCronChannel creates a CronChannel from config.
func NewCronChannel(cfg *config.Config) *CronChannel {
	workspace, err := cfg.WorkspacePath()
	if err != nil {
		logger.Warn("cron channel: failed to get workspace path", "err", err)
	}
	ch := &CronChannel{
		storePath: filepath.Join(workspace, "system", "cron.jsonl"),
		seedJobs:  cfg.Cron,
		messages:  make(chan *Message, 64),
		done:      make(chan struct{}),

		peopleKnowledgeRunPath: filepath.Join(workspace, "system", "people-knowledge-last-run.json"),
		worldKnowledgePath:     filepath.Join(workspace, "system", "world_knowledge.md"),
	}
	ch.loadPeopleKnowledgeRun()
	return ch
}

func (c *CronChannel) Name() string { return "cron" }

// SetDirectWake sets a callback invoked on every cron fire. The callback is
// responsible for waking sessionKey with the given message. agentName is
// non-empty for independent mode (sets/overrides session agent meta);
// empty for inject mode (preserves target session's existing agent).
// deliveryLabel carries mode-specific guidance that appears in the wake
// frontmatter so the LLM knows where it should dispatch results.
func (c *CronChannel) SetDirectWake(fn func(sessionKey string, source msg.WakeSource, message, agentName, deliveryLabel string)) {
	c.onDirectWake = fn
}

// SetReportTarget sets the callback that records an independent-mode job's
// report session. It is called on every such fire, before the wake, so a job
// whose wake_session was changed or removed never uses the old one.
func (c *CronChannel) SetReportTarget(fn func(sessionKey, target string)) {
	c.onReportTarget = fn
}

// SetLastUserActive injects the deployment-wide "when did a human last speak"
// clock that gates the built-in maintenance jobs. Leaving it unset disables the
// gate entirely; see skipIdleBuiltin for why that is the safe default.
func (c *CronChannel) SetLastUserActive(fn func() (time.Time, error)) {
	c.lastUserActive = fn
}

// shouldSkipJob reports whether this fire should be dropped because the job is
// one of the built-ins and no real human has spoken anywhere in this deployment
// for builtinCronQuietWindow.
//
// The built-in jobs exist to digest what humans did: tidyup files their work,
// people-knowledge and world-knowledge run off the conversations. On a
// deployment nobody is using, there is nothing new to digest.
//
// The window is checked GLOBALLY, never per session. These jobs run in their own
// cron:<id> sessions, which have no human by construction, so a per-session
// check would skip all of them forever.
//
// Custom jobs are never gated. They are the user's own schedule, and may push
// reports to people who are not daily chat users.
//
// people-knowledge has two more conditions, its cooldown and a short global idle
// window. The cooldown is checked first because it needs no session scan.
//
// world-knowledge is also skipped while its file is fresh.
//
// Fails OPEN. No injected clock, or a clock that errors, runs the job: a missing
// wiring or an unreadable session tree must not quietly disable maintenance. A
// zero timestamp with no error is different — it means the scan ran and found no
// human at all, which is idle by definition and correctly skips.
func (c *CronChannel) shouldSkipJob(jobID string) bool {
	if !config.IsBuiltinCronJob(jobID) {
		return false
	}
	peopleKnowledge := jobID == config.PeopleKnowledgeJobID
	if peopleKnowledge && time.Since(c.peopleKnowledgeRun()) < peopleKnowledgeCooldown {
		return true
	}
	if jobID == config.WorldKnowledgeJobID && c.worldKnowledgeFresh(time.Now()) {
		logger.Info("cron: skipping world-knowledge, file is still fresh", "maxAgeDays", worldKnowledgeMaxAgeDays)
		return true
	}
	if c.lastUserActive == nil {
		return false
	}
	last, err := c.lastUserActive()
	if err != nil {
		logger.Warn("cron: cannot determine last user activity, running built-in job anyway",
			"id", jobID, "err", err)
		return false
	}
	if peopleKnowledge && (time.Since(last) < peopleKnowledgeIdle || !last.After(c.peopleKnowledgeRun())) {
		return true
	}
	if !last.IsZero() && time.Since(last) < builtinCronQuietWindow {
		return false
	}
	logSkip := logger.Info
	if peopleKnowledge {
		logSkip = logger.Debug // checked every minute
	}
	logSkip("cron: skipping built-in job, no human activity in this deployment",
		"id", jobID,
		"window", builtinCronQuietWindow,
		"lastUserActiveAt", lastActiveLabel(last),
	)
	return true
}

// worldKnowledgeFresh reports whether world_knowledge.md was modified fewer than
// worldKnowledgeMaxAgeDays calendar days ago. Dates are compared rather than
// elapsed hours because the job writes the file some minutes after it fires, so
// by the hour the file would always be just short of the limit. A missing or
// unreadable file is not fresh.
func (c *CronChannel) worldKnowledgeFresh(now time.Time) bool {
	info, err := os.Stat(c.worldKnowledgePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logger.Warn("cron: cannot stat world knowledge file", "err", err)
		}
		return false
	}
	y, m, d := now.Date()
	cutoff := time.Date(y, m, d-worldKnowledgeMaxAgeDays+1, 0, 0, 0, 0, now.Location())
	return !info.ModTime().Before(cutoff)
}

func (c *CronChannel) peopleKnowledgeRun() time.Time {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	return c.peopleKnowledgeLastRun
}

type peopleKnowledgeRunState struct {
	LastRun time.Time `json:"last_run"`
}

func (c *CronChannel) loadPeopleKnowledgeRun() {
	data, err := os.ReadFile(c.peopleKnowledgeRunPath)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var st peopleKnowledgeRunState
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		logger.Warn("cron: cannot read last people-knowledge run", "err", err)
		return
	}
	c.peopleKnowledgeLastRun = st.LastRun
}

// recordPeopleKnowledgeRun starts the cooldown. It is called when the job
// fires, not when its turn finishes, so a failed turn is not retried on the
// next minute.
func (c *CronChannel) recordPeopleKnowledgeRun(now time.Time) {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	c.peopleKnowledgeLastRun = now
	data, err := json.Marshal(peopleKnowledgeRunState{LastRun: now})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(c.peopleKnowledgeRunPath), 0o755)
	}
	if err == nil {
		tmp := c.peopleKnowledgeRunPath + ".tmp"
		if err = os.WriteFile(tmp, append(data, '\n'), 0o644); err == nil {
			err = os.Rename(tmp, c.peopleKnowledgeRunPath)
		}
	}
	if err != nil {
		logger.Warn("cron: cannot persist last people-knowledge run", "err", err)
	}
}

func lastActiveLabel(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339) + " (" + time.Since(t).Round(time.Minute).String() + " ago)"
}

// FindJob looks up a cron job by ID. Returns zero Job and false if the
// scheduler hasn't started or the job doesn't exist.
func (c *CronChannel) FindJob(id string) (cronpkg.Job, bool) {
	if c.scheduler == nil {
		// Scheduler not started yet; check seed jobs as fallback.
		for _, j := range c.seedJobs {
			if j.ID == id {
				return j, true
			}
		}
		return cronpkg.Job{}, false
	}
	return c.scheduler.FindJob(id)
}

// Jobs returns the live job set (persisted + non-overridden seeds). Before the
// scheduler starts only the seeds are known.
func (c *CronChannel) Jobs() []cronpkg.Job {
	if c.scheduler == nil {
		out := make([]cronpkg.Job, 0, len(c.seedJobs))
		for _, j := range c.seedJobs {
			out = append(out, cronpkg.Normalize(j))
		}
		return out
	}
	return c.scheduler.Jobs()
}

// AddJob delegates to the underlying scheduler. Returns whether an existing
// job with the same ID was replaced.
func (c *CronChannel) AddJob(job cronpkg.Job) (bool, error) {
	if c.scheduler == nil {
		return false, fmt.Errorf("cron scheduler not started")
	}
	return c.scheduler.AddJob(job)
}

// RemoveJob delegates to the underlying scheduler.
func (c *CronChannel) RemoveJob(id string) (bool, error) {
	if c.scheduler == nil {
		return false, fmt.Errorf("cron scheduler not started")
	}
	return c.scheduler.RemoveJob(id)
}

func (c *CronChannel) Start(ctx context.Context) error {
	factory := func(job *cronpkg.Job) (string, error) {
		if job == nil {
			return "", nil
		}
		if c.onDirectWake == nil {
			// Fallback: push through Messages() channel (legacy, not expected in normal wiring).
			c.messages <- c.buildMessage(job)
			return "", nil
		}

		jobID := strings.TrimSpace(job.ID)
		if jobID == "" {
			jobID = "job"
		}
		// Gate the built-in maintenance jobs on recent human activity. Checked
		// here rather than at schedule time because the answer changes between
		// the schedule being set and the job firing — the whole point is that a
		// deployment goes quiet while its cron entries stay put.
		if c.shouldSkipJob(jobID) {
			return "", nil
		}
		if jobID == config.PeopleKnowledgeJobID {
			c.recordPeopleKnowledgeRun(time.Now())
		}
		target := strings.TrimSpace(job.WakeSession)
		task := strings.TrimSpace(job.Task)

		if job.DirectWake {
			// Inject mode: must have target session; agent is ignored (preserve target's meta).
			if target == "" {
				logger.Warn("cron: direct_wake without wake_session, skipping", "id", jobID)
				return "", nil
			}
			// Inject mode targets an arbitrary session and the target is never
			// validated, so only the thread knows whether it has a human. On a
			// user-facing target the thread's contentSink routes plain content
			// to the channel user and replaces this label with that sink's own;
			// what remains here is therefore what a NON-user-facing target
			// (cron:/subagent/sibling) sees, where the caller sink drops. This
			// used to assert channel-user delivery unconditionally, which was
			// backwards for every --direct-wake into such a session. The
			// WakeCron action hint carries the conditional form.
			delivery := promptCronInject.Text()
			c.onDirectWake(target, msg.WakeCron, task, "", delivery)
			return "", nil
		}

		// Independent mode: run in cron:<jobID> session with configured agent.
		sessionKey := "cron:" + jobID
		agent := strings.TrimSpace(job.Agent)
		if cronpkg.ReportsToCron(*job) {
			logger.Warn("cron: a job cannot report to a cron session, running without a report", "id", jobID, "wakeSession", target)
			target = ""
		}
		var delivery string
		if target != "" {
			delivery = promptCronIndependentTarget.Render(prompts.Vars{"TARGET": target})
		} else {
			delivery = promptCronIndependentNone.Text()
			logger.Warn("cron: independent mode without wake_session (silent execution)", "id", jobID)
		}
		if c.onReportTarget != nil {
			c.onReportTarget(sessionKey, target)
		}
		c.onDirectWake(sessionKey, msg.WakeCron, task, agent, delivery)
		return "", nil
	}

	sch, err := cronpkg.NewScheduler(c.storePath, factory, c.seedJobs)
	if err != nil {
		return fmt.Errorf("failed to create cron scheduler: %w", err)
	}
	c.scheduler = sch
	if err := c.scheduler.Load(); err != nil {
		return fmt.Errorf("failed to load cron jobs: %w", err)
	}
	c.scheduler.Start()

	// Periodic reload goroutine.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				return
			case <-time.After(time.Minute):
				if err := c.scheduler.Load(); err != nil {
					logger.Warn("failed to reload cron jobs", "err", err)
				}
			}
		}
	}()

	return nil
}

func (c *CronChannel) Stop() error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	if c.scheduler != nil {
		c.scheduler.Stop()
	}
	return nil
}

func (c *CronChannel) Send(_ context.Context, _ *Response) error {
	return nil // no-op: responses go through thread sinks
}

func (c *CronChannel) Messages() <-chan *Message {
	return c.messages
}

func (c *CronChannel) buildMessage(job *cronpkg.Job) *Message {
	jobID := "job"
	if job != nil && strings.TrimSpace(job.ID) != "" {
		jobID = strings.TrimSpace(job.ID)
	}

	suffix := thread.RandomHex(4)
	if suffix == "" {
		suffix = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	msgID := fmt.Sprintf("cron-%s-%s", jobID, suffix)

	text := buildCronStartMessage(job)
	if job != nil && strings.TrimSpace(job.Task) != "" {
		task := strings.TrimSpace(job.Task)
		if text != "" {
			text += "\n\n" + task
		} else {
			text = task
		}
	}

	metadata := map[string]string{
		"job_id": jobID,
	}
	if job != nil {
		metadata["agent"] = strings.TrimSpace(job.Agent)
		metadata["task"] = strings.TrimSpace(job.Task)
		metadata["wake_session"] = strings.TrimSpace(job.WakeSession)
	}

	return &Message{
		ID:        msgID,
		ChannelID: "cron:" + jobID,
		Text:      text,
		Metadata:  metadata,
	}
}

func buildCronStartMessage(job *cronpkg.Job) string {
	if job == nil {
		return msg.BuildSystemMessage("cron", nil, "scheduled cron task triggered")
	}

	atTime := ""
	if job.AtTime != nil {
		atTime = job.AtTime.UTC().Format(time.RFC3339)
	}

	return msg.BuildSystemMessage("cron", map[string]string{
		"id":           strings.TrimSpace(job.ID),
		"kind":         strings.TrimSpace(job.Kind),
		"expr":         strings.TrimSpace(job.Expr),
		"at_time":      atTime,
		"task":         strings.TrimSpace(job.Task),
		"agent":        strings.TrimSpace(job.Agent),
		"wake_session": strings.TrimSpace(job.WakeSession),
		"created_at":   job.CreatedAt.UTC().Format(time.RFC3339),
	}, "scheduled cron task triggered")
}

// `delivery` labels of cron wakes. The text lives in
// prompts/templates/delivery/.
var (
	promptCronInject            = prompts.Declare("delivery/cron-inject", prompts.OneLine())
	promptCronIndependentTarget = prompts.Declare("delivery/cron-independent-target", prompts.OneLine(), prompts.WithVars("TARGET"))
	promptCronIndependentNone   = prompts.Declare("delivery/cron-independent-none", prompts.OneLine())
)
