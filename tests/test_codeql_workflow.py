"""Keep the CodeQL workflow's switch between per-change and daily analysis."""

import re
from pathlib import Path

import pytest
import yaml

pytestmark = pytest.mark.repo_policy

WORKFLOW = yaml.safe_load(
    (Path(__file__).resolve().parents[1] / ".github/workflows/codeql.yml").read_text(
        encoding="utf-8"
    )
)
# YAML 1.1 reads the key "on" as a boolean.
TRIGGERS = WORKFLOW[True]
JOB = WORKFLOW["jobs"]["analyze"]
WEEKLY, OTHER_DAYS = (entry["cron"] for entry in TRIGGERS["schedule"])


def _runs(event: str, *, daily: str, ref: str = "topic", cron: str = "") -> bool:
    values = {
        "github.event_name": event,
        "github.event.schedule": cron,
        "github.event.repository.default_branch": "main",
        "github.ref_name": ref,
        "github.ref_protected": ref == "main",
        "vars.CODEQL_DAILY": daily,
    }
    expression = re.sub(
        r"(?:github|vars)\.[\w.]+", lambda name: repr(values[name[0]]), JOB["if"]
    )
    expression = expression.replace("&&", " and ").replace("||", " or ")
    return bool(eval(expression, {"__builtins__": {}}))


@pytest.mark.parametrize("daily", ["", "false", "true"])
def test_what_starts_an_analysis(daily: str) -> None:
    per_change = daily != "true"
    assert _runs("pull_request", daily=daily) is per_change
    assert _runs("push", daily=daily, ref="main") is per_change
    assert not _runs("push", daily=daily)
    assert _runs("workflow_dispatch", daily=daily, ref="main")
    assert _runs("schedule", daily=daily, ref="main", cron=WEEKLY)
    assert _runs("schedule", daily=daily, ref="main", cron=OTHER_DAYS) is not per_change


def test_daily_schedule_covers_each_day_once_and_every_configuration() -> None:
    days: list[int] = []
    for cron in (WEEKLY, OTHER_DAYS):
        minute, hour, day, month, weekdays = cron.split()
        assert (minute, hour, day, month) == ("0", "21", "*", "*")
        first, _, last = weekdays.partition("-")
        days.extend(range(int(first), int(last or first) + 1))
    assert sorted(days) == list(range(7))
    # A release tag starts nothing, as the workflow follows only branches.
    assert TRIGGERS["push"] == {"branches": ["**"]}
    assert "max_paths" in TRIGGERS["workflow_dispatch"]["inputs"]
    assert JOB["strategy"]["fail-fast"] is False
    assert [entry["category"] for entry in JOB["strategy"]["matrix"]["include"]] == [
        "actions",
        "python",
        "javascript-typescript",
        "go",
        "go/windows-client",
        "go/macos-client",
        "go/macos-hub",
    ]
