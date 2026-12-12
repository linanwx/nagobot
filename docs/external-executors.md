# External executors: install and sign-in

A dispatched subagent can run in the operator's own agent CLI instead of the
native runner (design notes in CLAUDE.md, "External executors"). This page is
the operator side: getting the three CLIs installed and signed in.

## Container (Docker)

The image ships `claude`, `codex` and `agy` with self-update off. Upgrading
them means pulling a newer image. Their versions are pinned in the
Dockerfile; every Monday `.github/workflows/executor-versions.yml` re-pins
them to the latest releases (`scripts/update-executor-versions.sh`) and opens
a PR from `bot/executor-versions`, and a scheduled session adds any model
name changes the releases bring (this page, the `consult-another-model`
skill) to the same PR. Merging it and cutting a normal release ships them.

Only `/root/.nagobot` survives an image pull, so every login is kept there:

| CLI | credentials | how it lands in the mount |
|---|---|---|
| Claude Code | `CLAUDE_CODE_OAUTH_TOKEN` env, or `agents/claude/.credentials.json` | `CLAUDE_CONFIG_DIR` |
| Codex | `agents/codex/auth.json` | `CODEX_HOME` |
| agy | `agents/agy/gemini/antigravity-cli/antigravity-oauth-token` | entrypoint links `~/.gemini` |

Sign in once per container:

```bash
# Claude: on any machine with a browser, mint a one-year token,
# then put it in .env as CLAUDE_CODE_OAUTH_TOKEN=... and recreate the container.
claude setup-token

# Codex: device-code login inside the container.
docker compose exec -it <service> codex login --device-auth

# agy: inside the container, choose Google sign-in, open the printed URL
# elsewhere and paste the code back.
docker compose exec -it <service> agy
```

Rules that matter:

- **Do not copy a Codex `auth.json` between machines.** Codex refreshes its
  tokens about every 8 days and rotates the refresh token, so two copies
  invalidate each other. Each container signs in on its own.
- **Do not mount host credentials into the container.** On macOS they are in
  the Keychain and cannot be mounted, and Codex has the rotation problem above.
- agy picks file storage on its own when there is no system keyring. agy 1.0.x
  had a bug where a fresh process ignored that file; check with
  `docker compose exec <service> agy -p "say ok"` after signing in.

Then enable them in `config.yaml`:

```yaml
executors:
  allowedRoots: ["discord:<your user id>"]   # only your own sessions; omit (or "*") for every session
  executors:
    antigravity: {driver: agy-cli, command: agy, model: gemini-4-neon-high}
    claude:      {driver: claude-cli, command: claude}
    codex:       {driver: codex-app, command: codex}
```

## Native install (macOS / Linux service)

Install each CLI normally and sign in once in a terminal **as the user the
nagobot service runs as** (`claude`, `codex login`, `agy`). On macOS the
logins go to the Keychain, on Linux to the home directory. A Linux systemd
service running as root needs the logins made as root.

## Routing an agent to an executor by default

Instead of naming `executor` on every dispatch, a `thread.models` agent or
specialty rule can carry `executor` in place of `provider`. `modelType` is then
the agent's own model id (for agy, see `agy models`; the effort tier is part of
the id, e.g. `gemini-4-hydrogen-medium`).

```yaml
thread:
  models:
    - type: specialty
      name: search
      executor: antigravity
      modelType: gemini-4-hydrogen-medium
```

Only new subagents/forks dispatched with that agent named are routed. The rule
is never skipped: a main session running the agent fails its turn with an
error (external agents cannot be controlled like a native turn, so they only
run dispatched subagents), and a dispatch the rule cannot serve (executor not
configured, conversation outside `allowedRoots`) is refused rather than falling
back to the next rule. To run such an agent natively in one dispatch, pass
`provider` and `model`. `nagobot set-model --list` shows these rules as
`executor:<name> / <model>`.
