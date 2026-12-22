"""The Go build script, scripts/go-build.sh: the version it gives a build and
what it hands `go build`.

The script runs from a copy in a disposable Git repository (or a `git archive`
tree without one) with an isolated Git configuration; the build tests put a
fake `go` first on PATH that records its arguments.
"""

from __future__ import annotations

import shlex
import shutil
import subprocess
from pathlib import Path

import pytest

ROOT = Path(__file__).parents[2]
FAKE_GO = """#!/bin/sh
case "$1" in
    env) echo darwin ;;
    list) echo v1.2.3 ;;
    # Install the runtime the SDK pins: an msb that reports 1.2.3.
    run)
        printf '%s\\n' "$@" > "$GO_RUN"
        mkdir -p "$3/bin" "$3/lib"
        printf '#!/bin/sh\\necho msb 1.2.3\\n' > "$3/bin/msb"
        chmod +x "$3/bin/msb"
        echo installed > "$3/lib/libkrunfw.5.dylib"
        ;;
    *) printf '%s\\n' "$@" > "$GO_ARGS" ;;
esac
"""


def environment(home: Path, **extra: str) -> dict[str, str]:
    return {
        "PATH": "/usr/bin:/bin",
        "HOME": str(home),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": "/dev/null",
        **extra,
    }


@pytest.fixture
def repo(tmp_path: Path) -> Path:
    tree = tmp_path / "repo"
    (tree / "scripts").mkdir(parents=True)
    shutil.copy(ROOT / "scripts/go-build.sh", tree / "scripts/go-build.sh")
    (tree / "source").write_text("one")
    env = environment(tmp_path)
    for args in (
        ["init", "-q"],
        ["add", "."],
        [
            "-c",
            "user.name=Fixture",
            "-c",
            "user.email=fixture@example.test",
            "commit",
            "-qm",
            "fixture",
        ],
    ):
        subprocess.run(["git", "-C", str(tree), *args], env=env, check=True)
    return tree


def git(tree: Path, *args: str) -> str:
    return subprocess.run(
        ["git", "-C", str(tree), *args],
        env=environment(tree.parent),
        capture_output=True,
        text=True,
        check=True,
    ).stdout.strip()


def build(tree: Path, *args: str, **env: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["bash", str(tree / "scripts/go-build.sh"), *args],
        env=environment(tree.parent, **env),
        capture_output=True,
        text=True,
        check=False,
    )


def test_only_tracked_changes_make_a_development_version(repo: Path) -> None:
    commit = git(repo, "rev-parse", "HEAD")
    assert build(repo, "--version").stdout == f"0.1.0+{commit}\n"

    (repo / ".ci").mkdir()
    (repo / ".ci/cache").write_text("cache")
    assert build(repo, "--version").stdout == f"0.1.0+{commit}\n"

    (repo / "source").write_text("two")
    assert build(repo, "--version").stdout == f"0.1.0+{commit}.dev\n"
    git(repo, "add", "source")
    assert build(repo, "--version").stdout == f"0.1.0+{commit}.dev\n"


def test_an_archive_without_git_takes_its_build_commit(
    repo: Path, tmp_path: Path
) -> None:
    commit = git(repo, "rev-parse", "HEAD")
    archive = tmp_path / "archive"
    shutil.copytree(repo, archive, ignore=shutil.ignore_patterns(".git"))
    (archive / ".build-commit").write_text(commit + "\n")
    assert build(archive, "--version").stdout == f"0.1.0+{commit}\n"

    (archive / ".build-commit").write_text("not a commit\n")
    path = f"{fake_go(tmp_path)}:/usr/bin:/bin"
    args = tmp_path / "args"
    for command in (["--version"], ["-o", "out", "./go/cmd/guildbotics"]):
        result = build(archive, *command, PATH=path, GO_ARGS=str(args))
        assert (result.returncode, result.stderr) == (
            1,
            "go-build.sh: not a commit: notacommit\n",
        )
    assert not args.exists()


def fake_go(tmp_path: Path) -> Path:
    tools = tmp_path / "tools"
    tools.mkdir()
    (tools / "go").write_text(FAKE_GO)
    (tools / "go").chmod(0o755)
    return tools


