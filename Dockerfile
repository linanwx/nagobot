# Multi-stage build. The runtime image is python:slim, NOT scratch/distroless
# or bare debian: the exec tool is the agent's hands — whatever is installed
# here is the agent's capability ceiling inside a container. The toolset below
# is curated against actual nagobot features, not a kitchen sink:
#
#   - python3 + document/data libs: workspace scripts (mail.py etc.) and the
#     bidding workflows read docx/xlsx/pdf and crunch tables
#   - poppler-utils: read_file's PDF guidance says "exec pdftotext/pdftoppm" —
#     without poppler that path is dead in a container (native PDF was removed
#     in v1.6.6)
#   - node + playwright-cli + chromium: browser automation is a MAIN path, not
#     an edge case — the search agent reaches for playwright-cli whenever a
#     page needs a real browser. See the browser section below for why these are
#     baked in rather than installed at runtime.
#   - ripgrep/zip/sqlite3: search, attachments, light storage
#   - fonts-noto-cjk: without it headless chromium renders every CJK glyph as a
#     box. Screenshots of Chinese pages are the common case here, so the font is
#     as load-bearing as the browser itself.
#
# Deliberately NOT installed: torch/transformers (no local inference — embedding
# is remote), ffmpeg (transcription is provider-side via audio-capable models;
# add it only if media manipulation demand shows up).
# Where the nagobot binary comes from. CI builds it on the runner (with the Go
# build cache warm) and passes BINARY_SOURCE=prebuilt with the file at
# dist/nagobot; a plain local `docker build` keeps compiling from source.
# BuildKit only builds the stage the final COPY reaches, so the unused one
# costs nothing.
#
# The prebuilt path exists because compiling inside the image was the longest
# step on the release critical path: COPY . . invalidates the stage on every
# commit, and the container has no Go build cache, so each release recompiled
# the whole tree from scratch (~50-90s per architecture).
ARG BINARY_SOURCE=source

# --platform=$BUILDPLATFORM: the Go build always runs on the runner's native
# arch and CROSS-compiles to $TARGETARCH, never under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build-source
ARG VERSION=dev
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -ldflags="-s -w -X github.com/linanwx/nagobot/cmd.Version=${VERSION}" \
    -o /nagobot .

FROM scratch AS build-prebuilt
COPY --chmod=755 dist/nagobot /nagobot

FROM build-${BINARY_SOURCE} AS build

FROM python:3.12-slim-bookworm
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates tzdata curl git jq \
    poppler-utils ripgrep zip unzip xz-utils sqlite3 \
    fonts-noto-cjk \
    && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir \
    requests pyyaml beautifulsoup4 lxml pandas openpyxl python-docx pypdf \
    pillow markdown

# Node from nodejs.org, NOT from apt. Debian bookworm ships node 18 and always
# will, while playwright-core has required node >=20 since 1.62 — so the apt
# package cannot run the browser tooling at all, no matter when the image is
# rebuilt. This was not theoretical: the deployed bot hit exactly that wall and
# hand-installed its own node into the data volume to get around it.
# Installing into /usr/local also means PATH resolves it ahead of any leftover
# /usr/bin/node, so there is one node in the image and no version roulette.
ENV NODE_VERSION=24.24.0
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) NODE_ARCH=x64 ;; \
      arm64) NODE_ARCH=arm64 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${NODE_ARCH}.tar.xz" -o /tmp/node.tar.xz; \
    tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner; \
    rm /tmp/node.tar.xz; \
    node --version; \
    npm --version

# Browser stack, baked into the image layer on purpose.
#
# Two constraints make the placement load-bearing, and both are easy to get
# wrong:
#
#   1. This RUN must stay ABOVE the NPM_CONFIG_PREFIX block below. That prefix
#      points into the data volume, so installing after it would put the CLI at
#      a path the runtime bind mount hides — the package would vanish the first
#      time a real deployment started.
#   2. PLAYWRIGHT_BROWSERS_PATH is pinned to an image path. The default is
#      ~/.cache, which is the container's writable layer: the browser survives
#      restarts but NOT a `docker compose pull`. That is precisely how a
#      deployed bot ended up re-downloading ~350MB of chromium into a layer
#      that the next image upgrade discards.
#
# The CLI version is pinned rather than tracking @latest because a playwright
# release binds to one exact chromium build (1.67 -> chromium-1259). An
# unpinned upgrade would leave the image's browser unusable and silently pull a
# new one at runtime, back into the throwaway layer. third-party-skill-setup
# therefore tells the agent to USE what is here, not to install or upgrade it.
#
# NO_UPDATE_NOTIFIER silences the CLI's once-a-day "Update available … Run
# `npm install -g @playwright/cli@latest`" banner. It lands in the exec output
# the model reads, and following it is exactly the upgrade described above.
ENV PLAYWRIGHT_CLI_VERSION=0.1.27 \
    PLAYWRIGHT_BROWSERS_PATH=/usr/local/ms-playwright \
    NO_UPDATE_NOTIFIER=1
