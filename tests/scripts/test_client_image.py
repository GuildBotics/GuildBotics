"""Exercise the two-platform report at its container boundary."""

import os
import subprocess
from pathlib import Path


def test_client_security_report(tmp_path: Path) -> None:
    docker = tmp_path / "docker"
    docker.write_text(
        """#!/bin/sh
set -eu
bash -n
case "$*" in
  *linux/amd64*) echo Listing...
    echo 'libexpat1/oldstable-security 2.5.0-1+deb12u6 amd64 [upgradable from: 2.5.0-1+deb12u5]' ;;
  *linux/arm64*) echo Listing...
    case "$RESULT" in
      failed) exit 1 ;;
      unreadable) echo truncated ;;
    esac ;;
  *) exit 2 ;;
esac
"""
    )
    docker.chmod(0o755)
    for result in ("current", "failed", "unreadable"):
        run = subprocess.run(
            ["bash", "scripts/check-client-image.sh"],
            cwd=Path(__file__).resolve().parents[2],
            env={"PATH": f"{tmp_path}:{os.defpath}", "RESULT": result},
            capture_output=True,
            text=True,
        )
        assert "libexpat1 2.5.0-1+deb12u5 -> 2.5.0-1+deb12u6" in run.stdout
        assert "1 pending" in run.stdout
        if result == "current":
            assert run.returncode == 0, run.stderr
            assert "0 pending" in run.stdout
        else:
            assert run.returncode != 0
            assert "linux/arm64:" in run.stderr
            assert "0 pending" not in run.stdout
