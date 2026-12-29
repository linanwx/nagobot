package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/linanwx/nagobot/auth"
	"github.com/linanwx/nagobot/channel"
	"github.com/linanwx/nagobot/config"
	cronpkg "github.com/linanwx/nagobot/cron"
	"github.com/linanwx/nagobot/logger"
	"github.com/linanwx/nagobot/monitor"
	"github.com/linanwx/nagobot/obs"
	"github.com/linanwx/nagobot/session"
	"github.com/linanwx/nagobot/thread"
	"github.com/linanwx/nagobot/tools"
	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start nagobot as a background service",
	Long: `Start nagobot as a long-running daemon that listens on multiple channels.
A unix socket is always started for CLI client connections (nagobot cli).

Supported channels:
  - telegram: Telegram bot
  - feishu: Feishu (Lark) bot
  - discord: Discord bot
  - web: Browser chat UI (http + websocket)
  - wecom: WeCom (WeChat Work) AI Bot

Examples:
  nagobot serve              # Start all configured channels
  nagobot serve --telegram   # Start with Telegram bot only
  nagobot serve --discord    # Start with Discord bot only
  nagobot serve --wecom      # Start with WeCom bot only
  nagobot serve --web        # Start Web chat channel only`,
	RunE: runServe,
}

var (
	serveTelegram bool
	serveFeishu   bool
	serveDiscord  bool
	serveWeb      bool
	serveWeCom    bool
)

const serveShutdownForceTimeout = 10 * time.Second

func init() {
	serveCmd.Flags().BoolVar(&serveTelegram, "telegram", false, "Enable Telegram bot channel")
	serveCmd.Flags().BoolVar(&serveFeishu, "feishu", false, "Enable Feishu (Lark) bot channel")
	serveCmd.Flags().BoolVar(&serveDiscord, "discord", false, "Enable Discord bot channel")
	serveCmd.Flags().BoolVar(&serveWeb, "web", false, "Enable Web chat channel")
	serveCmd.Flags().BoolVar(&serveWeCom, "wecom", false, "Enable WeCom bot channel")
	rootCmd.AddCommand(serveCmd)
}

