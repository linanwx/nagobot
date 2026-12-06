#!/bin/sh
# Container entrypoint: bootstrap config on first run, sync workspace
# templates, then run the given command (default: serve).
#
# Provider keys and channel tokens come from env at call time (DEEPSEEK_API_KEY,
# OPENAI_API_KEY, MOONSHOT_API_KEY, TELEGRAM_BOT_TOKEN, DISCORD_BOT_TOKEN, ...)
# — they never need to be in config.yaml, so a bare volume plus one key is a
# complete deployment. Model routing is adjusted afterwards from chat or CLI
# (nagobot set-model).
set -e

CONFIG_DIR="${HOME}/.nagobot"
CONFIG_FILE="${CONFIG_DIR}/config.yaml"

if [ ! -f "$CONFIG_FILE" ]; then
  mkdir -p "$CONFIG_DIR"
  cat > "$CONFIG_FILE" <<EOF
thread:
  provider: ${NAGOBOT_PROVIDER:-deepseek}
  modelType: ${NAGOBOT_MODEL:-deepseek-flash}
channels:
  web:
    addr: ${NAGOBOT_WEB_ADDR:-0.0.0.0:8080}
EOF
  echo "Bootstrapped ${CONFIG_FILE} (provider=${NAGOBOT_PROVIDER:-deepseek})"
fi

# External executor CLIs keep their logins in the data mount (the image sets
# CLAUDE_CONFIG_DIR and CODEX_HOME there). agy has no home override, so its
# ~/.gemini and ~/.config/antigravity are links into the mount. A real
# directory left by an older run is moved in once, not overwritten.
AGENTS_DIR="${CONFIG_DIR}/agents"
mkdir -p "${CLAUDE_CONFIG_DIR:-$AGENTS_DIR/claude}" "${CODEX_HOME:-$AGENTS_DIR/codex}" \
  "$AGENTS_DIR/agy/gemini" "$AGENTS_DIR/agy/config-antigravity" "${HOME}/.config"
link_into_mount() {
  src="$1"; dst="$2"
  if [ -d "$src" ] && [ ! -L "$src" ]; then
    cp -a "$src/." "$dst/" && rm -rf "$src"
  fi
  [ -L "$src" ] || ln -s "$dst" "$src"
}
link_into_mount "${HOME}/.gemini" "$AGENTS_DIR/agy/gemini"
link_into_mount "${HOME}/.config/antigravity" "$AGENTS_DIR/agy/config-antigravity"

# Template sync only matters for the long-running daemon; one-off CLI
# invocations (--version, cron, set-model) skip it.
if [ "$1" = "serve" ]; then
  nagobot onboard --sync
fi

exec nagobot "$@"
