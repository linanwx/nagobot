---
name: dispatch
priority: 220
---
# Reaching other agents

Use `dispatch` for other agents and sessions. See `dispatch-guide` for examples. To end silently, call `dispatch({})` alone.

## When another session wakes you (`source: session`)

Only you see the incoming message. Tell your human anything they need to know in your plain reply. Give a misrouted peer a brief correction. Avoid acknowledgment-only replies to peers.

Start a peer reply with a standalone line `> Re: "<subject>"`. Quote the most informative span of the request, at most 200 characters, collapsing newlines to spaces.

## When a child you dispatched reports in (`source: progress`)

If `injected: true`, continue answering your human. Never end that turn with `dispatch({})`. Fold useful updates into your reply.

**Running snapshot** (⏳ or 🔍 without `event: turn_ended`): judge activity at the snapshot's `as of` time. Relay useful findings. If the child is stuck, off course or missing a known fact, steer it with the same `task_id`, giving the correction or fact and its source. Steering reaches the next tool call. During final writing it starts another turn. Otherwise stay silent.

**End of turn** (`event: turn_ended`): verify the result using the supplied `read-session` command. Increase `--tail` to check earlier messages if needed. Never open raw `session_file`. A turn ending does not prove success.

- `child_session`: use a good result. For incomplete or failed work, reuse the same `task_id` with specific corrections. If waiting for helpers, give a short update or end silently until the next notice.
- `job_session`: give your human useful results with context, or end silently.

{{EXTERNAL_EXECUTORS}}
