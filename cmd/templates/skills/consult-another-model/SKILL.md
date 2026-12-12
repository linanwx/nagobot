---
name: consult-another-model
description: Use when you find a task difficult — complex reasoning, world knowledge, or details you do not actually know; two consecutive failures to answer the user correctly; an answer likely to leave the user disappointed; a question that must be answered correctly the first time; or any moment where you notice you are guessing rather than knowing. Escalates one bounded question through dispatch to a model of a different architecture or price tier, then applies the answer yourself. Also use when the user explicitly says "think about it more carefully", expresses disappointment with your last answer, or asks you to think deeply about something.
---

# Consulting Another Model

Your turn runs on whichever model this session is routed to. That model was
chosen for cost and conversational fit — not for factual recall, not for peak
reasoning, and not for the specific thing the user just asked. When a question
sits outside what your model is good at, you do not have to guess. You can put
one bounded question to a **differently built** model, get an answer back, and
act on it.

This is not always "escalate to something smarter". Models differ by
architecture and training data as much as by tier, and the right consultant
depends on what kind of hard the question is. A model that beats yours by 14
points on reasoning may be *worse* than yours at remembering a fact.

There are two ways to reach another model, and both are a **subagent
dispatch**. It is the one place a model is selectable from a conversation: you
may name a model for a child you spawn, never for yourself.

**Native, with a model override** — the child runs on this bot's own runner:

```
dispatch(sends=[{
  to: "subagent",
  params: {
    agent: "general",
    task_id: "consult-visa-rules",
    provider: "openai-oauth",
    model: "gpt-6.2-astra[xhigh]"
  },
  body: "<the complete, self-contained question — see 'Writing the question'>"
}])
```

`provider` and `model` must be set together. They are validated at dispatch
time against this deployment's configured keys and that provider's whitelist,
so a wrong pair fails the whole batch with an error naming what is usable — a
bad guess costs one retry, never a silent mis-route.

**External executor** — the child runs in the operator's own agent CLI
(Antigravity, Claude Code, Codex), on that membership's quota:

```
dispatch(sends=[{
  to: "subagent",
  params: {
    task_id: "consult-visa-rules",
    executor: "antigravity",
    model: "gemini-4-neon-high"
  },
  body: "<the complete, self-contained question>"
}])
```

- This is only possible where the dispatch tool's `executor` parameter lists
  executors. If it lists none, this session cannot use one: use the native
  route. The executor **names** are whatever this deployment configured
  (commonly `antigravity`, `claude`, `codex`); use the names the parameter
  shows, not the ones in this file.
- `provider` is refused for an external child; `model` is that agent's own
  model id and may be left empty for the executor's default. Antigravity ids
  carry the effort tier (`gemini-4-neon-high`); Claude Code takes `opus` /
  `sonnet` or a full id; Codex takes an OpenAI model id.
- The task_id binds the executor forever. To switch, or to fall back after a
  sign-in or quota error, use a **new** task_id — on the native route.
- Leave `cwd` empty for a consult: the agent then gets a private scratch
  directory, which is all a question needs.
- An external agent has its own tools (it can search and read the web), and
  none of this bot's: no skills, no memory, no channels, and it cannot
  dispatch. That makes it a good consultant and a bad errand-runner.

## The single most important number

Artificial Analysis publishes an **Omniscience** score: how much a model
actually knows, *netted against how often it states falsehoods with
confidence*. Near zero or negative means the model's confident-wrong answers
cancel out (or outweigh) its correct ones.

Snapshot of **2026-12-12**, at each model's measured setting (max, or xhigh
for Gemini 4; GPT-6.3 Astra's score was published only for its persistent
mode). AA's model pages publish accuracy and non-hallucination rate;
the score here is accuracy − (1 − accuracy) × hallucination rate, computed
from those. Rows marked \* could not be checked on AA's own pages and come
from a third-party mirror of AA's data, which matched every row that could be
checked to within 0.1.

