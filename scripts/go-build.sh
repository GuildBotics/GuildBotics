#!/usr/bin/env bash
# Build a Go command of this checkout with its version and source tree.
#
# Usage: scripts/go-build.sh [--embed-runtime] -o OUTPUT PACKAGE [GO BUILD ARGUMENT...]
#        scripts/go-build.sh --version
#
# The version is 0.1.0+<commit>, with .dev when tracked files differ from
# HEAD (untracked files do not count); without Git it is the commit in
# .build-commit, which `git archive` trees carry. The link sets it and the
# source tree's path in guildbotics/go/internal/base. Go's own VCS stamping is
# off, as it counts untracked files as changes.
#
# --embed-runtime copies the microVM runtime the Hub embeds -- msb and
# libkrunfw from MSB_HOME (default: ~/.microsandbox) -- into the untracked
# go/internal/environment/host/runtime/ and builds with the embed_runtime tag.
# It first installs there the runtime the go.mod microsandbox SDK pins, unless
# its msb reports that version. Without it, a build needs neither file.
set -euo pipefail
root="$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"

usage() {
    sed -n '4,5s/^# //p' "${BASH_SOURCE[0]}" >&2
    exit 2
}

version() {
    local commit dirty=""
    if commit="$(git -C "$root" rev-parse HEAD 2>/dev/null)"; then
        git -C "$root" diff --quiet HEAD || dirty=.dev
    else
        commit="$(tr -d '[:space:]' < "$root/.build-commit")"
    fi
    if ! [[ "$commit" =~ ^[0-9a-f]{40}$ ]]; then
        echo "go-build.sh: not a commit: $commit" >&2
        exit 1
    fi
    echo "0.1.0+${commit}${dirty}"
}

if [[ "${1:-}" == --version && $# -eq 1 ]]; then
    version
    exit 0
fi
embed=false
if [[ "${1:-}" == --embed-runtime ]]; then
    embed=true
    shift
fi
[[ "${1:-}" == -o && $# -ge 3 ]] || usage
output="$2"
package="$3"
shift 3

tags=()
if "$embed"; then
    home="${MSB_HOME:-$HOME/.microsandbox}"
    msb=msb
    case "$(go env GOOS)" in
        darwin) lib=libkrunfw.5.dylib ;;
        linux) lib=libkrunfw.so.5.6.1 ;;
        windows) lib=libkrunfw.dll; msb=msb.exe ;;
        *) echo "go-build.sh: unsupported Hub OS" >&2; exit 1 ;;
    esac
    pinned="$(cd "$root" && go list -m -f '{{.Version}}' github.com/superradcompany/microsandbox/sdk/go)"
    if [[ "$("$home/bin/$msb" --version 2>/dev/null)" != "msb ${pinned#v}" ]]; then
        echo "Installing microsandbox $pinned" >&2
        (cd "$root" && go run ./go/cmd/msb-runtime "$home")
    else
        echo "Reusing microsandbox $pinned" >&2
    fi
    runtime="$root/go/internal/environment/host/runtime"
    mkdir -p "$runtime"
    cp "$home/bin/$msb" "$runtime/msb"
    cp "$home/lib/$lib" "$runtime/libkrunfw"
    tags=(-tags embed_runtime)
fi

linkmode=""
if [[ "$package" == ./go/cmd/guildbotics-client && "$(go env GOOS)" == darwin ]]; then
    # Use Go's Darwin system imports without a macOS framework SDK on Linux.
    linkmode=" -linkmode=internal"
    tags=(-tags client_keychain)
fi
base=guildbotics/go/internal/base
source_root="$root"
if [[ "$package" == ./go/cmd/guildbotics ]] && command -v cygpath >/dev/null; then
    source_root="$(cygpath -m "$root")"
fi
source_arg="$base.sourceRoot=$source_root"
# go build splits -ldflags independently of the shell. Quote the full
# argument because an archived Hub build can live under Application Support.
if [[ "$source_arg" == *"'"* ]]; then
    source_arg="\"$source_arg\""
else
    source_arg="'$source_arg'"
fi
cd "$root"
# On its own: the build would go on without the version of a failed $(...).
version="$(version)"
if [[ "$package" == ./go/cmd/guildbotics-client && "$(go env GOOS)" == windows ]]; then
    # Distribute one CLI. Only its scheduled-task entry point uses the GUI
    # subsystem, so interactive commands retain normal console semantics.
    temp="$(mktemp -d)"
    trap 'rm -rf "$temp"' EXIT
    CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags '-s -w -H windowsgui' \
        -o "$temp/supervisor.exe" ./go/cmd/runner-supervisor
    path="$temp"
    if command -v cygpath >/dev/null; then path="$(cygpath -m "$temp")"; fi
    printf '{"Replace":{"go/internal/client/runner-supervisor.exe":"%s/supervisor.exe"}}\n' "$path" > "$temp/overlay.json"
    tags+=(-tags embed_supervisor -overlay "$temp/overlay.json")
fi
if [[ "$package" == ./go/cmd/guildbotics && "$(go env GOOS)" == windows ]]; then
    CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags '-s -w -H windowsgui' \
        -o "$(dirname "$output")/hub-supervisor.exe" ./go/cmd/hub-supervisor
fi
go build -buildvcs=false ${tags[@]+"${tags[@]}"} \
    -ldflags "-s -w${linkmode} -X $base.buildVersion=$version -X $source_arg" \
    -o "$output" "$@" "$package"
