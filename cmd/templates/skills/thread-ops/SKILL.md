---
name: thread-ops
description: Use when you need to interact with other threads or manage thread lifecycle. Covers dispatching work to subagents / forks / existing sessions via a single primitive, inspecting session state by key, scheduling a delayed self-wake (via the manage-cron set-at --direct-wake job), and running health diagnostics across all active threads.
---
# Thread Operations

Threads bind a session to an agent, run one turn at a time from a wake queue, and deliver output according to the wake source. For full `dispatch` routing rules and `progress` wake handling, see your system prompt and `dispatch-guide`.

## Tools & CLI Reference

### `dispatch` quick example

```
tool_call: dispatch(sends=[
  {"to": "caller:session", "body": "> Re: \"...\"\nI'll look into this and get back to you."},
  {"to": "subagent", "params": {"agent": "search", "task_id": "find-news"}, "body": "Search for recent news about X"},
  {"to": "subagent_fork", "params": {"agent": "general", "task_id": "hypo-a"}, "body": "Explore hypothesis A from current discussion"},
  {"to": "session", "params": {"session_key": "telegram:12345"}, "body": "Ping: report is ready"}
])
```

- Generated child session keys: `{current}:threads:{task_id}` (`subagent`) and `{current}:fork:{task_id}` (`subagent_fork` — note `:fork:`, not `:subagent_fork:`).
- Reusing a `task_id` wakes or steers the existing child (`resumed` in the tool result).
- `params.channel` + `params.user_id` on `to=session` creates the session if missing (`created` in the result) — use this for first contact.

### `check_session`

Inspect a session by key (disk stats + in-memory thread state when active).

```
tool_call: check_session(session_key="cli:threads:find-news")
```

- `exists=false, thread_active=false` → session does not exist.
- `exists=true, thread_active=false` → session on disk, no thread loaded.
- `thread_active=true` → thread in memory (`thread_state`, `thread_iterations`, `thread_current_tool`, `thread_elapsed_sec`).

Do **not** poll with `check_session` — child turn endings arrive automatically via `progress` (`event: turn_ended`). Use it to diagnose a stalled child or check whether a `task_id` exists.

### Stopping a child session (soft stop)

When a child is looping or going down the wrong path and steering with the same `task_id` is not enough, wind it down via CLI:

```
exec: {{WORKSPACE}}/bin/nagobot stop-session <child-session-key>
```

e.g. `{{WORKSPACE}}/bin/nagobot stop-session cli:threads:find-news`.

- **Soft stop at next iteration boundary**: an in-flight tool or LLM call finishes first, then the child is told to end immediately with `dispatch({})`.
- **No hard cancel**: session history stays valid; an `event: turn_ended` notice still arrives (treat it as stopped, not as a result).
- **Errors if not running**: if no thread is loaded for the key, nothing needs stopping.

### `health`

List all active threads (`all_threads`) and runtime status (provider/model, sessions, channels, cron, memory).

```
tool_call: health()
```

## Common Patterns

### Delegate to a subagent and inspect the result
```
1. dispatch(sends=[{to: "subagent", params: {agent: "search", task_id: "find-x"}, body: "Find information about X"}])
2. Tell your human what you started and end the turn.
3. On `source: progress` with `event: turn_ended`, read the child's output:
   exec: {{WORKSPACE}}/bin/nagobot read-session cli:threads:find-x --tail 1 --full
4. Wait (`dispatch({})`), send it back with the same `task_id`, or deliver the result in plain text.
```

### Silent termination
```
dispatch({})   # sole tool call — ends turn silently with history recorded
```

### Scheduled self check-in later
Use `manage-cron` to create a one-time job that wakes this session:
```
exec: {{WORKSPACE}}/bin/nagobot cron set-at --id self-checkin-<uniq> --at <RFC3339> \
    --task "Check if user responded" --wake-session <current-session> --direct-wake
```

### Cross-session notification
```
dispatch(sends=[{to: "session", params: {session_key: "telegram:12345"}, body: "Notify the user that the report is ready"}])
```

### Parallel fan-out, independent task bodies
```
dispatch(sends=[
  {to: "subagent", params: {agent: "search", task_id: "news-a"}, body: "Topic A"},
  {to: "subagent", params: {agent: "search", task_id: "news-b"}, body: "Topic B"}
])
→ Two independent children spawn; each sends you its own `turn_ended` notice when its turn ends.
```
