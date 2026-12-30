---
name: image
description: Generate or edit images via GPT Image 2.6 (text-to-image or reference-based editing/composing). Best for photorealistic/creative imagery, posters, and multilingual/CJK text art; not for charts or interactive visuals (use `create-html`). Saves to disk only — always deliver via `send-image`.
---
# Image (generate / edit)

Both workflows call GPT Image 2.6 (through OpenRouter by default) via the `nagobot` CLI, save the result under `{{WORKSPACE}}/media/`, and print the saved path. They never deliver — always hand the path off to the `send-image` skill afterwards (it owns channel-specific syntax and fallback behavior).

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
| `--model` | `gpt-image-2.6-flare` | Speed tier, right for almost everything. `gpt-image-2.6-sunburst` is the precision tier (about 2x slower, same token price): use it for dense text, fine detail, or an edit that must preserve the original closely. `mai-image-2.7` is Microsoft MAI-Image 2.7, only with `--provider openrouter`: PNG only, up to `2048x2048` with each side at least 768, at most 5 reference images, no `--quality`; about 30s and $0.035 for 1024x1024. |
| `--size` | `auto` | `auto` / `1024x1024` / `1536x1024` (landscape) / `1024x1536` (portrait); larger sizes like `2048x2048` and `3840x2160` also work. **Always pass explicit `--size` and `--quality`** (`auto` tends to default to expensive high-res/high-quality output). |
| `--quality` | `auto` | `low` / `medium` / `high`. Default to `medium` unless the user asks for draft or premium. |
| `--format` | `png` | `png`, `jpeg` or `webp`. |
| `--compression` | unset | 0-100, jpeg/webp only. Lower = smaller file, more artifacts. |
| `--background` | `auto` | `auto` / `opaque` / `transparent`. Transparent gives a real alpha channel (stickers, logos, cut-outs) and needs `png` or `webp`. |
| `--output` | auto | Defaults to `{{WORKSPACE}}/media/<command>-<timestamp>.<ext>`. |

## Cost & latency

- **Provider**: `openrouter` by default (needs the OpenRouter key). `openai` needs the OpenAI key and reachability to `api.openai.com`. Both honor `--format` / `--compression`.
- **Pricing**: token-based on input (text + ~200–500 tokens per reference image) + output image ($30/1M output tokens for both tiers: low 1024×1024 ≈ $0.025, medium 1024×1024 ≈ $0.045, low 3840×2160 ≈ $0.05).
- **Latency**: flare takes ~5s for low/medium 1024×1024 and ~11s for 3840×2160; sunburst and high quality take ~2x longer. Do not pre-emptively retry.
- `--n` (generate) and multi-variation grids (edit) multiply cost — use only when the user wants choices.

## When NOT to use this skill

- **Diagrams, charts, flowcharts, architecture sketches, data viz, text-heavy graphics, reports, infographics** → use `create-html` (HTML+SVG rendering, hosted via `upload-html`).
- **Sending an image the user already provided** → use `send-image` with the existing path.
