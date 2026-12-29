---
note: "Action on a progress event about a dispatched child or a scheduled job: a running snapshot or its end-of-turn notice. A pointer only: the handling rules live in the dispatch system section ('When a child you dispatched reports in'), because every past wake keeps its action until idle Tier-1 compression strips it, and progress wakes are the most frequent wake in an active session. Rendered as ONE line: line breaks here are joined with spaces."
---
If `injected: true`, continue the user turn without calling `dispatch({})`. For `event: turn_ended`, verify the result with the supplied `read-session` command. Otherwise treat the update as work in progress.
