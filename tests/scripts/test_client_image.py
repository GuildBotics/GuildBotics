"""Run the Hub recipe and audit with local substitutes for the container tools."""

import os
import re
import shutil
import subprocess
from pathlib import Path

import pytest

DOCKER = r"""#!/bin/bash
set -euo pipefail
arch=${6#linux/}
shift 7
export arch
cd "$TMPDIR/$arch"
# Redirect the container's absolute paths and expose only fixture commands.
sed 's|/etc/apt/|./|g; s|/var/lib/apt/lists/|./lists/|g' > script
export BASH_ENV="$TMPDIR/tools" PATH="$TMPDIR/bin"
/bin/bash "${@:2}" < script
"""

TOOLS = r"""
rm() { :; }
dpkg() { echo "$arch"; }
apt-get() {
    case $1 in
        update)
            [[ $* == *--error-on=any* ]] || exit 2
            while read -r source; do
                suite=${source% main}
                echo "${suite##* }" > "lists/repo_dists_${suite##* }_InRelease"
            done < sources.list ;;
        install)
            for pkg; do
                [[ $pkg == -* || $pkg == install ]] || echo "$pkg" >> installed
            done ;;
        upgrade) echo "$version" > headers ;;
        *) exit 2 ;;
    esac
}
sha256sum() {
    [[ $* == "-c -" ]] || exit 2
    read -r hash file
    [[ $hash =~ ^[0-9a-f]{64}$ && -s $file ]] || exit 2
    [[ $arch != arm64 || $(< "$file") != "$case" ]]
}
dpkg-query() {
    printf 'installed\t%s\t1\t%s\n' dpkg "$arch"
    while read -r pkg; do
        printf 'installed\t%s\t1\t%s\n' "$pkg" "$arch"
    done < installed
    printf 'installed\tlinux-libc-dev\t%s\tall\n' "$(< headers)"
}
"""

APT = r"""#!/bin/bash
set -eu
for arg; do
    case $arg in
        Dir::State::lists=*) cd "${arg#*=}" ;;
        APT::Architecture=*) arch=${arg#*=} ;;
    esac
done
if [[ $arch == arm64 && $case == failed ]]; then echo 'signature failed' >&2; exit 100; fi
echo 'Codename: trixie-security' > repo_InRelease
if [[ $arch != arm64 || $case != expired ]]; then echo 'Valid-Until: verified' >> repo_InRelease; fi
if [[ $arch == arm64 && $case == missing ]]; then exit; fi
index="repo_main_binary-${arch}_Packages"
if [[ $arch == arm64 && $case == unreadable ]]; then echo truncated > "$index"; exit; fi
printf 'Package: linux-libc-dev\nVersion: 6.12.123-1\nArchitecture: all\n' > "$index"
"""

ARCHES = ("amd64", "arm64")


@pytest.fixture
def check(tmp_path):
    root = Path(__file__).resolve().parents[2]
    for file in (
        "scripts/check-client-image.sh",
        "scripts/client-image.py",
        "go/internal/hubcli/clients.go",
        "go/internal/hubcli/client-image.sh",
    ):
        target = tmp_path / file
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(root / file, target)
    for arch in ARCHES:
        (tmp_path / arch / "lists").mkdir(parents=True)
    docker = tmp_path / "docker"
    docker.write_text(DOCKER)
    docker.chmod(0o755)
    (tmp_path / "tools").write_text(TOOLS)
    apt = tmp_path / "apt-get"
    apt.write_text(APT)
    apt.chmod(0o755)

    def run(*args, case="", version="6.12.123-1"):
        return subprocess.run(
            ["bash", "scripts/check-client-image.sh", *args],
            cwd=tmp_path,
            env={
                "PATH": f"{tmp_path}:{os.defpath}",
                "TMPDIR": str(tmp_path),
                "case": case,
                "version": version,
            },
            capture_output=True,
            text=True,
        )

    return run


@pytest.mark.parametrize("suite", ["trixie", "trixie-security"])
def test_bad_index_prevents_install_and_partial_inventory(tmp_path, check, suite):
    run = check("--generate", case=suite)
    assert run.returncode != 0
    assert "linux/arm64: check failed" in run.stderr
    assert not (tmp_path / "arm64/installed").exists()
    assert not (tmp_path / "records").exists()


@pytest.mark.parametrize("version,pending", [("6.12.122-1", 1), ("6.12.123-1", 0)])
def test_daily_without_docker(tmp_path, check, version, pending):
    run = check("--generate", version=version)
    assert run.returncode == 0, run.stderr
    (tmp_path / "docker").unlink()
    assert check("--verify").returncode == 0
    run = check()
    assert run.returncode == 0, run.stderr
    assert run.stdout.count(f"linux-libc-dev {version} -> 6.12.123-1") == (
        pending * len(ARCHES)
    )
    assert run.stdout.count(f"{pending} pending") == len(ARCHES)


@pytest.mark.parametrize(
    "case", ["failed", "missing", "expired", "unreadable", "deleted", "truncated"]
)
def test_partial_failure(tmp_path, check, case):
    assert check("--generate").returncode == 0
    path = tmp_path / "records/client-image/arm64.tsv"
    if case == "deleted":
        path.unlink()
    if case == "truncated":
        path.write_text(path.read_text().rsplit("\n", 2)[0])
    run = check(case=case)
    assert run.returncode != 0
    assert "linux/arm64: check failed" in run.stderr
    assert run.stdout.count("0 pending") == 1


@pytest.mark.parametrize("file", ["clients.go", "client-image.sh"])
def test_stale_inventory(tmp_path, check, file):
    assert check("--generate").returncode == 0
    path = tmp_path / "go/internal/hubcli" / file
    if file == "clients.go":
        path.write_text(
            re.sub(r"@sha256:.{64}", "@sha256:" + "0" * 64, path.read_text())
        )
    else:
        path.write_text(path.read_text() + "echo changed\n")
    assert check("--verify").returncode != 0
