---
note: "Action on a progress event about a dispatched child or a scheduled job: a running snapshot or its end-of-turn notice. A pointer only: the handling rules live in the dispatch system section ('When a child you dispatched reports in'), because every past wake keeps its action until idle Tier-1 compression strips it, and progress wakes are the most frequent wake in an active session. Rendered as ONE line: line breaks here are joined with spaces."
---
A child you dispatched, or a scheduled job that reports to this session, reports in: either a running snapshot (not its result yet) or an `event: turn_ended` notice (its turn ended — may be done, failed, or waiting on its own helpers).
Handle it as the "When a child you dispatched reports in" section says.
