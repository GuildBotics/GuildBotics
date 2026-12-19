#!/usr/bin/env bash
# Build the macOS image of the CI jobs of this repository on this Mac: the
# base image's macOS and Command Line Tools, with the Go version of go.mod.
#
# Usage: scripts/macos-ci-image.sh DIRECTORY
#
# DIRECTORY is the "macOS VM directory" that `guildbotics runner doctor`
# prints. Run it again after the Go version, the base image or this script
# changed. The image's name is a SHA-256 of what is in it, so results and
# caches of other contents are never reused, and building the same contents
# changes nothing. The running runner uses the new image for its next job.
set -euo pipefail

home="${1:?Usage: scripts/macos-ci-image.sh DIRECTORY}"
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tart=/opt/homebrew/bin/tart
base=ghcr.io/cirruslabs/macos-tahoe-base:latest
reference=guildbotics/macos-ci:dev
building=build
go_version="$(awk '$1 == "go" { print $2 }' "${repo_root}/go.mod")"

# Runs in the VM with the Go version as its argument. What it prints last,
# after the marker line, is the contents the image is named after.
# shellcheck disable=SC2016 # expanded in the VM
setup='
set -euo pipefail
curl -fsSL "https://go.dev/dl/go$1.darwin-arm64.tar.gz" | sudo tar -C /usr/local -xzf -
sudo mkdir -p /usr/local/bin
sudo ln -sf /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/
echo "int main(void) { return 0; }" >"$TMPDIR/probe.c"
clang -o "$TMPDIR/probe" "$TMPDIR/probe.c"
"$TMPDIR/probe"
rm "$TMPDIR/probe" "$TMPDIR/probe.c"
df -h /System/Volumes/Data
echo "== contents"
sw_vers
pkgutil --pkgs | grep "^com.apple.pkg.CLTools" | xargs -n 1 pkgutil --pkg-info | grep -v "^install-time"
xcode-select -p
clang --version
git --version
/usr/local/bin/go version
brew list --versions
sync
'

mkdir -p "${home}/tart"
home="$(cd "${home}" && pwd)"
# Other repositories register their images in the same record.
[ -e "${home}/images.json" ] || echo '{}' >"${home}/images.json"
if ! jq -e 'type == "object"' "${home}/images.json" >/dev/null; then
    echo "${home}/images.json cannot be read. Delete it, then register every image again." >&2
    exit 1
fi
export TART_HOME="${home}/tart" TART_NO_AUTO_PRUNE=1
work="$(mktemp -d)"
vm=""
cleanup() {
    if [ -n "${vm}" ] && kill -INT "${vm}" 2>/dev/null; then wait "${vm}" || true; fi
    "${tart}" delete "${building}" >/dev/null 2>&1 || true
    rm -rf "${work}"
}
trap cleanup EXIT

"${tart}" delete "${building}" >/dev/null 2>&1 || true
"${tart}" pull "${base}"
"${tart}" clone "${base}" "${building}"
"${tart}" run --no-graphics "${building}" &
vm=$!
for attempt in $(seq 60); do
    if "${tart}" exec "${building}" /usr/bin/true 2>/dev/null; then break; fi
    if [ "${attempt}" = 60 ] || ! kill -0 "${vm}" 2>/dev/null; then
        echo "The VM did not start." >&2
        exit 1
    fi
    sleep 5
done
"${tart}" exec "${building}" /usr/bin/env PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin TMPDIR=/tmp \
    /bin/bash -c "${setup}" setup "${go_version}" | tee "${work}/output"
# The connection ends with the VM.
"${tart}" exec "${building}" sudo /sbin/shutdown -h now || true
wait "${vm}"
vm=""

{ sed '1,/^== contents$/d' "${work}/output"; printf '%s' "${setup}"; } >"${work}/contents"
digest="$(shasum -a 256 "${work}/contents" | cut -d ' ' -f 1)"
image="image-${digest}"
if [ ! -d "${TART_HOME}/vms/${image}" ]; then "${tart}" rename "${building}" "${image}"; fi
before="$(jq -r --arg name "${reference}" '.[$name] // empty' "${home}/images.json")"
jq --arg name "${reference}" --arg digest "sha256:${digest}" '.[$name] = $digest' \
    "${home}/images.json" >"${home}/images.json.new"
mv "${home}/images.json.new" "${home}/images.json"
if [ -n "${before}" ] && ! grep -qF "${before}" "${home}/images.json"; then
    "${tart}" delete "image-${before#sha256:}" || true
fi
echo "Built ${reference} sha256:${digest}"
