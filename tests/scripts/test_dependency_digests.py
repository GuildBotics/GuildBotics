"""Exercise both digest CLIs with disposable gh, uv and npm commands."""

import json
import subprocess
import sys
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).resolve().parents[2] / "scripts"
REPO = "example/project"
ALERT = "<!-- dependabot-alert-digest"
OUTDATED = "<!-- outdated-dependency-digest"


def alert(number, name, severity, patched=None):
    return {
        "number": number,
        "dependency": {"package": {"name": name, "ecosystem": "pip"}},
        "security_vulnerability": {
            "severity": severity,
            "vulnerable_version_range": "< 2",
            "first_patched_version": {"identifier": patched} if patched else None,
        },
        "security_advisory": {
            "ghsa_id": f"GHSA-{number}",
            "summary": f"Advisory {name}",
        },
        "html_url": f"https://example.invalid/alerts/{number}",
    }


def issue(prefix, ids):
    return {"number": 7, "body": f"{prefix} ids={ids} -->\n\nPrevious report"}


@pytest.fixture
def digest(tmp_path, monkeypatch):
    for command in ("gh", "uv", "npm"):
        tool = tmp_path / command
        tool.write_text(
            f"#!{sys.executable}\n"
            """import json
import sys
from pathlib import Path

root = Path(__file__).parent
tool = Path(__file__).name
args = sys.argv[1:]
key = " ".join([tool, *args[:2]]) if tool == "gh" else tool
body = sys.stdin.read() if "--body-file" in args else ""
with (root / "calls").open("a", encoding="utf-8") as log:
    log.write(json.dumps([tool, args, body]) + "\\n")
reply, failure, status = json.loads((root / "replies").read_text())[key]
print(reply, end="")
print(failure, end="", file=sys.stderr)
sys.exit(status)
""",
            encoding="utf-8",
        )
        tool.chmod(0o755)
    monkeypatch.setenv("PATH", str(tmp_path))
    monkeypatch.setenv("GITHUB_REPOSITORY", REPO)

    def run(script, *args, alerts=(), issues=(), responses=None):
        replies = {
            "gh api --paginate": (json.dumps(alerts), "", 0),
            "gh issue list": (json.dumps(issues), "", 0),
            "gh issue create": ("https://example.invalid/issues/9\n", "", 0),
            "gh issue edit": ("", "", 0),
            "gh issue comment": ("", "", 0),
            "gh issue close": ("", "", 0),
            **(responses or {}),
        }
        (tmp_path / "replies").write_text(json.dumps(replies), encoding="utf-8")
        result = subprocess.run(
            [sys.executable, str(SCRIPTS / script), *args],
            cwd=tmp_path,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            encoding="utf-8",
        )
        log = tmp_path / "calls"
        lines = log.read_text(encoding="utf-8").splitlines() if log.exists() else []
        calls = [json.loads(line) for line in lines]
        return result, calls

    return run


def test_alert_cli_creates_a_sorted_report(digest):
    result, calls = digest(
        "dependabot_alert_digest.py",
        alerts=[alert(2, "older", "low"), alert(3, "urgent", "high", "2")],
        issues=[issue(OUTDATED, "npm:unrelated")],
    )

    assert result.returncode == 0, result.stderr
    api, listing, create = calls
    assert api[1] == [
        "api",
        "--paginate",
        f"/repos/{REPO}/dependabot/alerts?state=open&per_page=100",
    ]
    assert listing[1][:4] == ["issue", "list", "--repo", REPO]
    assert create[1][:4] == ["issue", "create", "--repo", REPO]
    body = create[2]
    assert body.startswith(f"{ALERT} ids=3,2 -->\n")
    assert "| high | `pip` / `urgent` | `< 2` | `2` |" in body
    assert "| low | `pip` / `older` | `< 2` | — |" in body
    assert "**未解決 2 件** — critical 0 / high 1 / medium 0 / low 1" in body
    assert "Advisory urgent" in body and "Advisory older" in body


