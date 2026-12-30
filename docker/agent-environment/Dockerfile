# The base image of the agent environment for developing GuildBotics itself.
#
# GuildBotics' default base image (Debian with curl, the compilers and git) lets an
# agent run the AI CLI tools but not this repository's own build and tests.
# This image adds everything the Linux CI uses, so a member turn inside the
# isolated environment can run the same checks as `.guildbotics-ci.toml`, whose
# jobs run in this image:
#
#   - Python (uv-managed; the version `requires-python` allows) for `uv sync`,
#     ruff, mypy, pylint and pytest
#   - Node.js 24, as the Desktop workflows run it, for the frontend checks of
#     the CI jobs (in the environment snapshot, the build's own Node.js, at the
#     version GuildBotics pins, replaces it)
#   - Go at the version of go.mod and C cross-compilers for cgo
#   - Playwright's Chromium with its system libraries for `npm run e2e`
#   - lychee, for the Markdown link check
#
# It keeps what GuildBotics' build recipe expects of a base image: curl and
# tar, gcc, g++ and make, and no bubblewrap (see the last step). GuildBotics
# installs Node.js and the AI CLI tools on top when it builds the environment
# snapshot.
#
# `scripts/build-agent-environment-image.sh` builds it for every architecture
# the workspace's devices run, loads it on the building device and into the
# CI runner of the workspace's code host, and declares the digests in the
# workspace's environment declaration (`image:` in
# `config/intelligences/agent_environment.yml`); the other devices load the
# archive it prints. The image is per CPU architecture: the environment runs
# the device's own CPU, so the declaration names one digest per
# architecture. The turn's
# HOME is the environment's own /opt/guildbotics/home, not the one this image
# was built with, so nothing below lives under /root: interpreters and toolchains sit under /opt
# and are reached through /usr/local/bin and the ENV settings, which the
# environment passes to every process it starts.
FROM node:24.24.0-bookworm-slim

ARG UV_VERSION=0.14.0
ARG PYTHON_VERSION=3.15
# The `go` line of go.mod, and the release archives' published SHA-256.
ARG GO_VERSION=1.27.5
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG LYCHEE_VERSION=0.24.2
# Keep in step with `@playwright/test` in package-lock.json; a newer
# lock file makes `npm run e2e:install` fetch the matching browser at run time.
ARG PLAYWRIGHT_VERSION=1.66.1

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update --error-on=any \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends \
        ca-certificates curl git \
        g++ make gcc-mingw-w64-x86-64-win32 \
        procps python3 unzip \
    && if [ "$(dpkg --print-architecture)" = arm64 ]; then \
        apt-get install -y --no-install-recommends gcc-x86-64-linux-gnu libc6-dev-amd64-cross; \
    fi \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/*

# uv, at the version GuildBotics' recipe installs, and a managed Python kept
# outside any home directory. `python3.15` on PATH is how `uv sync` finds it
# even without the ENV; Debian's own python3 (3.11) is left alone.
ENV UV_PYTHON_INSTALL_DIR=/opt/uv/python
RUN arch="$(uname -m)" \
    && archive="uv-${arch}-unknown-linux-gnu" \
    && curl -fsSL "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/${archive}.tar.gz" \
        | tar -xz -C /usr/local/bin --strip-components=1 "${archive}/uv" "${archive}/uvx" \
    && uv python install "${PYTHON_VERSION}" \
    && python="$(uv python find "${PYTHON_VERSION}")" \
    && ln -s "${python}" "/usr/local/bin/python${PYTHON_VERSION}" \
    && "python${PYTHON_VERSION}" --version

# Go, under /opt and on PATH through /usr/local/bin. GOTOOLCHAIN=local keeps
# the `go` command from fetching another toolchain for the module.
ENV GOTOOLCHAIN=local
RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        arm64) sha256="${GO_SHA256_ARM64}" ;; \
        amd64) sha256="${GO_SHA256_AMD64}" ;; \
        *) echo "no Go checksum for ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
    && echo "${sha256}  /tmp/go.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/go.tar.gz -C /opt \
    && rm /tmp/go.tar.gz \
    && ln -s /opt/go/bin/go /opt/go/bin/gofmt /usr/local/bin/ \
    && go version

# lychee, for the CI's markdown-links job. The static musl
# build: the x86_64 glibc build wants a newer glibc than bookworm has.
RUN arch="$(uname -m)" \
    && archive="lychee-${arch}-unknown-linux-musl" \
    && curl -fsSL "https://github.com/lycheeverse/lychee/releases/download/lychee-v${LYCHEE_VERSION}/${archive}.tar.gz" \
        | tar -xz -C /usr/local/bin --strip-components=1 "${archive}/lychee" \
    && lychee --version

# Playwright's Chromium and the system libraries it needs, outside any home
# directory so `npm run e2e` finds it at the turn's HOME too.
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
RUN npx --yes "playwright@${PLAYWRIGHT_VERSION}" install --with-deps chromium \
    && npm cache clean --force \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/*

# Codex enforces its permission profile with the bubblewrap it bundles, but
# prefers one installed in the image, and Debian's 0.8.0 cannot exec Codex's
# helper: every Codex session then fails to start. Nothing above installs it;
# this fails the build if a package added later pulls it in.
RUN ! command -v bwrap
# Check the final package set, including the libraries Playwright pulled in.
RUN dpkg-query -W -f='${source:Package}\n' > /tmp/sources \
    && ! grep -Fx imagemagick /tmp/sources \
    && rm /tmp/sources