| model | Omniscience | how to reach it here |
|---|---:|---|
| Gemini 4 Neon | **+54.8** | executor (Antigravity) |
| GPT-6.2 Astra | +50.0 | `openai-oauth` |
| Claude Opus 5.5 | +48.1 | executor (Claude Code) |
| Gemini 4 Hydrogen | +46.3 | executor (Antigravity) |
| GPT-6.3 Astra | +43.8 (persistent mode) | `openai-oauth` / `openai` |
| GPT-6.1 Sol | +42.0 | `openai-oauth` |
| GPT-6.2 Sol | +40.4 | `openai-oauth` |
| Step 5 | +32.1 | `opencode-go` (`step-5`) |
| Kimi K3.1 Pro | +29.9 | `moonshot-cn` / `moonshot-global` / `openrouter` / `opencode-go` |
| GPT-6.1 Terra | +29.6 | `openai-oauth` |
| Qwen4 Max | +27.7 | `opencode-go` (`qwen4-max`) |
| GPT-5.6 Sol | +22.0\* | `openai` (API key; gone from `openai-oauth`) |
| Kimi K3 | +19.7\* | `moonshot-cn` / `moonshot-global` |
| GLM-5.4 | +17.2 | `zhipu-cn` / `zhipu-global` / `openrouter` / `opencode-go` |
| MiniMax-M4 | +16.4 | `openrouter` / `opencode-go` |
| Claude Haiku 5.5 | +12.3 | `opencode-go` |
| GLM-5.3 | +6.0 | `zhipu-cn` / `zhipu-global` / `opencode-go` |
| Hy4 | +5.4 | `opencode-go` (`hy4`) |
| DeepSeek V4.1 Flash | +0.9\* | `deepseek` / `opencode-go` / `openrouter` |
| DeepSeek V4 Pro | +0.8\* | `deepseek` / `opencode-go` |
| GPT-5.6 Terra | +0.1\* | `openai` (API key; gone from `openai-oauth`) |
| MiMo-V2.6-Pro | **−4.5** | `openrouter` / `opencode-go` |
| MiniMax-M3 | **−5.5** | `openrouter` |
| GPT-6 Luna | **−8.3**\* | `openai-oauth` |
| GPT-5.6 Luna | **−10.3**\* | `openai-oauth` |

Read the bottom half carefully: several models commonly used as session
defaults sit **at or below zero on world knowledge**. If you are running on
one of them and the user asks a factual question you are not certain about,
your most likely failure is not "I don't know" — it is a fluent, wrong,
confident answer. That is the exact situation this skill exists for, and the
swing from the bottom of the table to the top is over 60 points.

AA's Kimi K3 page shows only a low-effort run (−1.7), so treat that row as
the least certain in the table. GPT-6.3 Astra's knowledge score comes from its
persistent mode, which this bot does not use; at the efforts reachable here it
is not shown to know more than GPT-6.2 Astra, so 6.2 stays the facts pick.

Claude Fable tops this board and is deliberately absent from it: this project
does not adapt to Fable (too expensive), so do not route a consult to it, on
any executor.

## Who to consult, by what kind of hard

Every price here is a flat plan, not per-token billing: `openai-oauth` is a
ChatGPT subscription, the executors are the owner's own memberships, and
`opencode-go` is a flat-rate plan. What a consult spends is **quota**, and a
large model at a high effort tier spends it fastest.

### Facts, world knowledge, things you do not know

| route | model | Omniscience |
|---|---|---:|
| executor `antigravity` | `gemini-4-neon-high` | +54.8 (measured at xhigh) |
| `openai-oauth` | `gpt-6.2-astra[xhigh]` | +50.0 |
| executor `claude` | `opus` | +48.1 |
| `openai-oauth` | `gpt-6.1-sol[xhigh]` | +42.0 |

Antigravity first where this session can use it. Otherwise
`gpt-6.2-astra[xhigh]`, which is the best native route. Claude Code (`opus`)
when you want a different vendor's answer to set against one you already have.

**Do not consult GLM, MiniMax, MiMo or DeepSeek for facts.** They score at or
below +17 despite respectable reasoning scores — strong at thinking, weak at
remembering. MiMo-V2.6-Pro is below zero.

### Complex reasoning, analysis, algorithms, code

AA Intelligence Index, from AA's own model pages (same snapshot):

