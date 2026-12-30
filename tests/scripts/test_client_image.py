"""Run the Hub recipe and audit with local substitutes for the container tools."""

import os
import subprocess
from pathlib import Path

import pytest

DOCKER = r"""#!/bin/bash
set -euo pipefail
arch=${5#linux/}
shift 6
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
            if [[ $(<sources.list) == *deb.debian.org* ]]; then
                if [[ $case != missing || $arch != arm64 ]]; then
                    echo index > "lists/repo_bookworm-security_main_binary-${arch}_Packages"
                fi
                if [[ $arch == arm64 && $case == failed ]]; then return 1; fi
            fi ;;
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
apt() {
    echo Listing...
    if [[ $arch == amd64 ]]; then
        echo 'libexpat1/oldstable-security 2.5.0-1+deb12u8 amd64 [upgradable from: 2.5.0-1+deb12u6]'
    elif [[ $case == unreadable ]]; then
        echo truncated
    fi
}
"""

HASHES = {
    "amd64": {
        "libexpat1": "ab185e13e7c2d81f727424f3d9df1437ddf514ecff897783f02d736d98979ee6",
        "expat": "15f67bbfb4ffdaba3f6d182c426adc69960233d054432f82b7389bf4f9e89f2d",
    },
    "arm64": {
        "libexpat1": "25f67f09d3088ac28bbb69147a8bc13d5aa01321e7b255cc86f469200f2d5440",
        "expat": "d50d0a6d5d2faa7842c08e0b593d2f8017f140cb738959db87b1a90af3c17de6",
    },
}


@pytest.mark.parametrize(
    "case,patch",
    [
        ("installed", 5),
        ("absent", 5),
        ("mixed", 5),
        ("current", 6),
        ("newer", 7),
        ("corrupt", 5),
        ("failed", 6),
        ("missing", 6),
        ("unreadable", 6),
    ],
)
def test_client_security_report(tmp_path: Path, case: str, patch: int) -> None:
    for arch in HASHES:
        (tmp_path / arch / "lists").mkdir(parents=True)
        (tmp_path / arch / "actions").touch()
    docker = tmp_path / "docker"
    docker.write_text(DOCKER)
    docker.chmod(0o755)
    (tmp_path / "tools").write_text(TOOLS)
    run = subprocess.run(
        ["bash", "scripts/check-client-image.sh"],
        cwd=Path(__file__).resolve().parents[2],
        env={
            "PATH": f"{tmp_path}:{os.defpath}",
            "TMPDIR": str(tmp_path),
            "case": case,
            "patch": str(patch),
        },
        capture_output=True,
        text=True,
    )
    for arch, packages in HASHES.items():
        expected = []
        if case in ("installed", "absent", "mixed", "corrupt"):
            for name, digest in packages.items():
                file = f"{name}_2.5.0-1+deb12u6_{arch}.deb"
                expected.extend([f"{name}=2.5.0-1+deb12u6", f"verify {digest} {file}"])
                if case == "corrupt":
                    break
                expected.append(f"install {file}")
                if case in ("absent", "mixed"):
                    break
        assert (tmp_path / arch / "actions").read_text().splitlines() == expected, (
            run.stderr
        )
    if case != "corrupt":
        assert "libexpat1 2.5.0-1+deb12u6 -> 2.5.0-1+deb12u8" in run.stdout, run.stderr
        assert "1 pending" in run.stdout
    if case in ("corrupt", "failed", "missing", "unreadable"):
        assert run.returncode != 0
        assert "linux/arm64:" in run.stderr
        assert "0 pending" not in run.stdout
    else:
        assert run.returncode == 0, run.stderr
        assert "0 pending" in run.stdout