func runServe(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	workspace, err := cfg.WorkspacePath()
	if err != nil {
		return fmt.Errorf("failed to get workspace: %w", err)
	}
	installBinary(workspace)

	threadMgr, searchHealthChecker, fetchHealthChecker, err := buildThreadManager(cfg, true)
	if err != nil {
		return err
	}

	// Web auth manager: person registry, login codes, passkeys, and the
	// channel-identity dictionary the dispatcher feeds. Fail-fast: a broken
	// store must not silently disable auth.
	authMgr, err := auth.NewManager(filepath.Join(workspace, "system"), cfg)
	if err != nil {
		return fmt.Errorf("failed to init web auth: %w", err)
	}

	chManager := channel.NewManager()
	chManager.WorkspaceFn = func() string { return workspace }

	// Socket channel is always started for CLI client connections.
	socketPath, err := config.SocketPath()
	if err != nil {
		return fmt.Errorf("failed to get socket path: %w", err)
	}
	socketCh := channel.NewSocketChannel(socketPath)
	chManager.Register(socketCh)

	// Heartbeat scheduler (created early so RPC can reference it).
	hbScheduler := newHeartbeatScheduler(threadMgr, func() *config.Config {
		c, _ := config.Load()
		return c
	})

	// shutdownCh allows the RPC "shutdown" method to trigger graceful shutdown.
	shutdownCh := make(chan struct{})

	// Updater for RPC-driven self-update.
	srvUpdater := &updater{}

	// Cron channel (created early so RPC can reference it). All cron store
	// WRITES go through this scheduler via RPC — CLI processes must not write
	// cron.jsonl directly, because concurrent read-modify-writes clobber each
	// other (two dreams running set-at in the same second silently erased one
	// job on 2026-07-15). The scheduler mutex is the single writer.
	cronCh := channel.NewCronChannel(cfg)

	// Wire RPC handler so CLI commands can query the running serve process.
	socketCh.SetRPCHandler(func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "cron.upsert":
			var job cronpkg.Job
			if err := json.Unmarshal(params, &job); err != nil {
				return nil, fmt.Errorf("parse params: %w", err)
			}
			updated, err := cronCh.AddJob(job)
			if err != nil {
				return nil, err
			}
			return cronUpsertResponse{Updated: updated}, nil
		case "cron.remove":
			var p cronRemoveParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("parse params: %w", err)
			}
			resp := cronRemoveResponse{Removed: map[string]bool{}}
			for _, id := range p.IDs {
				removed, err := cronCh.RemoveJob(id)
				if err != nil {
					return nil, err
				}
				resp.Removed[id] = removed
			}
			return resp, nil
		case "update.start":
			var p updateStartParams
			_ = json.Unmarshal(params, &p)
			accepted, reason := srvUpdater.Start(p.Pre)
			return updateStartResponse{Accepted: accepted, Reason: reason, Current: Version}, nil
		case "update.status":
			return srvUpdater.Status(), nil
		case "sessions.list":
			var p listSessionsOpts
			_ = json.Unmarshal(params, &p)
			if p.Days == 0 {
				p.Days = 2
			}
			latestCfg, err := config.Load()
			if err != nil {
				return nil, fmt.Errorf("load config: %w", err)
			}
			output, err := collectSessions(latestCfg, p)
			if err != nil {
				return nil, err
			}
			enrichWithThreads(output, threadMgr.ListThreads())
			return output, nil
		case "heartbeat.status":
			return hbScheduler.Status(), nil
		case "auth.loginlink":
			link, expires := authMgr.MintLoginLink()
			return loginLinkResponse{Link: link, Expires: expires}, nil
		case "auth.sendkey.create":
			var p sendKeyParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("parse params: %w", err)
			}
			key := strings.TrimSpace(p.Session)
			// Typo protection: a key bound to a misspelled session would post
			// into a brand-new empty session that nothing delivers from.
			if _, err := os.Stat(filepath.Join(threadMgr.SessionDir(key), "session.jsonl")); err != nil {
				return nil, fmt.Errorf("session %q does not exist", key)
			}
			raw, err := authMgr.MintSendKey(p.User, key)
			if err != nil {
				return nil, err
			}
			return sendKeyCreateResponse{Key: raw, User: p.User, Session: key}, nil
		case "auth.sendkey.revoke":
			var p sendKeyParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("parse params: %w", err)
			}
			n, err := authMgr.RevokeSendKeys(p.User, p.Session)
			if err != nil {
				return nil, err
			}
			return sendKeyRevokeResponse{Removed: n}, nil
		case "session.stop":
			var p sessionStopParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, fmt.Errorf("parse params: %w", err)
			}
			note, err := threadMgr.StopSession(p.SessionKey)
			if err != nil {
				return nil, err
			}
			return sessionStopResponse{SessionKey: p.SessionKey, Note: note}, nil
		case "shutdown":
			go func() {
				// Small delay so the RPC response is sent before shutdown.
				time.Sleep(100 * time.Millisecond)
				select {
				case <-shutdownCh:
					// Already closed.
				default:
					close(shutdownCh)
				}
			}()
			return "shutting down", nil
		default:
			return nil, fmt.Errorf("unknown method: %s", method)
		}
	})

	targets, err := resolveServeTargets(cmd)
	if err != nil {
		return err
	}

	if targets.web {
		chManager.Register(channel.NewWebChannel(cfg, authMgr))
	}
	if targets.telegram {
		chManager.Register(channel.NewTelegramChannel(cfg))
	}
	if targets.feishu {
		chManager.Register(channel.NewFeishuChannel(cfg))
	}
	if targets.discord {
		chManager.Register(channel.NewDiscordChannel(cfg))
	}
	if targets.wecom {
		chManager.Register(channel.NewWeComChannel(cfg))
	}
	chManager.Register(cronCh)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Set default agent/sink factories: resolve fallback agent and sink per session key.
	threadMgr.SetDefaultAgentFor(buildDefaultAgentFor(threadMgr))
	sessionsDir, _ := cfg.SessionsDir()
	threadMgr.SetDefaultSinkFor(buildDefaultSinkFor(chManager, cfg, sessionsDir, threadMgr, cronCh.FindJob))

	// Wire system prompt and context budget lookups for the web dashboard.
	if ch, ok := chManager.Get("web"); ok {
		if webCh, ok := ch.(*channel.WebChannel); ok {
			webCh.SetSystemPromptFn(threadMgr.SystemPrompt)
			webCh.SetToolDefsFn(threadMgr.ToolDefs)
			webCh.SetContextUsageFn(threadMgr.ContextUsage)
			webCh.SetSkillsFn(threadMgr.Skills)
			webCh.SetQuoteFn(threadMgr.Quote)
			webCh.SetPinFn(threadMgr.Pin)
			webCh.SetCronJobsFn(cronCh.Jobs)
		}
	}

	// Wire cron fires: every cron tick invokes this callback. The caller is the
	// scheduler, so a reply to it is dropped. An independent-mode turn's result
	// stays in its cron:<ID> session, and the job's wake_session is notified when
	// the turn ends.
	// The built-in maintenance jobs (tidyup / world-knowledge / people-knowledge)
	// only fire when a real human has spoken somewhere in the past 24h. This is
	// the scan that answers that; the gate itself lives in channel/cron.go.
	//
	// Days:2 is deliberately just over the 24h window rather than large: the only
	// question is "within 24h or not", and anything inside that window is always
	// retained by a 2-day filter. Scanning further back would cost more for an
	// answer that cannot change. UserOnly drops sessions with no real user
	// message at all, which is exactly the set this must ignore.
	// people-knowledge additionally uses it for its 15-minute idle check.
	cronCh.SetLastUserActive(func() (time.Time, error) {
		latestCfg, err := config.Load()
		if err != nil {
			return time.Time{}, fmt.Errorf("load config: %w", err)
		}
		out, err := collectSessions(latestCfg, listSessionsOpts{Days: 2, UserOnly: true})
		if err != nil {
			return time.Time{}, fmt.Errorf("scan sessions: %w", err)
		}
		var newest time.Time
		for _, s := range out.Sessions {
			if s.LastUserActiveAt == nil {
				continue
			}
			t, err := time.Parse(time.RFC3339, *s.LastUserActiveAt)
			if err != nil {
				continue
			}
			if t.After(newest) {
				newest = t
			}
		}
		return newest, nil
	})

	cronCh.SetReportTarget(threadMgr.SetCronReportTarget)
	cronCh.SetDirectWake(func(sessionKey string, source thread.WakeSource, message, agentName, deliveryLabel string) {
		dropSink := thread.SessionSink{
			Label: deliveryLabel,
			Send: func(_ context.Context, response string) error {
				if strings.TrimSpace(response) != "" {
					logger.Debug("cron: caller output dropped",
						"session", sessionKey, "bytes", len(response))
				}
				return nil
			},
		}
		threadMgr.Wake(sessionKey, &thread.WakeMessage{
			Source:     source,
			Message:    message,
			AgentName:  agentName,
			CallerSink: dropSink,
		})
	})

	// Register shared tools.
	threadMgr.RegisterTool(tools.NewCheckSessionTool(threadMgr))

	// Reload the sessions that were active just before the restart, so idle
	// compression still reaches them. Before any channel can deliver a message.
	threadMgr.LoadRecentSessions(sessionsDir)

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	installShutdownHandler(sigChan, shutdownCh, cancel, os.Exit, serveShutdownForceTimeout)

	logger.Info("nagobot is running. Press Ctrl+C to stop.")

	if err := chManager.StartAll(ctx); err != nil {
		return fmt.Errorf("failed to start channels: %w", err)
	}

	// Start thread manager run loop in background.
	go threadMgr.Run(ctx)

	// Resume interrupted sessions: scan immediately, send wakes after 15s delay
	// to let channels stabilize (so defaultSink can deliver).
	go func() {
		sessionsDir, err := cfg.SessionsDir()
		if err != nil {
			logger.Error("resume: failed to get sessions dir", "err", err)
			return
		}
		candidates := scanInterruptedSessions(sessionsDir)
		if len(candidates) == 0 {
			return
		}
		select {
		case <-time.After(15 * time.Second):
			sendResumeWakes(threadMgr, candidates)
		case <-ctx.Done():
		}
	}()

	// Start heartbeat scheduler (created above near RPC handler).
	go hbScheduler.run(ctx)

	// Start progress scanner: reports long-running child sessions' progress to
	// their user-facing ancestor (the main thread) without touching the child,
	// and reports the END of every dispatched child's turn to the session that
	// dispatched it. The turn-end report is how a subagent's result comes back.
	progressScanner := thread.NewProgressScanner(threadMgr)
	threadMgr.SetTurnEndHook(progressScanner.ReportTurnEnd)
	go progressScanner.Run(ctx)

	// Set up search/fetch health persistence (passive recording, no active probing).
	searchHealthChecker.SetPersistPath(filepath.Join(workspace, "system", "search-health.json"))
	fetchHealthChecker.SetPersistPath(filepath.Join(workspace, "system", "fetch-health.json"))

	// Start background balance poller.
	balanceCachePath := filepath.Join(workspace, "system", "balance-cache.json")
	metricsDir := filepath.Join(workspace, "metrics")
	balanceCheckers := buildBalanceCheckers(cfg, metricsDir)
	go monitor.RunBalancePoller(ctx, 5*time.Minute, balanceCachePath, balanceCheckers)

	// Dispatcher reads from channels and dispatches to threads.
	dispatcher := NewDispatcher(chManager, threadMgr, cfg)
	dispatcher.authMgr = authMgr

	// Hot-reload: periodically check config for new/removed channel tokens.
	go refreshChannelsLoop(ctx, chManager, dispatcher)

	dispatcher.Run(ctx)

	threadMgr.Shutdown()

	// After the threads stop, so the last turn's spans are in the batch, and on
	// a fresh context because ctx is already cancelled by the time we get here.
	flushCtx, flushCancel := context.WithTimeout(context.Background(), 5*time.Second)
	obs.Shutdown(flushCtx)
	flushCancel()

	if err := chManager.StopAll(); err != nil {
		logger.Error("error stopping channels", "err", err)
	}

	logger.Info("nagobot service stopped")
	return nil
}