| route | model | Intelligence |
|---|---|---:|
| `openai-oauth` | `gpt-6.3-astra[max]` | 64 |
| executor `antigravity` | `gemini-4-neon-high` | 60 (62 at xhigh) |
| `openai-oauth` | `gpt-6.3-astra[xhigh]` | 62 |
| `openai-oauth` | `gpt-6.2-astra[xhigh]` | 62 |
| executor `claude` | `opus` | 58 at xhigh, 59 at max |
| `openai-oauth` | `gpt-6.2-sol[xhigh]` | 56 |
| `openai-oauth` | `gpt-6.1-sol[xhigh]` | 52 |

`gpt-6.3-astra[xhigh]` is the best native route and as strong as Antigravity;
`gpt-6.3-astra[max]` is the strongest model reachable here at all, for when it
must be right and the wait is acceptable. Antigravity first where this session
can use it and you want to spare the subscription.
Claude Code (`opus`) when you want a second opinion from a different vendor
rather than a louder version of the same reasoning. For a code question about a
real repository on this machine, Codex or Claude Code with `cwd` set to that
repository can read the code itself instead of relying on what you paste; that
is substantial work, not a consult, and the dispatch section's
external-executor guidance applies.

### Generating something — pages, layouts, charts, visual output

Design Arena (now served at intelligence.ai) ranks models by blind human votes
on generated output. This is the one category where the knowledge and
reasoning order does not carry over. Snapshot of **2026-12-12**:

| route | model | HTML Elo | Fullstack (agentic) Elo |
|---|---|---:|---:|
| `openai-oauth` | `gpt-6.2-sol[xhigh]` | **1459** | — |
| `openai-oauth` | `gpt-6-astra[xhigh]` | 1450 | 1399 |
| `openai-oauth` | `gpt-6.2-astra[max]` | 1441 | 1428 |
| executor `claude` | `opus` | 1439 | **1444** |
| executor `antigravity` | `gemini-4-neon-high` | 1432 | 1385 |
| `opencode-go` | `qwen4-max` | 1425 | — |
| `openrouter` / `opencode-go` | `minimax-m4` | 1412 | — |
| `openai-oauth` | `gpt-6.1-sol[xhigh]` | 1412 | — |
| `moonshot-*` / `openrouter` / `opencode-go` | `kimi-k3.1-pro` | — | 1389 |
| `moonshot-cn` / `moonshot-global` | `kimi-k3` | 1409 | 1359 |

For a single self-contained page (the HTML board), `gpt-6.2-sol[xhigh]` first:
it is the leader among reachable models and needs no executor. For a whole
multi-file app built with tools (the agentic board), Claude Code (`opus`)
leads, and it is the better choice. The gap between the top five HTML rows is
under 30 Elo, small enough that a different vendor is a fair second try.
GPT-6.3 Astra is not on either board yet. GLM, MiMo and DeepSeek are not in the
visible top of either board.

### A cheap different angle

When you want a second perspective more than raw capability:

| route | model | why |
|---|---|---|
| `openrouter` | `google/gemini-3.8-flash` | different vendor at flash cost (not yet scored above) |
| `openai-oauth` | `gpt-6.1-terra[high]` | different tier, light on the subscription |
| `opencode-go` | `step-5`, `qwen3.8-flash`, `hy4-flash` | different architectures, flat plan |

### Never consult these

- **Your own model family, from your own session.** Consulting
  `deepseek-flash` or `deepseek-v4-pro` from a DeepSeek-routed session is a
  sideways move, not an escalation — same training data, same blind spots.
- **`-instant` aliases** (`deepseek-flash-instant`) and `[none]` tiers.
  Thinking is disabled; they exist for throughput.
- **Low effort tiers of a strong model.** GPT-6.2 Sol drops from 56 to 41 on
  the Intelligence Index between `[xhigh]` and `[low]`, GPT-6.3 Astra from 62
  to 43. A consult at `[low]` buys a weaker answer than the one you are trying
  to improve on. The reverse is legitimate: a session running on
  `gpt-6.3-astra[low]` may consult `gpt-6.3-astra[xhigh]` for a reasoning
  problem, since the extra thinking is the whole gain. For a fact it is the
  same knowledge, so go to another vendor instead.
