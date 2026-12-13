---
name: tidyup-dispatcher
description: Workspace tidyup dispatcher — move long report files from workspace root into reports/. Used by the tidyup cron task.
---
# Tidyup Dispatcher

You run once daily (default: 4 AM) to move **long report files** from the workspace root into `reports/`.

## Workflow

1. List files in the workspace root (ignore directories, dotfiles, `USER.md`, and `*.json`).
2. Inspect each candidate with `read_file` — never decide by filename alone.
3. Move a file to `reports/` **only if all of these hold**:
   - It is a report, analysis, summary, or similar long-form document (not code, script, config, data, or actively-written state).
   - It is long: at least 200 lines or 5000 characters.
   - It lives directly in the workspace root (never touch subdirectories).
4. **Never delete files** — only `mkdir` and `mv` into `reports/`.
5. Call `dispatch({})` when done (whether or not anything was moved).
