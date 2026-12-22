"""Exercise the schema guard against real, disposable Git histories."""

import os
import shutil
import subprocess
import sys
import tomllib
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = "scripts/check-schema-raise.py"
STORE = "go/internal/branvil/store/schema.go"
UPGRADE = "go/internal/branvil/upgrade.go"


def git(repo: Path, *args: str) -> str:
    return subprocess.check_output(["git", "-C", str(repo), *args], text=True).strip()


def commit(repo: Path) -> str:
    git(repo, "add", ".")
    git(repo, "commit", "-qm", "fixture")
    return git(repo, "rev-parse", "HEAD")


def store(repo: Path, number: int) -> None:
    (repo / STORE).write_text(f"const SchemaVersion = {number}\n")


@pytest.fixture
def repo(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    monkeypatch.setenv("GIT_CONFIG_NOSYSTEM", "1")
    monkeypatch.setenv("GIT_CONFIG_GLOBAL", os.devnull)
    monkeypatch.setenv("GIT_AUTHOR_NAME", "Example")
    monkeypatch.setenv("GIT_AUTHOR_EMAIL", "example@example.invalid")
    monkeypatch.setenv("GIT_COMMITTER_NAME", "Example")
    monkeypatch.setenv("GIT_COMMITTER_EMAIL", "example@example.invalid")
    git(tmp_path, "init", "-q")
    (tmp_path / STORE).parent.mkdir(parents=True)
    (tmp_path / SCRIPT).parent.mkdir()
    shutil.copyfile(ROOT / SCRIPT, tmp_path / SCRIPT)
    store(tmp_path, 25)
    (tmp_path / UPGRADE).write_bytes(b"original upgrade\n")
    commit(tmp_path)
    return tmp_path


def run(repo: Path, verified: str | None) -> subprocess.CompletedProcess:
    env = os.environ.copy()
    env.pop("GB_CI_VERIFIED_SHA", None)
    if verified is not None:
        env["GB_CI_VERIFIED_SHA"] = verified
    return subprocess.run(
        [sys.executable, str(repo / SCRIPT)],
        cwd=repo,
        env=env,
        text=True,
        capture_output=True,
    )


@pytest.mark.parametrize(
    ("number", "changed", "success"),
    [
        (26, True, True),
        (25, False, True),
        (27, True, False),
        (25, True, False),
        (24, False, False),
    ],
)
def test_schema_steps(repo: Path, number: int, changed: bool, success: bool) -> None:
    verified = git(repo, "rev-parse", "HEAD")
    store(repo, number)
    if changed:
        (repo / UPGRADE).write_bytes(b"changed upgrade\n")
    result = run(repo, verified)
    assert (result.returncode == 0) is success, result.stderr
    output = result.stdout + result.stderr
    assert "25" in output and str(number) in output
    if not success:
        assert "still-unverified" in output and "single step" in output
    next_version = 26
    point = f"::release-point::Branvil storage format 25 → {number}\n"
    assert (point in result.stdout) is (success and number == next_version)


def test_local_format_needs_a_one_step_conversion(repo: Path) -> None:
    source = repo / "go/internal/base/local_schema.go"
    upgrade = repo / "go/internal/hubcli/local_migration.go"
    source.parent.mkdir()
    upgrade.parent.mkdir()
    source.write_text("const LocalRecordSchemaVersion = 6\n")
    upgrade.write_text("unversioned to 6\n")
    first = run(repo, "HEAD")
    assert first.returncode == 0, first.stderr
    assert "::release-point::Local record format 5 → 6" in first.stdout
    verified = commit(repo)
    source.write_text("const LocalRecordSchemaVersion = 7\n")
    assert run(repo, verified).returncode == 1
    upgrade.write_text("6 to 7\n")
    result = run(repo, verified)
    assert result.returncode == 0, result.stderr
    assert "::release-point::Local record format 6 → 7" in result.stdout
    source.write_text("const LocalRecordSchemaVersion = 8\n")
    assert run(repo, verified).returncode == 1


@pytest.mark.parametrize("verified", [None, ""])
def test_no_verified_commit(repo: Path, verified: str | None) -> None:
    result = run(repo, verified)
    assert result.returncode == 0
    assert "empty or unset" in result.stdout


def test_invalid_commit_fails(repo: Path) -> None:
    result = run(repo, "0" * 40)
    assert result.returncode == 1
    assert "could not inspect" in result.stderr


@pytest.mark.parametrize("target", ["verified", "checkout"])
def test_missing_version_fails(repo: Path, target: str) -> None:
    verified = git(repo, "rev-parse", "HEAD")
    (repo / STORE).write_text("no declaration\n")
    if target == "verified":
        verified = commit(repo)
        store(repo, 26)
    result = run(repo, verified)
    assert result.returncode == 1
    assert "exactly one SchemaVersion" in result.stderr


@pytest.mark.repo_policy
def test_repository_itself() -> None:
    result = run(ROOT, "HEAD")
    assert result.returncode == 0, result.stderr


def test_ci_schema_command_runs_without_a_virtualenv(repo: Path) -> None:
    jobs = tomllib.loads((ROOT / ".guildbotics-ci.toml").read_text())["jobs"]
    [job] = [job for job in jobs if job["name"] == "schema-raise"]
    # Match the image's command names without a virtualenv's bare python.
    bin_dir = repo / "bin"
    bin_dir.mkdir()
    for name in ("python3", "git"):
        executable = shutil.which(name)
        assert executable is not None
        (bin_dir / name).symlink_to(executable)
    env = {**os.environ, "PATH": str(bin_dir), "GB_CI_VERIFIED_SHA": "HEAD"}

    def run_job() -> subprocess.CompletedProcess:
        [command] = job["commands"]
        return subprocess.run(
            ["/bin/sh", "-c", command],
            cwd=repo,
            env=env,
            capture_output=True,
            text=True,
        )

    result = run_job()
    assert result.returncode == 0, result.stderr
    assert (
        "schema-raise passed: verified version 25, checkout version 25" in result.stdout
    )
    store(repo, 27)
    result = run_job()
    assert result.returncode == 1, result.stdout
    assert "verified version 25, checkout version 27" in result.stderr


def test_ci_schema_job() -> None:
    jobs = {
        job["name"]: job
        for job in tomllib.loads((ROOT / ".guildbotics-ci.toml").read_text())["jobs"]
    }
    job = jobs["schema-raise"]
    assert job["verified_sha"] is True
    assert "cache" not in job
    assert job["commands"] == [f"python3 {SCRIPT}"]
    assert "verified_sha" not in jobs["test"]


def test_retained_conversions_and_required_start(repo: Path) -> None:
    store(repo, 61)
    for name in ("Shared", "Local"):
        path = (
            repo
            / "go/internal/base"
            / ("files.go" if name == "Shared" else "local_schema.go")
        )
        path.parent.mkdir(exist_ok=True)
        path.write_text(f"const {name}RecordSchemaVersion = 7\n")
    path = repo / "go/internal/hubcli/upgrade_path.go"
    path.parent.mkdir()
    (path.parent / "local_migration.go").touch()
    steps = [
        '\t{"branvil", 61, migrateStore},',
        '\t{"shared", 7, migrateShared},',
        '\t{"local", 7, migrateLocal},',
    ]
    path.write_text("\n".join(steps))
    verified = commit(repo)
    (repo / "hub-required-runs").write_text("Refresh indexes\nRefresh clients\n")
    result = run(repo, verified)
    assert result.returncode == 0, result.stderr
    assert "::release-point::required-run Refresh indexes" in result.stdout
    assert "::release-point::required-run Refresh clients" in result.stdout
    for step in steps:
        path.write_text("\n".join(s for s in steps if s != step))
        assert run(repo, verified).returncode == 1


def test_required_starts_reject_rewrites_and_invalid_lines(repo: Path) -> None:
    runs = repo / "hub-required-runs"
    runs.write_text("Start once\n")
    verified = commit(repo)
    for text in ("", "Changed\n", "Start once\n\n", "Start once\nBad\0reason\n"):
        runs.write_text(text)
        assert run(repo, verified).returncode == 1
