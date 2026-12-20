#!/usr/bin/env bash
set -euo pipefail
export TMPDIR="$(cygpath -u "$TEMP")"
bash scripts/go-build.sh -o target/client/guildbotics.exe ./go/cmd/guildbotics-client
scratch="$(mktemp -d)"
cp target/client/guildbotics.exe "$scratch/guildbotics.exe"
source="$PWD"
cd "$scratch"
moved=()
restore_source() {
  local status=0
  for dir in "${moved[@]}"; do
    mv "$source/$dir.source-away" "$source/$dir" || status=$?
  done
  return "$status"
}
trap restore_source EXIT
for dir in guildbotics skills; do
  mv "$source/$dir" "$source/$dir.source-away"
  moved+=("$dir")
done
mkdir -p "$scratch/home/.codex"
export USERPROFILE="$(cygpath -w "$scratch/home")" GUILDBOTICS_HOME="$(cygpath -w "$scratch/home/.guildbotics")" CODEX_HOME="$(cygpath -w "$scratch/home/.codex")"
export HOME="$scratch/home" GIT_CONFIG_GLOBAL="$(cygpath -w "$scratch/home/.gitconfig")"
./guildbotics.exe version
./guildbotics.exe --help
./guildbotics.exe install --skip-cleanup
test -f "$scratch/home/.guildbotics/bin/guildbotics-runner.exe"
test -f "$scratch/home/.gitconfig"
./guildbotics.exe install
test -f "$scratch/home/.agents/skills/guildbotics/SKILL.md"
