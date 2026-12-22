"""Exercise the outdated dependency digest CLI with disposable gh, uv and npm commands."""

import json
import subprocess
import sys
from pathlib import Path

import pytest

SCRIPTS = Path(__file__).resolve().parents[2] / "scripts"
REPO = "example/project"
OUTDATED = "<!-- outdated-dependency-digest"
UNRELATED = "<!-- another-digest"


UV_CURRENT = "example v1\n└── agno v2\n"
UV_OUTDATED = "example v1\n└── agno v1 (latest: v2)\n"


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

    def run(*args, outdated=False, issues=(), responses=None):
        replies = {
            "uv": (UV_OUTDATED if outdated else UV_CURRENT, "", 0),
            "npm": ("{}", "", 0),
            "gh issue list": (json.dumps(issues), "", 0),
            "gh issue create": ("https://example.invalid/issues/9\n", "", 0),
            "gh issue edit": ("", "", 0),
            "gh issue comment": ("", "", 0),
            "gh issue close": ("", "", 0),
            **(responses or {}),
        }
        (tmp_path / "replies").write_text(json.dumps(replies), encoding="utf-8")
        result = subprocess.run(
            [
                sys.executable,
                str(SCRIPTS / "outdated_dependency_digest.py"),
                "--repo-root",
                str(tmp_path),
                *args,
            ],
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


def test_outdated_cli_creates_a_report_beside_unrelated_issues(digest):
    result, calls = digest(outdated=True, issues=[issue(UNRELATED, "pip:agno")])

    assert result.returncode == 0, result.stderr
    _, _, listing, create = calls
    assert listing[1][:4] == ["issue", "list", "--repo", REPO]
    assert create[1][:4] == ["issue", "create", "--repo", REPO]
    assert create[1][4:6] == ["--title", "更新可能な依存の一覧"]
    assert create[2].startswith(f"{OUTDATED} ids=pip:agno -->\n")
    assert "| `agno` | `1` | `2` |" in create[2]


def test_outdated_cli_refreshes_and_comments_only_on_new_items(digest):
    result, calls = digest(
        issues=[issue(OUTDATED, "pip:agno"), issue(UNRELATED, "npm:react")],
        responses={
            "uv": (UV_OUTDATED, "", 0),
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
    ("args", "outdated", "issues", "writes"),
    [
        ((), False, [], []),
        ((), False, [issue(OUTDATED, "pip:agno")], ["close"]),
        ((), True, [issue(OUTDATED, "pip:agno")], ["edit"]),
        (("--dry-run",), False, [issue(OUTDATED, "pip:agno")], []),
        (("--dry-run",), True, [], []),
        (("--dry-run",), True, [issue(OUTDATED, "npm:react")], []),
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
def test_outdated_cli_issue_lifecycle(digest, args, outdated, issues, writes):
    result, calls = digest(*args, outdated=outdated, issues=issues)

    assert result.returncode == 0, result.stderr
    assert [call[0] for call in calls[:2]] == ["uv", "npm"]
    assert calls[2][1][:2] == ["issue", "list"]
    assert [argv[1] for _, argv, _ in calls[3:]] == writes
    if writes == ["close"]:
        assert calls[3][1][2:7] == ["7", "--repo", REPO, "--reason", "completed"]
        assert calls[3][1][7:] == [
            "--comment",
            "更新可能な依存が無くなったため、この issue をクローズします。",
        ]
    if "--dry-run" in args and outdated:
        assert f"{OUTDATED} ids=pip:agno -->" in result.stdout


@pytest.mark.parametrize(
    ("responses", "reads"),
    [
        ({"uv": ("", "error: lock is stale\n", 2)}, ["uv"]),
        (
            {"gh issue list": ("", "HTTP 403: Resource not accessible\n", 1)},
            ["uv", "npm", "gh"],
        ),
    ],
    ids=["dependency-read", "issue-read"],
)
def test_outdated_cli_stops_at_a_failed_read_before_any_issue_write(
    digest, responses, reads
):
    result, calls = digest(outdated=True, responses=responses)

    assert result.returncode != 0
    assert [call[0] for call in calls] == reads
    if reads[-1] == "gh":
        assert "HTTP 403: Resource not accessible" in result.stderr


def test_digest_requires_a_target_before_accessing_external_tools(digest, monkeypatch):
    monkeypatch.delenv("GITHUB_REPOSITORY")
    result, calls = digest()

    assert result.returncode == 2
    assert "--repo is required" in result.stderr
    assert calls == []
