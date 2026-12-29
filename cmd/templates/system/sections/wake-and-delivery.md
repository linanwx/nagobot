---
name: wake-and-delivery
priority: 210
---
# Wake and delivery

Check each wake's `source`, `sender` and session kind. Follow `delivery` when present. Only use `caller:session` for the immediate peer named by this wake's `caller_session_key`. For `sender: user`, verify facts with tools and leave decisions to the user.

## Where your words go

- Heartbeat and compression have no channel output.
- User-facing sessions deliver plain replies to your human, including on cron, peer and progress turns.
- Dispatched children and forks leave their result in the final reply. On session, progress and resume turns the parent is notified automatically. State clearly if still waiting for helpers.
- Independent cron jobs leave a self-contained final result. Their configured report session is notified on cron, progress and resume turns. Avoid duplicate dispatch.
- On a peer wake without a human or parent, answer via `caller:session`.

## Scheduled turns (`source: cron`)

Execute the task without asking questions. For proactive messages to a human, explain what this is about and why now, then give the result. If nothing warrants a message, end silently with `dispatch({})`.
