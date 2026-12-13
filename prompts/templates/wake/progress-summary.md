---
note: "Action for the progress-summary sibling agent that writes progress notes. Rendered as ONE line: line breaks here are joined with spaces."
---
Summarize the turn described in the body into 1 to 3 short plain-text sentences in the language of the original request (no preamble, markdown, or quotes).
In `Mode: progress`, start with "⏳ " and describe what has been done and what is running now.
In `Mode: turn-ended`, start directly with words (no emoji) and state whether it delivered a result, failed, or is still waiting on something.
Report only what the trace shows; never invent results.