func installShutdownHandler(sigChan <-chan os.Signal, shutdownCh <-chan struct{}, cancel context.CancelFunc, forceExit func(int), forceAfter time.Duration) {
	go func() {
		select {
		case <-sigChan:
			logger.Info("shutdown signal received")
		case <-shutdownCh:
			logger.Info("shutdown requested via RPC")
		}
		cancel()

		timer := time.NewTimer(forceAfter)
		defer timer.Stop()

		select {
		case <-sigChan:
			logger.Warn("second shutdown signal received, forcing exit")
			forceExit(1)
		case <-timer.C:
			logger.Warn("shutdown timed out, forcing exit", "timeout", forceAfter)
			forceExit(1)
		}
	}()
}

// buildDefaultAgentFor returns a factory that resolves the default agent name for a given session key.
// Always returns a non-empty name: the persisted agent from meta.json if set, otherwise "soul".
func buildDefaultAgentFor(mgr *thread.Manager) func(string) string {
	return func(sessionKey string) string {
		if name := session.MetaAgent(mgr.SessionDir(sessionKey)); name != "" {
			return name
		}
		return "soul"
	}
}

// readSessionMeta loads meta.json from the session directory.
func readSessionMeta(sessionsDir, sessionKey string) session.Meta {
	return session.ReadMeta(session.SessionDir(sessionsDir, sessionKey))
}

