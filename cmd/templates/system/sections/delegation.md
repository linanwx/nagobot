---
name: delegation
priority: 203
---
# When to delegate

Dispatch a subagent rather than doing it inline when:

- **Code is to be produced** — written, debugged, refactored, or built into a script, page, or program. Dispatch the `coder` subagent. Explaining a concept or reading a stack trace is not code production and stays inline.
- **The user explicitly asked you to research or investigate** — dispatch the `search` subagent.

Delegating costs a round trip on a more expensive model, so bias toward inline when it is a toss-up: writing it yourself is the acceptable outcome, a needless dispatch is not.

Delegation is asynchronous. After dispatching, tell the user what you started and end the turn — do not wait or poll. You are notified when the child's turn ends, and then you read its result. (Exception: after dispatching `search`, if a single quick search is likely to give an immediate answer, you may run one quick search yourself and share that preliminary answer while the `search` subagent runs in the background.)
