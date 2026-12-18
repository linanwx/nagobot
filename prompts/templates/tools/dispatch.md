---
note: "dispatch tool. The `to` enum is derived in tools/dispatch.go and is not text here. The body is the tool description; `params` are the parameter descriptions by dotted path. Types, enums and required lists stay in code."
params:
  sends: "List of dispatch entries. Empty or omitted (dispatch({}) called alone) silently ends the turn."
  sends.body: "Message body delivered to the target. For to=session it is a wake instruction processed by the target's AI — write it as a directive to that AI, NOT as verbatim text for that session's human."
  sends.params: "Target-specific options (string values). Include only keys your target needs; leave empty for caller:session. For {{TASK_ID_TARGETS}}: task_id (required, [a-z0-9_-]+; reuse to wake/steer an existing child); agent (template name, omit for default — never pass \"default\"); provider+model (optional override, must be set together; list valid pairs via `set-model --list-fallback`); executor (leave empty: the configured routing decides; {{EXECUTORS}}; fixed at task_id creation — use a new task_id to switch; external executors ignore provider and take their own model id); cwd (absolute working dir for an external executor within its allowed roots, or empty for a private scratch dir). For to=session: EITHER session_key (exact key of an existing session) OR channel+user_id (channel: discord/feishu/telegram/wecom; user_id: native recipient id, e.g. wecom \"group:<chatid>\"; creates session if missing)."
  sends.to: "Target kind."
---
Asynchronous routing tool for reaching OTHER agents and sessions. Never use it to reply to your own human — write ordinary reply text instead (there is no `to=user`).

Every send fires immediately and your turn continues (never waits or polls). When a `subagent` or `subagent_fork` ends its turn, you receive a `progress` wake with a summary and the `read-session` command to inspect its result.

Targets (`sends[].to`):
- `caller:session`: reply to the peer session that woke you (valid only when `caller_session_key` is present in wake YAML).
- `subagent`: spawn a child thread, or wake/steer an existing one by reusing `task_id`.
- `subagent_fork`: same as `subagent`, inheriting your stripped conversation history.
- `session`: wake another session's AI (by `session_key`, or by `channel` + `user_id`). The body is an instruction to that AI, not verbatim text for its human.
- `resume`: end this turn and start a new turn in this session whose task is the body. Use it after compressing the context. Takes `body` only, as the only send.

Special rules:
- If you are a dispatched `subagent` or `subagent_fork`, your final reply text IS your result (the parent reads it on `turn_ended`). You do not need `caller:session` except for mid-work messages.
- `dispatch({})` (empty sends, sole tool call in the message) silently ends the turn without delivering anything. Use it on maintenance/progress turns with nothing worth reporting; if a cross-session wake looks misrouted, reply with `caller:session` instead of dropping it silently.
- On validation error nothing is sent: fix and retry. For delayed or scheduled wakes, use the `manage-cron` skill (dispatch has no delay parameter).
