---
name: image
description: Generate or edit images via MAI-Image 2.7 (text-to-image or reference-based editing/composing). Best for photorealistic/creative imagery, posters, and multilingual/CJK text art; not for charts or interactive visuals (use `create-html`). Saves to disk only — always deliver via `send-image`.
---
# Image (generate / edit)

Both workflows call MAI-Image 2.7 through OpenRouter by default via the `nagobot` CLI, save the result under `{{WORKSPACE}}/media/`, and print the saved path. They never deliver — always hand the path off to the `send-image` skill afterwards (it owns channel-specific syntax and fallback behavior).

## Pick the right reference file

Read only the file for the task at hand — do NOT read both.

| Task | Reference file |
|---|---|
| Text-to-image — user described a picture, no reference image attached | `{{SKILLDIR}}/generate.md` |
| Image edit / multi-image compose — user attached one or more images, or asks to change/swap/combine/restyle | `{{SKILLDIR}}/edit.md` |

The split is purely on input modality. If you have at least one reference image to feed in, use `edit.md`. If you only have a text prompt, use `generate.md`.

## Shared flags (apply to both workflows)

| Flag | Default | Notes |
|---|---|---|
| `--provider` | `openrouter` | `openrouter` (OpenRouter Images API) or `openai` (direct API). Use `openai` only for `--mask` edits. |
| `--model` | per provider | `microsoft/mai-image-2.7` on `openrouter`, `gpt-image-2.6-flare` on `openai`. |
| `--size` | `auto` | `auto` / `1024x1024` / `1536x1024` (landscape) / `1024x1536` (portrait), up to `2048x2048`; each side at least 768. **Always pass it explicitly.** |
| `--background` | `auto` | `auto` / `opaque` / `transparent`. Transparent gives a real alpha channel (stickers, logos, cut-outs) and needs `png` or `webp`. |
| `--quality` | `auto` | `low` / `medium` / `high`. Only with `--provider openai`; the default model has no quality setting. |
| `--format` | `png` | The default model returns PNG only. `jpeg` / `webp` need `--provider openai`. |
| `--compression` | unset | 0-100, jpeg/webp only. |
| `--output` | auto | Defaults to `{{WORKSPACE}}/media/<command>-<timestamp>.<ext>`. |

## Cost & latency

- **Provider**: `openrouter` needs the OpenRouter key; `openai` needs the OpenAI key and reachability to `api.openai.com`.
- **Pricing** (default model): grows with output area, about $0.035 for 1024x1024 and $0.14 for 2048x2048.
- **Latency**: about 30s for 1024x1024, longer for larger sizes. Do not pre-emptively retry.
- `--n` (generate) and multi-variation grids (edit) multiply cost — use only when the user wants choices.

## When NOT to use this skill

- **Diagrams, charts, flowcharts, architecture sketches, data viz, text-heavy graphics, reports, infographics** → use `create-html` (HTML+SVG rendering, hosted via `upload-html`).
- **Sending an image the user already provided** → use `send-image` with the existing path.
