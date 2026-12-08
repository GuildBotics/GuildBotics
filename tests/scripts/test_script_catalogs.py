"""Check generated repository files through their command lines."""

import shutil
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]


@pytest.mark.parametrize(
    ("script", "generated", "damaged"),
    [
        (
            "generate-environment-catalog.py",
            "guildbotics/templates/environment",
            "cli_provision.json",
        ),
        ("generate-wire-schema.py", "wire/schema", "CopiedFile.json"),
    ],
)
def test_catalog_cli_detects_drift_and_restores_the_file(
    tmp_path, script, generated, damaged
):
    copy = tmp_path / "scripts" / script
    copy.parent.mkdir()
    shutil.copyfile(ROOT / "scripts" / script, copy)
    output = tmp_path / generated
    shutil.copytree(
        ROOT / generated, output, ignore=shutil.ignore_patterns("__pycache__")
    )
    file = output / damaged
    expected = file.read_bytes()

    def run(*args):
        return subprocess.run(
            [sys.executable, str(copy), *args],
            capture_output=True,
            encoding="utf-8",
        )

    assert run("--check").returncode == 0
    file.write_text("{}\n", encoding="utf-8")
    obsolete = output / "Obsolete.json"
    if script == "generate-wire-schema.py":
        obsolete.write_text("{}\n", encoding="utf-8")
    assert run("--check").returncode == 1
    assert file.read_text(encoding="utf-8") == "{}\n"
    result = run()
    assert result.returncode == 0, result.stderr
    assert file.read_bytes() == expected
    assert not obsolete.exists()
