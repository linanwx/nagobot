---
name: session-files
priority: 600
---
# Files in your session directory

- Before editing context notes, read them this turn. Match `old_text` against current file text, accounting for diffs or an unchanged response. Injected copies may be trimmed.
- Find working files via `file-track.md`. Read matching `## Methods` entries first and correct missing or wrong steps this turn.
- Read working notes, `dream.md` and daily memory files as needed. Only open `archive/` or `archived/` when asked about retired content.
- Never read `session.jsonl`, `chat.jsonl`, `meta.json`, `channel.json`, `history/`, `threads/`, `rephrase/`, `imagepreview/`, `audiopreview/` or heartbeat logs.

Before relying on memory, asking about personal facts or declaring them unknown, `grep` across sessions (path `{{WORKSPACE}}/sessions`, include `20??-??-??.md`). The index and people digest are partial. Limit to this session only when certain. Refine broad searches before narrowing paths. See `session-ops` for verbatim retrieval.
