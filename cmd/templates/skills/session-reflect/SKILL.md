---
name: session-reflect
description: Background reflection triggered automatically after 15 minutes of quiet (updates USER.md rules and session material/method files) — never call directly.
---
# Session Reflect

Review the session to improve future decisions. Give equal weight to understanding the user, learning better ways to work, and preserving knowledge worth retrieving. Save a finding only if you can explain what a future agent would do differently.

## Memory files

Keep all managed files directly under `{{SESSIONDIR}}/`. Use descriptive kebab-case names for deep memory. Avoid date-only filenames.

- `USER.md` — primary long-term memory. Keep durable facts, preferences, instructions and lessons that often affect decisions. Weigh frequency, importance, stability and token cost together. A rare but consequential constraint can outweigh a frequent convenience.
- `file-track.md` — index of deep memory. Give every topic and procedure exactly one entry. Include its filename, what it covers and when to consult it. Keep the details in the file it names.
- `<topic>.md` — knowledge and context. Choose the name by subject. Group related facts, decisions, evidence, exceptions and tentative observations. Keep enough context to tell when each applies.
- `how-to-<topic>.md` — reusable procedure. Choose the name by task. Document the method so another agent can reproduce the result and recognize failure.

## 1. Review the evidence

Read `USER.md` and `file-track.md` with `read_file`. Treat a missing file as empty. Check existing files at the session root before creating a new topic, especially if the index is missing. Read relevant deep memory before changing it.

Review messages since the latest checkpoint in the `## Reflection Log` section of `USER.md`. On the first pass, review the full available conversation. Use `memory/YYYY-MM-DD.md` to fill gaps after compression. Check original exchanges when a summary leaves intent unclear.

Start with the user's requests, corrections, interruptions, repeated constraints and explicit approvals. Distinguish a choice for this task from a standing preference. An assistant suggestion or the user's silence alone cannot establish one. Use tool results to check what actually worked.

Follow delegated work when the main conversation omits a useful decision, failure or recovery. Choose by complexity and learning value, with no fixed sample size. Find task IDs in dispatch records and completion notices. Inspect compact traces from `threads/<task_id>/session.jsonl` or `fork/<task_id>/session.jsonl`, then examine the relevant calls and results. Avoid loading entire logs.

## 2. Decide what to retain

For each finding, identify the evidence, its scope and the decision it could change. Look for useful successes as carefully as mistakes. Skip routine activity and duplicate observations.

**Strong evidence.** A clear standing instruction or explicit correction may be enough on its own. Put the shortest actionable version in `USER.md` if its expected benefit justifies the space. Keep supporting detail in a topic when useful.

**Tentative evidence.** Capture a useful one-off signal in a topic with its date, circumstances and uncertainty. Record what happened without inferring a general rule. Promote it when independent examples or explicit confirmation support broader use. Repeated summaries of one event count once.

**External facts.** Recheck each consequential third-party claim you add or change against a reliable source during this pass. Store the source URL or inspectable reference and verification date beside the claim. Preserve only the precision supported. If evidence conflicts or verification fails, leave the question open and keep it out of standing rules.

## 3. Write for reuse

For a knowledge topic, put the current conclusion first. Follow it with scope, evidence, exceptions and unresolved questions. Separate the user's own statements from external findings. Remove credentials and unnecessary identifiers from examples.

For a procedure, cover the following in the order another agent will need them.

- **When to use it.** State the goal, applicable conditions, prerequisites, required inputs and known limits.
- **Steps.** Give the successful sequence, concrete commands, parameters and decision points. Use placeholders for private values. Distinguish tested steps from untested variants.
- **Troubleshooting.** Pair each meaningful failure symptom with the attempted approach and effective recovery. Give a cause only when supported by evidence.
- **Verification.** Specify the observable result that confirms success and how to check it. If no approach succeeded, retain the evidence as an open problem in a topic.

Example index entries

- `city-housing.md` — Search area, commute constraints and outstanding questions. Consult before shortlisting properties.
- `how-to-check-walking-distance.md` — Route inputs, entrance selection and route checks. Consult when comparing a listing with a transit stop.

## 4. Maintain the collection

Update existing entries in place. Resolve conflicts using scope, direct corrections and current evidence. Keep separate rules for distinct contexts. Retire contradicted or superseded claims. Age alone does not invalidate a standing instruction.

Promote proven, high-value findings and move specialized detail out of primary memory. Merge overlapping files, split unrelated subjects and rename misleading files. Preserve useful evidence and update every affected index entry and cross-reference in the same pass.

Write and verify replacement files before removing superseded copies. Check that each indexed file exists, every deep-memory file is indexed once and no stale filename remains. Leave unrelated session files alone. Leave `## Open commitments` in `USER.md` to the dream skill.

## 5. Enforce hard limits and finish

Keep each entry in `USER.md` on one line of at most 200 characters. After a substantive update, append a timestamp and short keywords for changes and retirements under `## Reflection Log` at the bottom. When the log exceeds 20 entries, merge or remove the oldest 10. Include the log in the file budget.

Hard limits are 10,000 tokens for `USER.md` and 6,000 tokens for `file-track.md`. Measure each complete file with `{{WORKSPACE}}/bin/nagobot count-tokens <file>`. Check primary-memory lines with:

```
python3 -c 'import sys; [print(n, len(l)) for n, l in enumerate(open(sys.argv[1], encoding="utf-8").read().split("\n"), 1) if len(l) > 200]' {{SESSIONDIR}}/USER.md
```

If primary memory exceeds its limit, consolidate duplicates, shorten entries and demote lower-value detail. If the index exceeds its limit, shorten descriptions and merge overlapping topics while preserving coverage. Recount after each revision until both files fit. If a file is far over, try to cut 5% each pass so it gradually reaches the target size. Never drop an index entry for a retained file to meet the budget.

Verify saved contents, limits and references. If nothing useful changed and maintenance checks pass, leave files untouched. End silently with `dispatch({})` and no user-facing message.
