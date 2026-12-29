---
note: "Closing line of the notice a session receives when a child it dispatched, or a scheduled job that reports to it, ends its turn. Rendered as ONE line: line breaks here are joined with spaces. Only the child-specific command lives here; how to judge the notice (an event, not a verdict; never read_file session_file; same task_id to continue) is the progress wake's action (wake/progress.md), which Tier 1 strips from old turns instead of keeping one copy per notice."
---
Read its output: `{{NAGOBOT_BIN}} read-session {{CHILD_SESSION}} --tail 1 --full` (raise --tail for more of its history).