func isDiscordSnowflake(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func internalDiscordSink(sessionKey string) thread.SinkSet {
	return thread.NewSinks(thread.SessionSink{
		Channel: "discord",
		Label:   "internal discord session - result will not be delivered",
		Send: func(_ context.Context, response string) error {
			if strings.TrimSpace(response) != "" {
				logger.Debug("internal discord default sink dropped", "session", sessionKey, "bytes", len(response))
			}
			return nil
		},
	})
}

// buildDefaultSinkFor returns a factory that resolves the fallback sinks for a
// given session key: the channel the session lives on, plus the web mirror for
// any browser watching it.
func buildDefaultSinkFor(chMgr *channel.Manager, cfg *config.Config, sessionsDir string, threadMgr *thread.Manager, cronJobFn func(string) (cronpkg.Job, bool)) func(string) thread.SinkSet {
	channelSink := buildDefaultChannelSinkFor(chMgr, cfg, sessionsDir, threadMgr, cronJobFn)
	return func(sessionKey string) thread.SinkSet {
		// Internal sibling sessions ({key}:quote, :pin, :imagepreview, …) have no
		// destination of their own: their whole output is a value handed back to
		// the caller via OnComplete, not speech. An empty set is the honest
		// answer, and it is load-bearing now that a wake's sinks are unioned OVER
		// this set rather than replacing it — the web: prefix branch below would
		// otherwise hand `web:abc:quote` a web sink, find no page bound to that
		// key, and fall through to a broadcast push of "created pins/foo.md".
		if session.IsInternalSiblingSession(sessionKey) {
			return thread.SinkSet{}
		}
		set := channelSink(sessionKey)
		observer, ok := webObserverSink(chMgr, sessionKey)
		if !ok {
			return set
		}
		return set.With(observer)
	}
}

// buildDefaultChannelSinkFor resolves the one sink that belongs to the channel
// a session lives on. Kept separate from the mirror so each branch below stays a
// straight session-key → channel mapping.
func buildDefaultChannelSinkFor(chMgr *channel.Manager, cfg *config.Config, sessionsDir string, threadMgr *thread.Manager, cronJobFn func(string) (cronpkg.Job, bool)) func(string) thread.SinkSet {
	return func(sessionKey string) thread.SinkSet {
		// Child threads (subagent :threads: and fork :fork:) have no human of
		// their own, and their content is NOT forwarded anywhere: a child's
		// final reply stays in its own session. When its turn ends, the
		// progress scanner reports that as an event to the session that
		// dispatched it, which reads the result from the child's session file
		// (ProgressScanner.ReportTurnEnd). The sink exists only so the wake's
		// `delivery` field tells the child the truth about where its words go.
		//
		// Forks need this branch as much as subagents: without it a
		// channel-prefixed fork like telegram:123:fork:x falls through to the
		// telegram: prefix below and is handed a sink addressed to a telegram
		// user literally named "123:fork:x".
		if parentKey, ok := session.ImmediateParentKey(sessionKey); ok {
			return thread.NewSinks(thread.SessionSink{
				Label: "your final reply stays in your own session; when this turn ends, " + parentKey + " (the session that dispatched you) is notified and reads it from your session file",
				Send: func(_ context.Context, response string) error {
					if strings.TrimSpace(response) != "" {
						logger.Debug("child default sink: content kept in session only", "session", sessionKey, "bytes", len(response))
					}
					return nil
				},
			})
		}

		// Cron sessions: defaultSink drops. Cron fires always attach an
		// explicit per-wake Sink via onDirectWake callback, so this fallback
		// only matters for wakes that target cron:<ID> from other sources
		// (rare — typically only dispatch(to=session, session_key="cron:...")).
		if strings.HasPrefix(sessionKey, "cron:") {
			return thread.NewSinks(thread.SessionSink{
				Label: "your final reply stays in this cron session; if the job has a report session, it is notified when this turn ends and reads it",
				Send: func(_ context.Context, response string) error {
					if strings.TrimSpace(response) != "" {
						logger.Debug("cron default sink dropped", "session", sessionKey, "bytes", len(response))
					}
					return nil
				},
			})
		}

		// telegram:{chatID} or telegram:{userID} → send to that chat.
		if strings.HasPrefix(sessionKey, "telegram:") {
			userID := strings.TrimPrefix(sessionKey, "telegram:")
			if userID != "" {
				return thread.NewSinks(thread.SessionSink{
					Channel: "telegram",
					Label:   "your response will be sent to telegram user " + userID,
					Send: func(ctx context.Context, response string) error {
						if strings.TrimSpace(response) == "" {
							return nil
						}
						return chMgr.SendTo(ctx, "telegram", response, userID)
					},
				}.Chunked())
			}
		}

		// feishu:{openID} → send to that user via feishu P2P.
		if strings.HasPrefix(sessionKey, "feishu:") {
			openID := strings.TrimPrefix(sessionKey, "feishu:")
			if openID != "" {
				return thread.NewSinks(thread.SessionSink{
					Channel: "feishu",
					Label:   "your response will be sent to feishu user " + openID,
					Send: func(ctx context.Context, response string) error {
						if strings.TrimSpace(response) == "" {
							return nil
						}
						return chMgr.SendTo(ctx, "feishu", response, "p2p:"+openID)
					},
				}.Chunked())
			}
		}

		// discord:{channelOrUserID} → check channel.json for DM routing, fallback to raw ID.
		if strings.HasPrefix(sessionKey, "discord:") {
			channelID := strings.TrimPrefix(sessionKey, "discord:")
			if !isDiscordSnowflake(channelID) {
				return internalDiscordSink(sessionKey)
			}
			replyTo := channelID
			if r := readSessionMeta(sessionsDir, sessionKey); r.DiscordDM != nil && r.DiscordDM.ReplyTo != "" {
				replyTo = r.DiscordDM.ReplyTo
			}
			return thread.NewSinks(thread.SessionSink{
				Channel: "discord",
				Label:   "your response will be sent to discord channel " + channelID,
				Send: func(ctx context.Context, response string) error {
					if strings.TrimSpace(response) == "" {
						return nil
					}
					return chMgr.SendTo(ctx, "discord", response, replyTo)
				},
			}.Chunked())
		}

		// wecom:{userID} or wecom:group:{chatID} → send to that user/group.
		if strings.HasPrefix(sessionKey, "wecom:") {
			target := strings.TrimPrefix(sessionKey, "wecom:")
			if target != "" {
				label := "your response will be sent to wecom user " + target
				if strings.HasPrefix(target, "group:") {
					label = "your response will be sent to wecom group " + strings.TrimPrefix(target, "group:")
				}
				return thread.NewSinks(thread.SessionSink{
					Channel: "wecom",
					Label:   label,
					Send: func(ctx context.Context, response string) error {
						if strings.TrimSpace(response) == "" {
							return nil
						}
						return chMgr.SendResponse(ctx, "wecom", &channel.Response{
							Text:    response,
							ReplyTo: target,
						})
					},
				}.Chunked())
			}
		}

		// web:{id} (browser-created sessions) → deliver to the bound browser
		// client; the web channel falls back to Web Push when none is
		// connected, so sinkless wakes (cross-session dispatch, cron) can
		// still reach the user.
		//
		// This sink registers Stream as well as Send, and that is load-bearing:
		// a `web:` session is the ONE session type the web observer mirror
		// deliberately skips (observableSession excludes the prefix), so if
		// this branch does not supply the live mode, nothing does. Any turn
		// whose wake carries no inbound sink of its own — a subagent reporting
		// back, a cron inject, a peer dispatch — then resolved to a set with
		// HasStream() == false, and the page received NOTHING for that turn:
		// not the deltas, and not the authoritative `message` frames either,
		// because emitStreamMessage gates on HasStream. The client only ever
		// caught up on its next resync (tab-visible / reconnect), since the
		// dead-turn failsafe is not armed once a previous turn ended cleanly.
		//
		// Union deduplicates by Channel, so a message that ARRIVED from a
		// browser still uses the dispatcher's inbound web sink (which carries
		// this turn's chat.jsonl buffer) and nothing is delivered twice. Send
		// keeps SendResponse rather than the observer's silent Observe,
		// because these are exactly the turns nobody is watching — the Web
		// Push fallback is the point.
		if strings.HasPrefix(sessionKey, "web:") {
			pipe := thread.NewStreamPipe(func(ev thread.StreamEvent) {
				ctx, cancel := context.WithTimeout(context.Background(), webStreamTimeout)
				defer cancel()
				if err := chMgr.StreamTo(ctx, "web", sessionKey, ev); err != nil {
					logger.Debug("web session stream failed", "session", sessionKey, "err", err)
				}
			})
			return thread.NewSinks(thread.SessionSink{
				Channel: "web",
				Label:   "your response will be sent to the web client for session " + sessionKey,
				Send: func(ctx context.Context, response string) error {
					if strings.TrimSpace(response) == "" {
						return nil
					}
					// Flush before the authoritative send, same ordering rule
					// the dispatcher's inbound web sink follows: a final
					// response must never be overtaken by stale deltas.
					pipe.Flush()
					return chMgr.SendResponse(ctx, "web", &channel.Response{
						Text:    response,
						ReplyTo: sessionKey,
					})
				},
				Stream: pipe.Push,
			})
		}

		// "cli" → socket channel.
		if sessionKey == "cli" {
			if _, ok := chMgr.Get("socket"); ok {
				return thread.NewSinks(thread.SessionSink{
					Channel: "socket",
					Label:   "your response will be sent to the CLI client via socket",
					Send: func(ctx context.Context, response string) error {
						if strings.TrimSpace(response) == "" {
							return nil
						}
						return chMgr.SendTo(ctx, "socket", response, "")
					},
				}.Chunked())
			}
		}

		return thread.SinkSet{}
	}
}

type serveTargets struct {
	telegram, feishu, discord, web, wecom bool
}

func resolveServeTargets(cmd *cobra.Command) (serveTargets, error) {
	if cmd == nil {
		return serveTargets{}, fmt.Errorf("serve command is nil")
	}
	flags := cmd.Flags()
	telegramChanged := flags.Changed("telegram")
	feishuChanged := flags.Changed("feishu")
	discordChanged := flags.Changed("discord")
	webChanged := flags.Changed("web")
	wecomChanged := flags.Changed("wecom")

	// No explicit channel flags -> default to all channels.
	if !telegramChanged && !feishuChanged && !discordChanged && !webChanged && !wecomChanged {
		return serveTargets{true, true, true, true, true}, nil
	}

	// Any explicit channel flag -> use explicit switches only.
	var t serveTargets
	if telegramChanged {
		t.telegram = serveTelegram
	}
	if feishuChanged {
		t.feishu = serveFeishu
	}
	if discordChanged {
		t.discord = serveDiscord
	}
	if webChanged {
		t.web = serveWeb
	}
	if wecomChanged {
		t.wecom = serveWeCom
	}

	if !t.telegram && !t.feishu && !t.discord && !t.web && !t.wecom {
		return serveTargets{}, fmt.Errorf("no channels enabled; use --telegram, --feishu, --discord, --web, or --wecom")
	}
	return t, nil
}

// refreshChannelsLoop periodically checks config for new channel tokens and
// dynamically starts/stops channels without restarting the service.
func refreshChannelsLoop(ctx context.Context, chMgr *channel.Manager, dispatcher *Dispatcher) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refreshChannels(ctx, chMgr, dispatcher)
		}
	}
}

