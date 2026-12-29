"""Keep the CodeQL workflow's switch between per-change and daily analysis."""

import json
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


def _runs(event: str, *, daily: str, ref: str = "topic") -> bool:
    values = {
        "github.event_name": event,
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


def test_triggers_and_configurations() -> None:
    assert set(TRIGGERS) == {"workflow_dispatch", "push", "pull_request"}
    # A release tag starts nothing, as the workflow follows only branches.
    assert TRIGGERS["push"] == {"branches": ["**"]}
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


def test_only_the_analyses_of_the_default_branch_wait_for_each_other() -> None:
    group = WORKFLOW["concurrency"]["group"]
    assert "cancel-in-progress" not in WORKFLOW["concurrency"]

    def name(event: str, *, daily: str, run: str) -> str:
        values = {
            "vars.CODEQL_DAILY": daily,
            "github.event_name": event,
            "github.ref": "refs/heads/main",
            "github.run_id": run,
        }
        expression = re.sub(
            r"(?:github|vars)\.[\w.]+",
            lambda match: repr(values[match[0]]),
            group.removeprefix("codeql-${{").removesuffix("}}").strip(),
        )
        expression = expression.replace("&&", " and ").replace("||", " or ")
        return str(eval(expression, {"__builtins__": {}}))

    assert name("workflow_dispatch", daily="true", run="2") == "refs/heads/main"
    # A push analyzes nothing then, and must not displace a waiting analysis.
    assert name("push", daily="true", run="3") == "3"
    assert name("workflow_dispatch", daily="", run="4") == "4"


def test_generated_limit_matches_the_cli_for_each_configuration() -> None:
    steps = {step["id"]: step for step in JOB["steps"] if "id" in step}
    analyze = steps["analyze"]
    options = analyze["env"]["CODEQL_ACTION_EXTRA_OPTIONS"]
    for limit in ("37", JOB["env"]["MAX_PATHS"]):
        cli = json.loads(options.replace("${{ env.MAX_PATHS }}", limit))["database"][
            "interpret-results"
        ]
        assert cli[cli.index("--max-paths") + 1] == limit
        assert f"--sarif-run-property=maxPaths={limit}" in cli
    assert steps["paths"]["env"]["CATEGORY"] == analyze["with"]["category"]
    assert steps["paths"]["env"]["SARIF_ID"] == "${{ steps.upload.outputs.sarif-id }}"
    assert (
        analyze["with"]["output"].replace("${{ runner.temp }}", "$RUNNER_TEMP")
        in steps["paths"]["run"]
    )


def test_each_configuration_uploads_its_limited_copy_once() -> None:
    names = [step.get("id") or step.get("name") for step in JOB["steps"]]
    steps = dict(zip(names, JOB["steps"], strict=True))
    order = ["analyze", "Limit the data flows to upload", "upload", "paths"]
    assert [name for name in names if name in order] == order
    analyze, limit, upload, _ = (steps[name] for name in order)
    switch = "vars.CODEQL_ADVANCED_SETUP == 'true'"
    # Analyze itself uploads nothing when it succeeds.
    assert (
        analyze["with"]["upload"] == f"${{{{ {switch} && 'failure-only' || 'never' }}}}"
    )
    assert limit["if"] == upload["if"] == switch
    assert not any("continue-on-error" in step for step in JOB["steps"])
    assert upload["with"]["category"] == analyze["with"]["category"]
    source, copy = re.findall(r'"\$RUNNER_TEMP(/[\w-]+)"', limit["run"])
    assert analyze["with"]["output"] == "${{ runner.temp }}" + source
    assert upload["with"]["sarif_file"] == "${{ runner.temp }}" + copy
    uses = [step.get("uses", "") for step in JOB["steps"]]
    assert sum("codeql-action/upload-sarif@" in name for name in uses) == 1
    # Artifacts would publish the paths.
    assert not any("upload-artifact" in name for name in uses)


def test_path_writer_uses_project_python() -> None:
    [setup] = [
        step
        for step in JOB["steps"]
        if step.get("uses", "").startswith("actions/setup-python@")
    ]
    assert setup["with"] == {"python-version-file": ".python-version"}
