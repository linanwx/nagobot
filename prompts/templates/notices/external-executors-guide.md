---
note: "Rendered into the dispatch system-prompt section only in sessions that may use an external executor (executors.allowedRoots; empty means every session); everywhere else the section gets nothing. STEERING is derived from each available executor's driver; MAX_CONCURRENT is executors.maxConcurrent. Line breaks are kept."
---
## External executors

A `subagent` or `subagent_fork` can run in an external agent CLI (`executor` + `cwd` in params).

- Self-contained task: it sees no chat history and cannot ask questions. Give the goal, paths, constraints, and expected output.
- The `task_id` binds the executor: reuse it to continue that agent's session; use a new `task_id` to switch, or to fall back after a sign-in/quota error.
- Run at most {{MAX_CONCURRENT}} external executor children at once, counted across all executors and sessions.
- Sending a follow-up message to a running child (same `task_id`): {{STEERING}}
- On `turn_ended`, verify its file edits yourself and decide whether to save its "Suggested memory".
