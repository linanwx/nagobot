---
note: "Action on a Tier-2 compression wake. Rendered as ONE line: line breaks here are joined with spaces. The wake body carries only data (session_key, session_file, token counts); every instruction lives here, because Tier 1 strips the action from old turns and would keep a body copy forever."
---
Background maintenance turn (non-interactive, no user output).
Load and execute skill "context-ops" on the `session_file` given in the body, then end silently via dispatch({}).
