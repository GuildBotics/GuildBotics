#!/usr/bin/env python3
"""Keep each verified build reachable by a single schema upgrade and mark
format changes as release points."""

import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STORE = "go/internal/branvil/store/schema.go"
UPGRADE = "go/internal/branvil/upgrade.go"
LOCAL = "go/internal/base/local_schema.go"
LOCAL_UPGRADE = "go/internal/hubcli/local_migration.go"


def git(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(
        ["git", "-C", str(ROOT), *args], capture_output=True, check=True
    )


def version(source: bytes, name: str, path: str) -> int:
    declaration = rb"^const " + name.encode() + rb" = ([0-9]+)\r?$"
    matches = re.findall(declaration, source, re.M)
    if len(matches) != 1:
        raise ValueError(f"Expected exactly one {name} declaration in {path}")
    return int(matches[0])


def main() -> int:
    verified = os.environ.get("GB_CI_VERIFIED_SHA", "")
    if not verified:
        print("Skipping schema-raise: GB_CI_VERIFIED_SHA is empty or unset.")
        return 0
    sha = git("rev-parse", "--verify", "--end-of-options", f"{verified}^{{commit}}")
    verified = sha.stdout.decode().strip()
    if not check_step(
        "Branvil storage format", STORE, "SchemaVersion", UPGRADE, verified
    ):
        return 1
    previous_local = at(verified, LOCAL)
    if (previous_local is not None or (ROOT / LOCAL).is_file()) and not check_step(
        "Local record format",
        LOCAL,
        "LocalRecordSchemaVersion",
        LOCAL_UPGRADE,
        verified,
        # Unversioned records predate this guard. Version 6 is the first
        # one the previous build rejects in hub-data check.
        initial=5,
    ):
        return 1
    return 0


def at(commit: str, path: str) -> bytes | None:
    if not git("ls-tree", "--name-only", commit, "--", path).stdout:
        return None
    return git("show", f"{commit}:{path}").stdout


def check_step(
    label: str,
    path: str,
    name: str,
    upgrade: str,
    verified: str,
    *,
    initial: int | None = None,
) -> bool:
    previous = at(verified, path)
    if previous is None and initial is not None:
        before = initial
    elif previous is not None:
        before = version(previous, name, path)
    else:
        raise ValueError(f"Expected exactly one {name} declaration in {path}")
    after = version((ROOT / path).read_bytes(), name, path)
    changed = at(verified, upgrade) != (ROOT / upgrade).read_bytes()
    reason = ""
    if after not in (before, before + 1):
        reason = "the checkout must keep the verified version or raise it by one"
    elif after == before and changed:
        reason = f"{Path(upgrade).name} changed without raising the verified version"
    elif after != before and initial is not None and not changed:
        reason = f"{Path(upgrade).name} must convert the previous local version"
    if reason:
        print(
            f"schema-raise failed: verified version {before}, checkout version {after}: "
            f"{reason}. Add changes to the upgrade for the still-unverified schema "
            "raise and combine them into a single step from the verified version.",
            file=sys.stderr,
        )
        return False
    print(f"schema-raise passed: verified version {before}, checkout version {after}.")
    if after != before:
        # The Hub upgrades one step at a time: this commit is released by itself.
        print(f"::release-point::{label} {before} → {after}")
    return True


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"schema-raise could not inspect the schema: {error}", file=sys.stderr)
        sys.exit(1)