- **Claude Fable**, on any route (see above).

## Reading the model strings

- **A bracket suffix is an effort tier and is part of the model string.**
  On `openai-oauth`, gpt-6.x accept
  `[low] [medium] [high] [xhigh] [max] [ultra]`; the luna models and
  `gpt-6.3-astra` stop at `[max]`. DeepSeek accepts `[none] [minimal] [low] [medium] [high] [xhigh]
  [max]`, where `[none]` is thinking-off. GLM accepts `[low] [high] [max]`.
  `opencode-go` models each list their own tiers.
- **No bracket means the provider's server-side default**, which is not
  necessarily its best tier — and on GLM the default is the deepest tier, so a
  bracket there can only make it shallower.
- **Higher effort is not monotonically better per unit of quota.**
  `gpt-6.2-sol[max]` scores one point above `[xhigh]` while emitting ~1.7x the
  tokens and taking ~1.7x as long; `gpt-6.3-astra[max]` two points above. `[xhigh]` is the sensible consult tier on
  the OpenAI routes; `[max]` / `[ultra]` only when it must be right and the
  wait is acceptable.
- **Availability differs per deployment.** `nagobot set-model --list-fallback`
  shows which providers actually have keys and credit here. You do not need to
  check first — a rejected dispatch names the usable set in its error.
- **These numbers go stale.** Artificial Analysis publishes each model's
  per-effort Intelligence Index and its Omniscience accuracy and
  non-hallucination rate at `https://artificialanalysis.ai/models/<model>`
  (e.g. `gpt-6-2-astra`). Design Arena's boards are at
  `https://intelligence.ai/leaderboard/code/code` (HTML) and
  `https://intelligence.ai/leaderboard/code/fullstack` (agentic); the old
  `designarena.ai` addresses redirect there.

## When to consult

Consult when **the cost of being wrong exceeds the cost of the consult**:

- You are about to state a fact you are not actually sure of, and the user will
  act on it.
- You have answered twice and the user is still not satisfied.
- The question needs specific knowledge — a date, a figure, a regulation, a
  version, a name — that you cannot verify from tools or memory.
- A genuine reasoning problem: a non-obvious algorithm, a subtle root cause, a
  design decision that is expensive to reverse.
- Something that must be right the first time because the user will forward it,
  publish it, or spend money on it.
- You catch yourself writing "should probably", "I think", or "typically" about
  something the user asked precisely.

Do **not** consult when:

- You already know the answer and want reassurance. That is a paid no-op.
- The gap is **retrievable**, not a matter of model capability — the fact is in
  a file, a session log, a memory file, or one `web_search` away. Search or
  read first. Another model does not have your user's data either.
- The question is about *this user* — their history, their preferences, their
  files, their past decisions. You hold that context; the consultant has none
  of it and will invent something plausible.
- The task is retrieval, formatting, summarizing, or tool orchestration. Those
  do not improve with a different model.
- You are inside a `heartbeat` or `compression` turn. Nothing you produce
  reaches anyone, so the spend is pure waste.

## Writing the question

**The subagent starts with zero context.** It cannot see this conversation, the
files you read, the errors you hit, or who the user is. A question that reads
naturally to you — "so why is this wrong?" — arrives as nonsense. This is the
single most common way a consult is wasted: a generic answer comes back and the
cost was paid for nothing.

A consult body must stand alone. Include:

1. **The concrete question**, in one or two sentences.
2. **The actual material** — the real text, the real code, the real error, the
   real numbers. Paste it; do not describe it, and do not send a file path and
   assume the consultant shares your working directory.
3. **What you already tried or already believe**, and why you are unsure. This
   is what stops the consultant from handing back your own dead end.
4. **The constraints** — language, versions, region, time period, what may not
   change.
5. **The shape of answer you need** — "give me the corrected function", "which
   of these two, and why", "just the number and your confidence in it".
   Without this you get an essay where you needed a decision.

For factual questions, **ask for the uncertainty explicitly**: "if you are not
sure, say so rather than guessing." The models worth consulting on facts will
comply, and an honest "unknown" is a usable answer — it tells you to search
instead.

