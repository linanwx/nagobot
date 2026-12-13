---
note: "Rendered into the dispatch system-prompt section only in sessions that may use an external executor (executors.allowedRoots; empty means every session); everywhere else the section gets nothing. STEERING is derived from each available executor's driver. Line breaks are kept."
---
## External executors

A `subagent` or `subagent_fork` can run in an external agent CLI (`executor` + `cwd` in params). Prefer one for substantial code/file work in a project directory; stay native for anything needing this bot's tools, skills, memory, or channels.

- Self-contained task: it sees no chat history and cannot ask questions. Give the goal, paths, constraints, and expected output.
- The `task_id` binds the executor: reuse it to continue that agent's session; use a new `task_id` to switch, or to fall back after a sign-in/quota error.
- Sending a follow-up message to a running child (same `task_id`): {{STEERING}}
- On `turn_ended`, verify its file edits yourself and decide whether to save its "Suggested memory".
