#!/usr/bin/env bash
# Re-pin the external executor CLIs baked into the Docker image to their
# latest releases: Claude Code and Codex from npm, agy from the release
# manifest its own install.sh reads. Rewrites the pins in the Dockerfile in
# place and prints one line per CLI. Exit 0 whether or not anything changed;
# `git diff --quiet Dockerfile` tells the caller.
#
# Run by .github/workflows/executor-versions.yml. It needs network access to
# registry.npmjs.org and the agy updater host, which is why it runs on a
# GitHub runner rather than in a sandbox with a host allowlist.
set -euo pipefail

cd "$(dirname "$0")/.."
DOCKERFILE=Dockerfile
AGY_MANIFEST_BASE="https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"

current() { sed -nE "s/^.*[[:space:]]$1=([^[:space:]\\\\]*).*$/\\1/p" "$DOCKERFILE" | head -n1; }

# set_pin NAME VALUE: replace the value of an ENV or ARG pin NAME=..., keeping
# the rest of the line (a trailing " \" continuation included).
set_pin() {
  local name="$1" value="$2"
  grep -qE "[[:space:]]$name=" "$DOCKERFILE" || { echo "pin $name not found in $DOCKERFILE" >&2; exit 1; }
  sed -i -E "s|([[:space:]]$name=)[^[:space:]\\\\]*|\\1$value|" "$DOCKERFILE"
}

report() { # report LABEL OLD NEW
  if [ "$2" = "$3" ]; then echo "$1: $2 (unchanged)"; else echo "$1: $2 -> $3"; fi
}

claude_old="$(current CLAUDE_CODE_VERSION)"
codex_old="$(current CODEX_VERSION)"
agy_old="$(current AGY_VERSION)"

claude_new="$(npm view @anthropic-ai/claude-code dist-tags.latest)"
codex_new="$(npm view @openai/codex dist-tags.latest)"
[ -n "$claude_new" ] && [ -n "$codex_new" ] || { echo "npm returned no version" >&2; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

for arch in amd64 arm64; do
  curl -fsSL "$AGY_MANIFEST_BASE/linux_${arch}.json" -o "$tmp/agy-$arch.json"
  url="$(jq -er .url "$tmp/agy-$arch.json")"
  sha="$(jq -er .sha512 "$tmp/agy-$arch.json")"
  # Verify before pinning: a pin that fails its own checksum would only
  # surface at the next release build.
  curl -fsSL "$url" -o "$tmp/agy-$arch.tar.gz"
  echo "$sha  $tmp/agy-$arch.tar.gz" | sha512sum -c - >/dev/null
  arch_uc="$(echo "$arch" | tr a-z A-Z)"
  set_pin "AGY_URL_$arch_uc" "$url"
  set_pin "AGY_SHA512_$arch_uc" "$sha"
done

# The runner is amd64, so the amd64 binary can say its own version. That
# version is what the image build checks `agy --version` against.
tar -xzf "$tmp/agy-amd64.tar.gz" -C "$tmp" antigravity
agy_new="$("$tmp/antigravity" --version 2>/dev/null | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+' | head -n1)"
[ -n "$agy_new" ] || { echo "could not read agy version" >&2; exit 1; }

set_pin CLAUDE_CODE_VERSION "$claude_new"
set_pin CODEX_VERSION "$codex_new"
set_pin AGY_VERSION "$agy_new"

report claude-code "$claude_old" "$claude_new"
report codex "$codex_old" "$codex_new"
report agy "$agy_old" "$agy_new"
