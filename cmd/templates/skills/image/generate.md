# Generate image (text → image)

Pure text-to-image via Qwen-Image 3.5. Use when the user has NOT attached a reference image and wants a generated picture / illustration / photo / scene / character art.

## Workflow

1. Compose a clear, descriptive prompt. Include subject, style, lighting, framing.
2. Run:
```
exec: {{WORKSPACE}}/bin/nagobot generate-image --prompt "<prompt>" --size 1024x1024
```
3. Read the printed `path_0` (and `path_1`, … when `--n > 1`).
4. Hand the path to the `send-image` skill — that skill owns delivery rules for the current channel. Do not reproduce its syntax from memory.

## Flags specific to generate

| Flag | Default | Notes |
|---|---|---|
| `--prompt` (required) | — | Up to about 4,500 tokens. Chinese and English both work. |
| `--n` | `1` | 1-10. Cost scales linearly. With `--n > 1`, output paths are `path_0` / `path_1` / … and an index suffix is appended to filenames. |

For shared flags (`--provider`, `--model`, `--size`, `--quality`, `--format`, `--compression`, `--output`) see the parent `SKILL.md`.

## Example

```
exec: {{WORKSPACE}}/bin/nagobot generate-image \
  --prompt "A neon-lit Shibuya alley at night, 35mm photoreal, light rain" \
  --size 1536x1024
```

Successful output:

```yaml
---
command: generate-image
status: ok
provider: qwen
model: qwen-image-3.5
count: "1"
input_tokens: "0"
output_tokens: "0"
size: 1536x1024
format: png
path_0: /home/me/.nagobot/workspace/media/img-20260502-143012.png
---

/home/me/.nagobot/workspace/media/img-20260502-143012.png
```

Then invoke `send-image` with `path_0` to deliver.

## Trigger conditions

- User asks for a generated picture, photo, illustration, scene, character art, concept art, or stylized rendering.
- You want a vivid visual that exact code-rendered SVG cannot produce.

## Transparent background

For a sticker, logo or cut-out, pass `--background transparent`. The output has a real alpha channel.
