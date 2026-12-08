"""Reject invalid launcher arguments before looking up build or service tools."""

import os
import subprocess
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).resolve().parents[2] / "scripts"


@pytest.mark.parametrize(
    ("script", "args", "error"),
    [
        ("dev.sh", ["--data-dir"], "Missing value for --data-dir"),
        ("dev.sh", ["--unexpected"], "Unknown argument: --unexpected"),
        ("hub-server.sh", ["install", "--unexpected"], "No options are accepted."),
    ],
)
def test_launcher_rejects_invalid_arguments_without_starting(
    tmp_path, script, args, error
):
    result = subprocess.run(
        [str(SCRIPTS / script), *args],
        cwd=tmp_path,
        env={**os.environ, "HOME": str(tmp_path)},
        capture_output=True,
        encoding="utf-8",
    )

    assert result.returncode != 0
    assert error in result.stderr
    assert list(tmp_path.iterdir()) == []
