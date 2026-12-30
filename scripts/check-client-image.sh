#!/usr/bin/env bash
# Compare the complete build environment with a fresh security-only index.
set -euo pipefail
cd "$(dirname "$0")/../go/internal/hubcli"
image=$(sed -n 's/^[[:space:]]*Image: *"\(golang:[^"]*@sha256:[a-f0-9]\{64\}\)",$/\1/p' clients.go)
test -n "$image"
recipe=$(cat client-image.sh)
test -n "$recipe"
status=0
for arch in amd64 arm64; do
    echo "linux/$arch $image"
    if ! report=$(docker run --rm -i --platform "linux/$arch" "$image" bash -euo pipefail -s -- "$arch" <<SCRIPT
export LC_ALL=C
test "\$(dpkg --print-architecture)" = "\$1"
(
$recipe
) >&2
echo 'deb https://deb.debian.org/debian-security bookworm-security main' >/etc/apt/sources.list
apt-get -o Acquire::EnableSrvRecords=false update --error-on=any >&2
test -s /var/lib/apt/lists/*_bookworm-security_main_binary-\$1_Packages*
apt list --upgradable
SCRIPT
    ); then
        echo "linux/$arch: check failed" >&2
        status=1
        continue
    fi
    if ! awk '
        NR == 1 && $0 == "Listing..." { next }
        NF == 6 && $4 == "[upgradable" && $5 == "from:" && /]$/ {
            split($1, pkg, "/")
            print pkg[1], substr($6, 1, length($6)-1), "->", $2
            count++
            next
        }
        { bad=1 }
        END { if (!NR || bad) exit 1; print count+0, "pending" }
    ' <<<"$report"; then
        echo "linux/$arch: unreadable results" >&2
        status=1
    fi
done
exit "$status"