RUN set -eux; \
    npm install -g "@playwright/cli@${PLAYWRIGHT_CLI_VERSION}"; \
    apt-get update; \
    playwright-cli install-browser --with-deps chromium; \
    rm -rf /var/lib/apt/lists/* /root/.npm; \
    playwright-cli --version

# Without this the image installs a browser it then refuses to use: with no
# config, playwright-cli defaults to channel "chrome" and dies with "Chromium
# distribution 'chrome' is not found at /opt/google/chrome/chrome" — it looks
# for the SYSTEM Google Chrome, which no container has. It lives at the global
# path (~/.playwright) rather than a project's .playwright/ so it applies from
# any working directory the agent happens to run in.
#
# `chromiumSandbox: false` is what makes it work as root, and it is deliberately
# NOT expressed as `channel: "chromium"` even though upstream's own installer
# writes it that way. Both disable the sandbox, but the channel form also pins
# execution to the FULL chromium binary, and measured in this image that costs
# 777MB resident versus 394MB for the headless shell that playwright picks on
# its own. The deployment runs three bots on 3.7GB of RAM, so that difference
# decides whether two of them can hold a browser open at the same time.
# Full chromium stays installed for the headed/extension paths; it is simply
# not what a default headless run pays for.
RUN mkdir -p /root/.playwright && printf '%s\n' \
    '{' \
    '  "browser": {' \
    '    "browserName": "chromium",' \
    '    "launchOptions": { "chromiumSandbox": false }' \
    '  }' \
    '}' > /root/.playwright/cli.config.json

# Camoucat (formerly Camoufox): an anti-detect Firefox for pages that block
# playwright-cli's chromium. The camoucat skill is what uses it. It gets its own
# venv because it needs playwright <1.63 and must not touch the system
# packages. The layer sits above the executor CLIs, which are re-pinned weekly,
# so that a re-pin does not make every deployment pull this layer again: it is
# ~3GB, 2GB of it the fonts of the operating systems the browser can claim.
#
# The pip package pairs with exactly one browser build (its browser-pin.json),
# so version, URLs and sha256 move together; the grep fails the build when they
# do not. `camoucat fetch` is not used: it asks the GitHub API, whose anonymous
# rate limit is shared by everything on a CI runner's IP. fpgen's model is
# otherwise downloaded on first launch, into the throwaway layer.
ARG CAMOUCAT_URL_AMD64=https://github.com/daijro/camoucat/releases/download/v159.0-beta.48/camoucat-159.0-beta.48-lin.x86_64.zip \
    CAMOUCAT_SHA256_AMD64=712e6b1c7485e040ac12b37444730c59623b79276260b99bb7c77295ac6d170b \
    CAMOUCAT_URL_ARM64=https://github.com/daijro/camoucat/releases/download/v159.0-beta.48/camoucat-159.0-beta.48-lin.arm64.zip \
    CAMOUCAT_SHA256_ARM64=c3e1fb4aa9106180140fdda723c061e6f193aee0ad8a07e5f27000ede421955a
ENV CAMOUCAT_VERSION=0.5.12 \
    CAMOUCAT_BROWSER_VERSION=159.0-beta.48 \
    CAMOUCAT_EXECUTABLE_PATH=/opt/camoucat/browser/camoucat-bin \
    CAMOUCAT_TELEMETRY=0
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) CAMOUCAT_URL="$CAMOUCAT_URL_AMD64"; CAMOUCAT_SHA="$CAMOUCAT_SHA256_AMD64" ;; \
      arm64) CAMOUCAT_URL="$CAMOUCAT_URL_ARM64"; CAMOUCAT_SHA="$CAMOUCAT_SHA256_ARM64" ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    python -m venv /opt/camoucat; \
    /opt/camoucat/bin/pip install --no-cache-dir "camoucat==${CAMOUCAT_VERSION}"; \
    grep -F "\"v${CAMOUCAT_BROWSER_VERSION}\"" /opt/camoucat/lib/python3*/site-packages/camoucore/camoucat/browser-pin.json; \
    /opt/camoucat/bin/python -c "from camoucore.fpgen_model import ensure_fpgen_model; ensure_fpgen_model()"; \
    curl -fsSL "$CAMOUCAT_URL" -o /tmp/camoucat.zip; \
    echo "${CAMOUCAT_SHA}  /tmp/camoucat.zip" | sha256sum -c -; \
    unzip -q /tmp/camoucat.zip -d /opt/camoucat/browser; \
    rm /tmp/camoucat.zip; \
    apt-get update; \
    /opt/camoucat/bin/playwright install-deps firefox; \
    rm -rf /var/lib/apt/lists/*

# External executors: the owner's membership agent CLIs, which a dispatched
# subagent can run in (`executors:` in config.yaml). Baked into the image
# layer for the same reason as the browser stack: installed above the
# NPM_CONFIG_PREFIX block, so the data mount cannot hide them and an image
# upgrade is what upgrades them. Self-update is off for all three; an
# updater writing into the throwaway layer would be undone by the next pull.
#
# All three are pinned, and the pins are maintained by
# scripts/update-executor-versions.sh (weekly, via
# .github/workflows/executor-versions.yml, which opens a PR). agy is pinned
# by tarball URL + sha512 as read from the release manifest its install.sh
# uses; install.sh itself is not run (it installs into ~/.local/bin and then
# runs `agy install`, which edits shell rc files). It used to read the
# manifest at build time, but the registry layer cache keys on this text, so
# an unchanged line kept serving whatever agy the cache was first built with.
#
# Credentials do NOT live here. CLAUDE_CONFIG_DIR / CODEX_HOME point into the
# data mount, and the entrypoint links ~/.gemini (agy has no home override)
# there too, so a login survives `docker compose pull`. See
# docs/external-executors.md for how to log each one in.
ARG AGY_URL_AMD64=https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.1-5833254750781440/linux-x64/cli_linux_x64.tar.gz \
    AGY_SHA512_AMD64=30b9f46b8d3574f6b264ea4599d98ef026e32b46e0bcb1605221d8e2796968adf7ab5e5fafefde73719bca5fc3cc481fdc2716061d0463c76961533e3ebcf2c0 \
    AGY_URL_ARM64=https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.1-5833254750781440/linux-arm/cli_linux_arm64.tar.gz \
    AGY_SHA512_ARM64=285b61051acd1d6ff45caf837e7ec8c967fd19ebaae3f9f497f1e1518d90c7eed0cff59a5d210d59f52488655868e405f4fef4cd3d9c9908cd7288edf75cd474
ENV CLAUDE_CODE_VERSION=2.1.353 \
    CODEX_VERSION=0.179.0 \
    AGY_VERSION=1.6.1 \
    DISABLE_AUTOUPDATER=1 \
    AGY_CLI_DISABLE_AUTO_UPDATE=1 \
    CLAUDE_CONFIG_DIR=/root/.nagobot/agents/claude \
    CODEX_HOME=/root/.nagobot/agents/codex
RUN set -eux; \
    npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" "@openai/codex@${CODEX_VERSION}"; \
    rm -rf /root/.npm; \
    case "$TARGETARCH" in \
      amd64) AGY_URL="$AGY_URL_AMD64"; AGY_SHA="$AGY_SHA512_AMD64" ;; \
      arm64) AGY_URL="$AGY_URL_ARM64"; AGY_SHA="$AGY_SHA512_ARM64" ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "$AGY_URL" -o /tmp/agy.tar.gz; \
    echo "${AGY_SHA}  /tmp/agy.tar.gz" | sha512sum -c -; \
    tar -xzf /tmp/agy.tar.gz -C /tmp antigravity; \
    install -m755 /tmp/antigravity /usr/local/bin/agy; \
    rm -f /tmp/agy.tar.gz /tmp/antigravity; \
    claude --version | grep -F "$CLAUDE_CODE_VERSION"; \
    codex --version | grep -F "$CODEX_VERSION"; \
    agy --version | grep -F "$AGY_VERSION"

COPY --from=build /nagobot /usr/local/bin/nagobot
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh

# Marks the container environment; `nagobot update` refuses to self-update
# when set — updating a container means pulling a new image.
ENV NAGOBOT_CONTAINER=1

# Runtime installs must survive image upgrades: anything the agent adds with
# `pip install` / `npm install -g` lands under the data mount, not in the
# container layer that the next `docker compose pull` throws away.
#
# Note the PATH order: the data mount comes FIRST, so an agent-installed
# package shadows the image's copy of the same tool. That is the intended
# behaviour for tools the agent adds itself, but it means a stray
# `npm install -g @playwright/cli` at runtime silently overrides the pinned CLI
# above and pairs it with the image's older chromium. Deployments upgrading
# into this image should clear any pre-existing runtime/ tree once.
ENV PYTHONUSERBASE=/root/.nagobot/runtime/python \
    PIP_USER=1 \
    NPM_CONFIG_PREFIX=/root/.nagobot/runtime/npm \
    PATH=/root/.nagobot/runtime/python/bin:/root/.nagobot/runtime/npm/bin:$PATH

# config.yaml + workspace (sessions, memory, skills) all live here.
VOLUME /root/.nagobot
EXPOSE 8080

ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["serve"]