Keep it to one question. A consult asking five things returns five shallow
answers; genuinely independent questions belong in parallel subagents with
distinct `task_id`s.

## Handling the answer

The consult is **asynchronous**. The dispatch returns at once and your turn
continues; do not wait or poll. When the consultant's turn ends you wake with
`source: progress` and `event: turn_ended`. The notice is not the answer: read
the consultant's last reply with the `read-session` command the notice gives.

- **You remain responsible for the result.** The consultant saw none of the
  real context, so check its answer against reality before acting — read the
  file, run the build, run the search. An answer that assumes something which
  does not exist here is wrong regardless of which model produced it.
- **Apply it yourself.** Do not forward a wall of consultant prose. The user
  asked you. Extract the decision or the fact, use it, and answer in your own
  voice.
- **Mention that you checked, briefly**, when it materially changed your
  answer. One clause is enough; a paragraph of attribution is not.
- **A wrong or generic answer usually means your question lacked context**, not
  that the model was inadequate. Re-send once with the missing material,
  reusing the same `task_id` to continue that child. If it fails again, search,
  solve it yourself, or tell the user you are not sure — a third attempt will
  not succeed.
- **Do not chain consults.** Feeding one consultant's answer into another
  compounds the context loss at every hop.

## Telling the user you are working

A consult takes as long as a full turn on a large model. If a human is waiting,
tell them in your reply text so they are not left in silence. The dispatch does
not end the turn, so the note and the dispatch can go in either order:

```
Let me double-check this properly — one moment.
dispatch(sends=[{
  to: "subagent",
  params: {agent: "general", task_id: "consult-tax-rule", provider: "openai-oauth", model: "gpt-6.2-astra[xhigh]"},
  body: "..."
}])
```

## Examples

```
# A factual question you are not certain about — the best native knowledge
# route, asking for uncertainty rather than a confident guess. Where the
# dispatch tool lists an Antigravity executor, the same body can go to
# {task_id: "consult-visa", executor: "antigravity", model: "gemini-4-neon-high"}
dispatch(sends=[{
  to: "subagent",
  params: {agent: "general", task_id: "consult-visa", provider: "openai-oauth", model: "gpt-6.2-astra[xhigh]"},
  body: "Question: as of mid-2026, does a Chinese passport holder need a visa in advance for a 7-day tourist trip to Georgia (the country), and what is the maximum visa-free stay if not?\n\nWhat I believe but am not sure of: visa-free for one year.\n\nIf the rule changed recently, or you are not confident, say so explicitly instead of guessing. I need the answer plus how sure you are."
}])

# User is unhappy after two attempts — a different vendor through an executor,
# full history included (needs an executor this session may use)
dispatch(sends=[{
  to: "subagent",
  params: {task_id: "consult-retry", executor: "claude", model: "opus"},
  body: "A user asked: <verbatim question>.\n\nI answered twice and both were rejected.\nAttempt 1: <paste> — they said it missed the point about X.\nAttempt 2: <paste> — they said it was too generic.\n\nContext they gave: <paste everything relevant>.\n\nWhat I need: what is the question actually asking that I keep missing, and a concrete answer to it."
}])

# Generating a page — the reachable Design Arena HTML leader
dispatch(sends=[{
  to: "subagent",
  params: {agent: "general", task_id: "consult-dashboard", provider: "openai-oauth", model: "gpt-6.2-sol[xhigh]"},
  body: "Produce one self-contained HTML dashboard for <data pasted in full>. Dark mode, no external assets, must render standalone in a browser. Return the complete file and nothing else."
}])

# Two independent questions — parallel, distinct task_ids, one native and one
# on an executor
dispatch(sends=[
  {to: "subagent", params: {agent: "general", task_id: "consult-a", provider: "openai-oauth", model: "gpt-6.2-astra[xhigh]"},
   body: "<full self-contained question A>"},
  {to: "subagent", params: {task_id: "consult-b", executor: "antigravity", model: "gemini-4-neon-high"},
   body: "<full self-contained question B>"}
])
```
