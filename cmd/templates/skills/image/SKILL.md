---
name: image
description: Generate or edit images via Qwen-Image 3.5 (text-to-image or reference-based editing/composing). Best for photorealistic/creative imagery, posters, and multilingual/CJK text art; not for charts or interactive visuals (use `create-html`). Saves to disk only — always deliver via `send-image`.
---
# Image (generate / edit)

Both workflows call Qwen-Image 3.5 (Alibaba Cloud Model Studio) by default via the `nagobot` CLI, save the result under `{{WORKSPACE}}/media/`, and print the saved path. They never deliver — always hand the path off to the `send-image` skill afterwards (it owns channel-specific syntax and fallback behavior).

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
| `--provider` | `qwen` | `qwen` (Alibaba Cloud Model Studio), `openrouter` (OpenRouter Images API) or `openai` (direct API). Use `openai` only for `--mask` edits. |
| `--model` | per provider | `qwen-image-3.5` on `qwen`, `gpt-image-2.6-flare` on the other two. |
| `--size` | `auto` | `auto` / `1024x1024` / `1536x1024` (landscape) / `1024x1536` (portrait), up to `2048x2048`. Pass it explicitly. |
| `--background` | `auto` | `auto` / `opaque` / `transparent`. Transparent gives a real alpha channel (stickers, logos, cut-outs). |
| `--quality` | `auto` | `low` / `medium` / `high`. Only on `openrouter` / `openai`; `qwen` refuses it. |
| `--format`, `--compression` | `png` | `jpeg` / `webp` and 0-100 compression. Only on `openrouter` / `openai`; `qwen` always returns PNG. |
| `--output` | auto | Defaults to `{{WORKSPACE}}/media/<command>-<timestamp>.<ext>`. |

## Cost & latency

- **Provider**: `qwen` needs its own key (`set-provider-key --provider qwen`, see manage-config). Keys are regional: the default endpoint is Singapore, any other region or a workspace domain goes in `--api-base`.
- **Pricing** (`qwen`): $0.012 per image, $0.024 above 2.25 megapixels, plus $0.008 per reference image.
- `--n` (generate) and multi-variation grids (edit) multiply cost — use only when the user wants choices.

## When NOT to use this skill

- **Diagrams, charts, flowcharts, architecture sketches, data viz, text-heavy graphics, reports, infographics** → use `create-html` (HTML+SVG rendering, hosted via `upload-html`).
- **Sending an image the user already provided** → use `send-image` with the existing path.
