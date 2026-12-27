# OpenCode Go inference SDK

This is nagobot's private Go SDK for the OpenCode Go inference gateway. It is
not an official OpenCode library. The official `opencode-sdk-go` controls an
OpenCode agent server and does not expose this inference API.

The package depends only on the Go standard library. It owns its model catalog,
wire types, authentication, request policy, HTTP retries, SSE parsing, tool
continuation, signed reasoning replay and token accounting. It does not import
the provider package, other providers' implementations, or their SDKs.

`Client.Chat` selects the gateway protocol from its own registered model:

| Model | Endpoint | Authentication | Effort |
| --- | --- | --- | --- |
| Claude Haiku 5.5 | `/messages` | `x-api-key` + `anthropic-version` | `output_config.effort` |
| Qwen3.8 Flash | `/messages` | `x-api-key` + `anthropic-version` | `output_config.effort` (`low`/`medium`/`xhigh`), `none` disables thinking |
| Qwen4 Max | `/messages` | `x-api-key` + `anthropic-version` | `output_config.effort` (`low`/`high`/`xhigh`), `none` disables thinking |
| GLM 5.3 / Flash, GLM 5.4 | `/chat/completions` | Bearer | `reasoning_effort` (`low`/`high`/`max`) |
| DeepSeek V4.1 Flash | `/chat/completions` | Bearer | `reasoning_effort` |
| Kimi K3.1 Pro | `/chat/completions` | Bearer | `reasoning_effort` (`low`/`high`/`max`) |
| MiniMax M4 / M3.1 Flash | `/chat/completions` | Bearer | `reasoning_effort` (`low` to `max`) |
| MiMo V2.6 Pro / Flash | `/chat/completions` | Bearer | none (thinking always on) |
| Step 5 | `/chat/completions` | Bearer | `reasoning_effort` (`low` to `max`) |
| Hy4, Hy4 flash | `/chat/completions` | Bearer | `reasoning_effort` (`none`/`high`) |

Haiku uses adaptive thinking and signed block binding controls. Signed blocks
with empty thinking text are retained; prefix mismatch controls allow stale
blocks to be dropped after changes to the system prompt or compressed history.
Qwen uses enabled/disabled thinking and unsigned reasoning, without Haiku's
binding controls or beta header. It sends effort rather than a fixed thinking
budget, leaving the configured output limit available to reasoning and text.
The Chat Completions models do not receive the native `thinking` extension.
Step 5 and Hy4 cap output at those models' 65,536 token limit. Chat Completions interleaved reasoning is replayed as `reasoning_content`.

Both protocols send `User-Agent: nagobot/1.0` and `x-opencode-session`. Callers
supply the stable conversation identifier; a client-local fallback is used for
standalone requests. Comment-only and empty SSE events are keep-alives, not JSON.
Corrupt payloads and streams missing terminal events remain errors, as does a
tool call without an id or a name. Tool arguments are returned as received,
valid JSON or not; in replayed history, arguments that are not a JSON object are
sent as `{}`. Only HTTP
and connection failures before generation begins can be retried.

Haiku input usage includes uncached input, cache reads and cache writes in the
normalized total; Chat Completions already reports total input. Cache buckets
remain available separately. Repeated cumulative usage is not added repeatedly.

Owning sources:

- [OpenCode Go endpoints and client requirements](https://opencode.ai/docs/go/)
- [Go model metadata](https://github.com/anomalyco/models.dev/tree/dev/providers/opencode-go/models)
- [OpenCode inference authentication](https://github.com/anomalyco/opencode/blob/dev/packages/console/app/src/lib/inference-proxy.ts)
- [Haiku 5.5 migration and thinking](https://platform.claude.com/docs/en/models/haiku-5-5/migration-guide)
- [Preserved thinking and binding controls](https://platform.claude.com/docs/en/build-with-claude/preserved-thinking)
