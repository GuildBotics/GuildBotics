"""Check the capacity report and child status exposed by the CI sampler."""

import json
import subprocess
import sys
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[2] / "scripts/ci-measure-tmp.py"


def test_sampler_saves_measurements_even_when_the_command_fails(tmp_path):
    report = tmp_path / "output" / "usage.json"
    result = subprocess.run(
        [
            sys.executable,
            str(SCRIPT),
            str(report),
            sys.executable,
            "-c",
            "raise SystemExit(7)",
        ],
        capture_output=True,
        encoding="utf-8",
    )

    assert result.returncode == 7, result.stderr
    usage = json.loads(report.read_text(encoding="utf-8"))
    assert usage["path"] == "/tmp"
    assert (
        0
        <= usage["start_used_bytes"]
        <= usage["peak_used_bytes"]
        <= usage["capacity_bytes"]
    )
    assert usage["sample_interval_ms"] > 0
    assert json.loads(result.stdout.split(": ", 1)[1]) == usage
