#!/usr/bin/env bash
set -eu
cd "$(dirname "$0")/.."
exec python3 scripts/client-image.py https://deb.debian.org/debian-security "$@"