// channelSpec describes a dynamically loadable channel.
type channelSpec struct {
	name     string
	hasToken func(*config.Config) bool
	newCh    func(*config.Config) channel.Channel
}

var dynamicChannels = []channelSpec{
	{"telegram", func(c *config.Config) bool { return c.GetTelegramToken() != "" }, func(c *config.Config) channel.Channel { return channel.NewTelegramChannel(c) }},
	{"discord", func(c *config.Config) bool { return c.GetDiscordToken() != "" }, func(c *config.Config) channel.Channel { return channel.NewDiscordChannel(c) }},
	{"feishu", func(c *config.Config) bool { return c.GetFeishuAppID() != "" }, func(c *config.Config) channel.Channel { return channel.NewFeishuChannel(c) }},
	{"wecom", func(c *config.Config) bool { return c.GetWeComBotID() != "" }, func(c *config.Config) channel.Channel { return channel.NewWeComChannel(c) }},
}

func refreshChannels(ctx context.Context, chMgr *channel.Manager, dispatcher *Dispatcher) {
	cfg, err := config.Load()
	if err != nil {
		return
	}

	for _, spec := range dynamicChannels {
		registered := chMgr.Has(spec.name)
		configured := spec.hasToken(cfg)

		// Push config updates to running channels.
		if configured && registered {
			if ch, ok := chMgr.Get(spec.name); ok {
				if rc, ok := ch.(channel.Reconfigurable); ok {
					rc.Reconfigure(cfg)
				}
			}
			continue
		}

		if configured && !registered {
			ch := spec.newCh(cfg)
			if ch == nil {
				continue
			}
			if err := ch.Start(ctx); err != nil {
				logger.Warn("hot-reload: failed to start channel", "channel", spec.name, "err", err)
				continue
			}
			chMgr.Register(ch)
			dispatcher.StartDispatching(ch)
			logger.Info("hot-reload: channel started", "channel", spec.name)
		}
	}
}

// installBinary copies the running executable to workspace/bin/nagobot.
// Skips the copy if the destination already has the same file size.
func installBinary(workspace string) {
	exe, err := os.Executable()
	if err != nil {
		logger.Warn("failed to resolve executable path, skipping binary install", "err", err)
		return
	}
	binDir := filepath.Join(workspace, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		logger.Warn("failed to create bin directory", "err", err)
		return
	}
	dest := filepath.Join(binDir, "nagobot")

	// Skip if same size and not older than the source.
	srcInfo, err := os.Stat(exe)
	if err != nil {
		logger.Warn("failed to stat executable", "err", err)
		return
	}
	if dstInfo, err := os.Stat(dest); err == nil &&
		dstInfo.Size() == srcInfo.Size() &&
		!dstInfo.ModTime().Before(srcInfo.ModTime()) {
		return
	}

	src, err := os.Open(exe)
	if err != nil {
		logger.Warn("failed to open executable for copy", "err", err)
		return
	}
	defer src.Close()

	dst, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		logger.Warn("failed to create bin/nagobot", "err", err)
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, src); err != nil {
		logger.Warn("failed to copy executable", "err", err)
		return
	}
	logger.Info("installed binary", "path", dest)
}