def test_outdated_cli_refreshes_and_comments_only_on_new_items(digest, tmp_path):
    result, calls = digest(
        "outdated_dependency_digest.py",
        "--repo-root",
        str(tmp_path),
        issues=[issue(OUTDATED, "pip:agno"), issue(ALERT, "3")],
        responses={
            "uv": ("example v1\n└── agno v1 (latest: v2)\n", "", 0),
            "npm": (
                json.dumps({"react": [{"current": "18", "latest": "19"}] * 2}),
                "",
                1,
            ),
        },
    )

    assert result.returncode == 0, result.stderr
    uv, npm, _, edit, comment = calls
    assert uv[:2] == ["uv", ["tree", "--outdated", "--depth", "1"]]
    assert npm[:2] == ["npm", ["outdated", "--workspaces", "--json"]]
    assert edit[1][:5] == ["issue", "edit", "7", "--repo", REPO]
    assert edit[2].startswith(f"{OUTDATED} ids=pip:agno,npm:react -->\n")
    assert "### Python (`uv.lock`)" in edit[2]
    assert "### frontend (`package-lock.json`)" in edit[2]
    assert "| `agno` | `1` | `2` |" in edit[2]
    assert edit[2].count("| `react` | `18` | `19` |") == 1
    assert comment[1][:5] == ["issue", "comment", "7", "--repo", REPO]
    assert "`react`" in comment[2] and "`agno`" not in comment[2]


@pytest.mark.parametrize(
    ("args", "alerts", "issues", "writes"),
    [
        ((), [], [], []),
        ((), [], [issue(ALERT, "3")], ["close"]),
        ((), [alert(3, "known", "low")], [issue(ALERT, "3")], ["edit"]),
        (("--dry-run",), [], [issue(ALERT, "3")], []),
        (("--dry-run",), [alert(3, "known", "low")], [], []),
        (("--dry-run",), [alert(3, "known", "low")], [issue(ALERT, "3")], []),
    ],
    ids=[
        "empty",
        "close",
        "refresh",
        "preview-close",
        "preview-create",
        "preview-edit",
    ],
)
def test_alert_cli_issue_lifecycle(digest, args, alerts, issues, writes):
    result, calls = digest(
        "dependabot_alert_digest.py", *args, alerts=alerts, issues=issues
    )

    assert result.returncode == 0, result.stderr
    assert [argv[0] for _, argv, _ in calls[:2]] == ["api", "issue"]
    assert [argv[1] for _, argv, _ in calls[2:]] == writes
    if writes == ["close"]:
        assert calls[2][1][2:7] == ["7", "--repo", REPO, "--reason", "completed"]


def test_alert_cli_reports_a_failed_read_before_any_issue_operation(digest):
    result, calls = digest(
        "dependabot_alert_digest.py",
        responses={"gh api --paginate": ("", "HTTP 403: Resource not accessible\n", 1)},
    )

    assert result.returncode != 0
    assert "HTTP 403: Resource not accessible" in result.stderr
    assert [args[0] for _, args, _ in calls] == ["api"]


def test_alert_cli_comments_with_the_new_advisory(digest):
    result, calls = digest(
        "dependabot_alert_digest.py",
        alerts=[alert(2, "known", "low"), alert(3, "new", "high")],
        issues=[issue(ALERT, "2")],
    )

    assert result.returncode == 0, result.stderr
    _, _, edit, comment = calls
    assert edit[1][:3] == ["issue", "edit", "7"]
    assert comment[1][:3] == ["issue", "comment", "7"]
    assert "`new` — [GHSA-3](https://example.invalid/alerts/3)" in comment[2]
    assert "`known`" not in comment[2]


@pytest.mark.parametrize(
    "script", ["dependabot_alert_digest.py", "outdated_dependency_digest.py"]
)
def test_digest_requires_a_target_before_accessing_external_tools(
    digest, monkeypatch, script
):
    monkeypatch.delenv("GITHUB_REPOSITORY")
    result, calls = digest(script)

    assert result.returncode == 2
    assert "--repo is required" in result.stderr
    assert calls == []
