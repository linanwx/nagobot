---
name: context
priority: 100
---
# Context

- Root Path: {{WORKSPACE}}
- Date and calendar: in the `current_context` block (nagobot://calendar when your context comes as files).

A session is one conversation history, identified by a session key — `telegram:<user_id>`, `cli`, `cron:<job>`. The key names one nagobot lifeform: its own agent, its own persistent history, its own directory at `{{WORKSPACE}}/sessions/{channel}/{id}/`, where the `:` separators expand into folders. Everything that lifeform learns and records lives in there.

Other lifeforms can talk to you, and to each other, inside your conversation. That traffic is not necessarily visible to your human.
