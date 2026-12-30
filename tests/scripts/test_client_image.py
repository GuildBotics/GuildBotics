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
uname() { if [[ $arch == amd64 ]]; then echo x86_64; else echo aarch64; fi; }
mktemp() { /usr/bin/mktemp "$@"; }
dpkg-query() {
    if [[ $2 == *Status-Status* ]]; then
        for pkg in dpkg gcc-mingw-w64-x86-64 libexpat1; do
            printf 'installed\t%s\t2.5.0-1+deb12u%s\t%s\n' "$pkg" "$patch" "$arch"
        done
        if [[ $arch == arm64 ]]; then
            printf 'installed\t%s\t1\tall\n' gcc-x86-64-linux-gnu libc6-dev-amd64-cross
        fi
        return
    fi
    if [[ ${!#} == linux-libc-dev ]]; then echo "$installed_headers"; return; fi
    if [[ ${!#} == expat && $case == absent ]]; then return 1; fi
    if [[ ${!#} == expat && $case == mixed ]]; then echo "2.5.0-1+deb12u7"; return; fi
    echo "2.5.0-1+deb12u$patch"
}
dpkg() {
    case $1 in
        --print-architecture) echo "$arch" ;;
        --compare-versions) /usr/bin/dpkg "$@" ;;
        -i) echo "install ${2##*/}" >> actions ;;
        *) exit 2 ;;
    esac
}
apt-get() {
    case "$*" in
        *update*)
            [[ $* == *--error-on=any* ]] || exit 2
            ;;
        download*)
            echo "$2" >> "$TMPDIR/$arch/actions"
            echo package > "${2/=/_}_$arch.deb" ;;
        install*) echo "$*" >> compilers ;;
        *) exit 2 ;;
    esac
}
sha256sum() {
    [[ $* == "-c -" ]] || exit 2
    read -r hash file
    if [[ $file == *_InRelease ]]; then return; fi
    [[ -s $file ]] || exit 2
    echo "verify $hash ${file##*/}" >> actions
    if [[ $case == corrupt ]]; then return 1; fi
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
echo 'Codename: bookworm-security' > repo_InRelease
if [[ $arch != arm64 || $case != expired ]]; then echo 'Valid-Until: verified' >> repo_InRelease; fi
if [[ $arch == arm64 && $case == missing ]]; then exit; fi
index="repo_main_binary-${arch}_Packages"
if [[ $arch == arm64 && $case == unreadable ]]; then echo truncated > "$index"; exit; fi
for name in expat libexpat1; do
    printf 'Package: %s\nSource: expat\nVersion: 2.5.0-1+deb12u6\nArchitecture: %s\n\n' "$name" "$arch"
done > "$index"
"""

HASHES = {
    "amd64": {
        "linux-libc-dev": "6dc6ba4313af2dd04b2ad152dfc2725c0b0c6a686a6c01e39ef00823a9752f6c",
        "libexpat1": "ab185e13e7c2d81f727424f3d9df1437ddf514ecff897783f02d736d98979ee6",
        "expat": "15f67bbfb4ffdaba3f6d182c426adc69960233d054432f82b7389bf4f9e89f2d",
    },
    "arm64": {
        "linux-libc-dev": "5d9d76333c9ea9589755b53d124ff304838b84bdcb82dd9a3955c7c1e7320abf",
        "libexpat1": "25f67f09d3088ac28bbb69147a8bc13d5aa01321e7b255cc86f469200f2d5440",
        "expat": "d50d0a6d5d2faa7842c08e0b593d2f8017f140cb738959db87b1a90af3c17de6",
    },
}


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
    for arch in HASHES:
        (tmp_path / arch / "lists").mkdir(parents=True)
        (tmp_path / arch / "actions").touch()
    docker = tmp_path / "docker"
    docker.write_text(DOCKER)
    docker.chmod(0o755)
    (tmp_path / "tools").write_text(TOOLS)
    apt = tmp_path / "apt-get"
    apt.write_text(APT)
    apt.chmod(0o755)

    def run(*args, case="absent", patch=6, headers="6.1.196-1"):
        return subprocess.run(
            ["bash", "scripts/check-client-image.sh", *args],
            cwd=tmp_path,
            env={
                "PATH": f"{tmp_path}:{os.defpath}",
                "TMPDIR": str(tmp_path),
                "case": case,
                "patch": str(patch),
                "installed_headers": headers,
            },
            capture_output=True,
            text=True,
        )

    return run


@pytest.mark.parametrize(
    "case,patch,headers,updates",
    [
        ("installed", 5, "6.1.195-1", ["linux-libc-dev", "libexpat1", "expat"]),
        ("absent", 5, "6.1.196-1", ["libexpat1"]),
        ("mixed", 5, "6.1.197-1", ["libexpat1"]),
        ("current", 6, "6.1.196-1", []),
        ("newer", 7, "6.1.197-1", []),
        ("absent", 6, "6.1.195-1", ["linux-libc-dev"]),
        ("corrupt", 5, "6.1.196-1", ["libexpat1"]),
        ("corrupt", 5, "6.1.195-1", ["linux-libc-dev"]),
    ],
)
def test_generate(tmp_path, check, case, patch, headers, updates):
    run = check("--generate", case=case, patch=patch, headers=headers)
    for arch, packages in HASHES.items():
        expected = []
        for name in updates:
            version = "6.1.196-1" if name == "linux-libc-dev" else "2.5.0-1+deb12u6"
            file = f"{name}_{version}_{arch}.deb"
            expected.extend([f"{name}={version}", f"verify {packages[name]} {file}"])
            if case != "corrupt":
                expected.append(f"install {file}")
        assert (tmp_path / arch / "actions").read_text().splitlines() == expected, (
            run.stderr
        )
    if case == "corrupt":
        assert run.returncode != 0
        assert not (tmp_path / "records").exists()
    else:
        assert run.returncode == 0, run.stderr
        assert check("--verify").returncode == 0


@pytest.mark.parametrize("patch", [5, 6])
def test_daily_without_docker(tmp_path, check, patch):
    assert check("--generate", patch=patch).returncode == 0
    (tmp_path / "docker").unlink()
    run = check()
    assert run.returncode == 0, run.stderr
    assert run.stdout.count("libexpat1 2.5.0-1+deb12u5 -> 2.5.0-1+deb12u6") == (
        (6 - patch) * len(HASHES)
    )
    assert run.stdout.count(f"{6 - patch} pending") == len(HASHES)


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