@pytest.mark.parametrize("name", ["repo", "repo with spaces"])
def test_a_build_links_the_version_and_the_source_tree(
    repo: Path, tmp_path: Path, name: str
) -> None:
    if repo.name != name:
        repo = repo.rename(repo.with_name(name))
    tools = fake_go(tmp_path)
    args = tmp_path / "args"
    result = build(
        repo,
        "-o",
        "out/guildbotics",
        "./go/cmd/guildbotics",
        "-race",
        PATH=f"{tools}:/usr/bin:/bin",
        GO_ARGS=str(args),
    )
    assert result.returncode == 0, result.stderr
    version = f"0.1.0+{git(repo, 'rev-parse', 'HEAD')}"
    base = "guildbotics/go/internal/base"
    go_args = args.read_text().splitlines()
    assert go_args[:3] == [
        "build",
        "-buildvcs=false",
        "-ldflags",
    ]
    assert shlex.split(go_args[3]) == [
        "-s",
        "-w",
        "-X",
        f"{base}.buildVersion={version}",
        "-X",
        f"{base}.sourceRoot={repo}",
    ]
    assert go_args[4:] == [
        "-o",
        "out/guildbotics",
        "-race",
        "./go/cmd/guildbotics",
    ]
    assert not (repo / "go").exists()


def test_macos_client_uses_the_system_keychain_and_go_linker(
    repo: Path, tmp_path: Path
) -> None:
    tools = fake_go(tmp_path)
    args = tmp_path / "args"
    result = build(
        repo,
        "-o",
        "out/guildbotics",
        "./go/cmd/guildbotics-client",
        PATH=f"{tools}:/usr/bin:/bin",
        GO_ARGS=str(args),
        GOOS="darwin",
        GOARCH="arm64",
    )
    assert result.returncode == 0, result.stderr
    go_args = args.read_text().splitlines()
    assert go_args[go_args.index("-tags") + 1] == "client_keychain"
    assert "-linkmode=internal" in shlex.split(go_args[go_args.index("-ldflags") + 1])


@pytest.mark.parametrize(
    ("reported", "embedded"),
    [(None, "installed"), ("msb 1.2.3", "krun"), ("msb 1.2.2", "installed")],
)
def test_the_hub_build_embeds_the_pinned_runtime_of_msb_home(
    repo: Path, tmp_path: Path, reported: str | None, embedded: str
) -> None:
    tools = fake_go(tmp_path)
    args, run = tmp_path / "args", tmp_path / "run"
    msb_home = tmp_path / "msb"
    if reported:
        (msb_home / "bin").mkdir(parents=True)
        (msb_home / "lib").mkdir()
        (msb_home / "bin/msb").write_text(f"#!/bin/sh\necho {reported}\n")
        (msb_home / "bin/msb").chmod(0o755)
        (msb_home / "lib/libkrunfw.5.dylib").write_text("krun\n")
    result = build(
        repo,
        "--embed-runtime",
        "-o",
        "guildbotics",
        "./go/cmd/guildbotics",
        PATH=f"{tools}:/usr/bin:/bin",
        GO_ARGS=str(args),
        GO_RUN=str(run),
        MSB_HOME=str(msb_home),
    )
    assert result.returncode == 0, result.stderr
    if embedded == "krun":
        assert "Reusing microsandbox v1.2.3" in result.stderr
    # A runtime at another version than the pinned one is replaced first.
    assert run.exists() == (embedded == "installed")
    if run.exists():
        assert run.read_text().splitlines() == [
            "run",
            "./go/cmd/msb-runtime",
            str(msb_home),
        ]
    runtime = repo / "go/internal/environment/host/runtime"
    assert (runtime / "msb").read_text() == (msb_home / "bin/msb").read_text()
    assert (runtime / "libkrunfw").read_text() == embedded + "\n"
    assert args.read_text().splitlines()[1:4] == [
        "-buildvcs=false",
        "-tags",
        "embed_runtime",
    ]


def test_usage_errors_say_how_to_call_it(repo: Path) -> None:
    result = build(repo, "-o", "guildbotics")
    assert (result.returncode, result.stdout) == (2, "")
    assert result.stderr.startswith(
        "Usage: scripts/go-build.sh [--embed-runtime] -o OUTPUT"
    )
