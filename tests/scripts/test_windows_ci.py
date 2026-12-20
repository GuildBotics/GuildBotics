"""Check the Windows jobs against Git's path matching on a disposable tree."""

import os
import subprocess
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def test_windows_job_selection(tmp_path, monkeypatch):
    monkeypatch.setenv("GIT_CONFIG_NOSYSTEM", "1")
    monkeypatch.setenv("GIT_CONFIG_GLOBAL", os.devnull)
    subprocess.run(["git", "init", "-q"], cwd=tmp_path, check=True)
    shared = {
        ".guildbotics-ci.toml",
        "scripts/hub-forward.ps1",
        "scripts/windows-ci-image.py",
    }
    go = {
        "assets.go",
        "other/nested/source.go",
        "go/internal/client/runner-tests.ps1",
        "go.mod",
        "go.sum",
        "guildbotics/templates/locales/en.json",
        "skills/guildbotics/SKILL.md",
        "hub-update.json",
        "records/golden/data/input",
        "scripts/go-build.sh",
        "scripts/test-windows-client.sh",
    }
    forward = {"tests/scripts/test_hub_forward_windows.py"}
    for name in shared | go | forward | {"README.md"}:
        path = tmp_path / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()

    pipeline = tomllib.loads(
        (ROOT / ".guildbotics-ci.toml").read_text(encoding="utf-8")
    )
    selected = {}
    for job in pipeline["jobs"]:
        if job.get("os") == "windows" and job.get("required"):
            globs = [":(glob)" + path for path in job["paths"]]
            files = subprocess.check_output(
                ["git", "ls-files", "--others", "--", *globs], cwd=tmp_path, text=True
            )
            selected[job["name"]] = set(files.splitlines())
    assert selected == {
        "go-windows": shared | go,
        "hub-forward-windows": shared | forward,
    }
