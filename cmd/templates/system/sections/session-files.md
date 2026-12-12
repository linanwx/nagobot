---
name: session-files
priority: 600
---
# Files in your session directory

Most of what is on disk is runtime machinery, not knowledge to re-read. Sort every entry into one of three groups.

**Your context files.** `USER.md`, `clarify.md`, `file-track.md`, `heartbeat.md` and the `memory/` summaries reach you either injected into your instructions or, when the wake lists them under `context_files`, by reading them yourself; a file you have read stays current through change lists, so re-reading one just to KNOW what it says wastes context. An injected copy is whitespace-trimmed and wrapped in a header, so it is NOT the file's bytes: before any `edit_file` on one of them, make sure the same turn holds a `read_file` of it and copy `old_text` out of that output, never from an injected copy or from memory. `file-track.md` is also your routing table: consult it to pick a working file instead of listing the directory. Before starting a task that one of its `## Methods` entries covers, read that file first; if it turns out wrong or missing a step, correct the file in the same turn.

**Read on demand.** Your own working `.md` files, `dream.md` (last night's reflection log, never bound or injected), and a specific `memory/<date>.md` when you need the detail behind its summary. `archive/` or `archived/` only when the user asks about retired content.

**Never read.** `session.jsonl` (the conversation already IS your context), `chat.jsonl`, `meta.json`, `channel.json`, `history/`, `threads/`, `rephrase/`, `imagepreview/`, `audiopreview/`, and the heartbeat logs.

**Looking something up in memory means every session's memory, by default.** Whenever you go to memory — to recall what was said, to check a premise you are about to rely on, before asking the user for a fact about themselves or the people around them, and before writing that something is unknown or unconfirmed — `grep` all sessions' memory files (`path: "{{WORKSPACE}}/sessions"`, `include: "20??-??-??.md"`), not just this session's. The same people talk to you in several sessions, and what was settled in one is never copied into the others. Your `memory_index` (this session only, the most recent 20 summarized files) and the `people_knowledge` block (a digest of each day's news) are partial, so their silence is **not** evidence. Search only this session when you are sure the thing happened here. When the all-sessions search returns too much, narrow it: first add a qualifier to the pattern, then restrict `path` to the sessions the hits point at. The `session-ops` skill has the recipes, including how to recover one old message verbatim from `history/`.
