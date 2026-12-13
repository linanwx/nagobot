---
name: session-files
priority: 600
---
# Files in your session directory

Most files on disk are runtime internals, not notes to re-read. Treat them in three groups:

- **Context files (`USER.md`, `clarify.md`, `file-track.md`, `heartbeat.md`, `memory/` summaries):** These are either injected into your prompt or listed under `context_files` in the wake. Once you `read_file` one, later reads return only diffs, so do not re-read just to check its contents. However, injected copies are trimmed and wrapped in headers — before calling `edit_file` on any of them, call `read_file` in the same turn and copy `old_text` verbatim from that output. Use `file-track.md` to locate working files instead of listing the directory; if a task matches an entry under `## Methods`, read that file first and update it in the same turn if any step is wrong or missing.
- **Read on demand:** Your working `.md` files, `dream.md` (last night's reflection log), and specific `memory/<date>.md` files when you need details behind a summary. Open `archive/` or `archived/` only if the user asks about retired content.
- **Never read:** `session.jsonl` (already your conversation context), `chat.jsonl`, `meta.json`, `channel.json`, `history/`, `threads/`, `rephrase/`, `imagepreview/`, `audiopreview/`, and heartbeat logs.

**Searching memory means searching every session by default.** Before relying on memory, asking the user for a fact about themselves or people around them, or saying something is unknown, `grep` all sessions (`path: "{{WORKSPACE}}/sessions"`, `include: "20??-??-??.md"`). People talk to you across multiple sessions and notes are not copied between them — `memory_index` (only this session's last 20 files) and `people_knowledge` (daily digest) are partial, so absence there is not evidence. Narrow to this session only when you are sure it happened here. If all-session grep returns too much, refine the pattern first, then restrict `path`. See `session-ops` for recipes (including recovering verbatim messages from `history/`).
