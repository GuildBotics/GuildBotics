#!/usr/bin/env bash
# Build the client a Hub distributes to one system.
#
# Usage: scripts/build-client.sh windows|linux|macos OUTPUT
#
# CI and the Hub (go/internal/hubcli/clients.go) build with it. The C compilers
# come from PATH. Off macOS, the macOS client also needs Darwin headers, which
# Zig supplies: it is kept in ZIG_HOME, and downloaded only for that client.
set -euo pipefail
root="$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
[[ $# -eq 2 ]] || { sed -n '4s/^# //p' "${BASH_SOURCE[0]}" >&2; exit 2; }

# Sets zig to the verified compiler. Not for $(...): Bash turns errexit off in
# it, and a failed download or checksum would go on to the build.
fetch_zig() {
    local arch wheel sha256
    arch="$(uname -m)"
    case "$arch" in
        x86_64)
            wheel=9d/ef/494f128ea7ec3345850bbd75d2cb7b987006fb5601c37543e8fa83e5e3d4/ziglang-0.14.1-py3-none-manylinux_2_12_x86_64.manylinux2010_x86_64.musllinux_1_1_x86_64.whl
            sha256=6eb9d4d759b292c83810dbee2e9e8e3fbfbf01d864e6e9811bae711fd74e1c2f ;;
        aarch64)
            wheel=94/84/2ca431d4f7984a260b5115a5ab130c1459d0b0ed08c5ae7d4093e52cb4a3/ziglang-0.14.1-py3-none-manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64.whl
            sha256=7994b27f3cbfcedea43f9b7552e38b45857bdf0e9a45065474092dd74e7048cf ;;
        *) echo "build-client.sh: no Zig for $arch" >&2; return 1 ;;
    esac
    local home="${ZIG_HOME:?}/$sha256"
    if [[ ! -x "$home/ziglang/zig" ]]; then
        rm -rf "$home"
        mkdir -p "$home"
        curl -fsSL --retry 3 -o "$home/zig.whl" "https://files.pythonhosted.org/packages/$wheel"
        echo "$sha256  $home/zig.whl" | sha256sum -c - >&2
        python3 -m zipfile -e "$home/zig.whl" "$home"
        rm "$home/zig.whl"
        chmod +x "$home/ziglang/zig"
    fi
    zig="$home/ziglang/zig"
}

export CGO_ENABLED=1
case "$1" in
    windows) export GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc ;;
    linux)
        export GOOS=linux GOARCH=amd64
        if [[ "$(uname -m)" != x86_64 ]]; then export CC=x86_64-linux-gnu-gcc; fi ;;
    macos)
        if [[ "$(uname -s)" != Darwin ]]; then
            fetch_zig
            export CC="$zig cc -target aarch64-macos"
        fi
        export GOOS=darwin GOARCH=arm64 ;;
    *) echo "build-client.sh: unknown system: $1" >&2; exit 2 ;;
esac
exec bash "$root/scripts/go-build.sh" -o "$2" ./go/cmd/guildbotics-client
