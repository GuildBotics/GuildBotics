"""Record the installed client toolchains and audit them against Debian Security."""

import argparse
import hashlib
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

HUB = Path("go/internal/hubcli")
RECORDS = Path("records/client-image")
ARCHES = ("amd64", "arm64")


def digest(data):
    return hashlib.sha256(data.encode()).hexdigest()


def recipe():
    source = (HUB / "clients.go").read_text()
    definition = re.search(
        r"var clientImage = environment.Recipe\{.*?\n\}", source, re.S
    )
    if not definition:
        raise ValueError("missing clientImage")
    match = re.fullmatch(
        r'var clientImage = environment\.Recipe\{\s*Image: "(golang:[\d.]+-([a-z]+)@sha256:[a-f0-9]{64})",'
        r'\s*Steps: \[\]environment.Step\{\{Label: "compilers", Script: clientImageScript\}\},\s*\}',
        definition[0],
    )
    steps = (HUB / "client-image.sh").read_text()
    if (
        not match
        or not steps.strip()
        or "//go:embed client-image.sh\nvar clientImageScript string" not in source
    ):
        raise ValueError("unsupported clientImage recipe")
    return match[1], match[2], steps


def generate(image, arch, steps):
    script = (
        r"""
set -eu
test "$(dpkg --print-architecture)" = "$1"
(
"""
        + steps
        + r"""
) >&2
dpkg-query -W -f='${db:Status-Status}\t${Package}\t${Version}\t${Architecture}\n'
"""
    )
    result = subprocess.run(
        [
            "docker",
            "run",
            "--rm",
            "--pull=always",
            "-i",
            "--platform",
            f"linux/{arch}",
            image,
            "/bin/sh",
            "-es",
            "--",
            arch,
        ],
        input=script,
        text=True,
        stdout=subprocess.PIPE,
        check=True,
    )
    return "".join(
        sorted(
            line.removeprefix("installed\t")
            for line in result.stdout.splitlines(True)
            if line.startswith("installed\t")
        )
    )


def installed(body, arch):
    packages = {}
    for line in body.splitlines():
        name, version, platform = line.split("\t")
        if not name or not version or name in packages or platform not in (arch, "all"):
            raise ValueError(f"invalid package row: {line}")
        packages[name] = (version, platform)
    required = {"dpkg", "gcc-mingw-w64-x86-64"}
    if arch == "arm64":
        required.update(("gcc-x86-64-linux-gnu", "libc6-dev-amd64-cross"))
    if missing := required - packages.keys():
        raise ValueError(f"incomplete inventory: {sorted(missing)}")
    return packages


def security_index(url, series, arch):
    suite = f"{series}-security"
    key = f"/usr/share/keyrings/debian-archive-{series}-security-automatic.gpg"
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        lists = root / "lists"
        lists.mkdir()
        (root / "empty").mkdir()
        config = root / "apt.conf"
        # Ignore host sources, caches, compression settings and post-update hooks.
        config.write_text(
            f'Dir::Etc::parts "{root}/empty";\nDir::Etc::main "/dev/null";\n'
        )
        # Single-UID member namespaces cannot switch to the _apt account.
        if os.geteuid() == 0 and re.fullmatch(
            r"\s*0\s+\d+\s+1\s*", Path("/proc/self/uid_map").read_text()
        ):
            with config.open("a") as stream:
                stream.write('APT::Sandbox::User "root";\n')
        source = root / "security.list"
        source.write_text(f"deb [arch={arch} signed-by={key}] {url} {suite} main\n")
        subprocess.run(
            [
                "apt-get",
                "-o",
                f"Dir::Etc::sourcelist={source}",
                "-o",
                f"Dir::Etc::sourceparts={root}/empty",
                "-o",
                f"Dir::State::lists={lists}",
                "-o",
                f"Dir::Cache={root}",
                "-o",
                f"APT::Architecture={arch}",
                "-o",
                "Acquire::EnableSrvRecords=false",
                "-o",
                "Acquire::Languages=none",
                "-o",
                "Acquire::Check-Valid-Until=true",
                "update",
                "--error-on=any",
            ],
            env={**os.environ, "APT_CONFIG": str(config)},
            stdout=sys.stderr,
            check=True,
        )

        def read_one(pattern):
            matches = list(lists.glob(pattern))
            if len(matches) != 1:
                raise ValueError(
                    f"expected one {pattern} in {suite}, found {len(matches)}"
                )
            return matches[0].read_text()

        release = read_one("*_InRelease")
        fields = release.splitlines()
        if f"Codename: {suite}" not in fields or not any(
            s.startswith("Valid-Until: ") for s in fields
        ):
            raise ValueError(f"missing expiry or unexpected suite for {suite}")
        return read_one(f"*_main_binary-{arch}_Packages")


def newer(candidate, current):
    result = subprocess.run(["dpkg", "--compare-versions", candidate, "gt", current])
    if result.returncode > 1 or result.returncode < 0:
        result.check_returncode()
    return result.returncode == 0


def audit(packages, index, arch):
    fixes = {}
    if not index.strip():
        raise ValueError("empty security index")
    for stanza in index.strip().split("\n\n"):
        fields = dict(
            line.split(": ", 1)
            for line in stanza.splitlines()
            if line.startswith(("Package: ", "Version: ", "Architecture: "))
        )
        name, version, platform = (
            fields["Package"],
            fields["Version"],
            fields["Architecture"],
        )
        if platform not in (arch, "all") or not version or not name:
            raise ValueError("invalid security index")
        if (
            name in packages
            and platform == packages[name][1]
            and newer(version, fixes.get(name, packages[name][0]))
        ):
            fixes[name] = version
    for name, version in sorted(fixes.items()):
        print(name, packages[name][0], "->", version)
    print(len(fixes), "pending")
    if fixes:
        print(
            "Refresh the pinned image or packages, regenerate both inventories and recheck."
        )


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("url")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--generate", action="store_true")
    mode.add_argument("--verify", action="store_true")
    args = parser.parse_args()
    image, series, steps = recipe()
    records = {}
    failed = False
    for arch in ARCHES:
        print(f"linux/{arch} {image}", flush=True)
        path = RECORDS / f"{arch}.tsv"
        try:
            if args.generate:
                body = generate(image, arch, steps)
            else:
                header, body = path.read_text().split("\n", 1)
            expected = f"# linux/{arch} {series} {image} recipe={digest(steps)} packages={digest(body)}"
            if not args.generate and header != expected:
                raise ValueError(f"stale or corrupt {path}, run --generate")
            packages = installed(body, arch)
            if args.generate:
                records[path] = expected + "\n" + body
            elif not args.verify:
                audit(packages, security_index(args.url, series, arch), arch)
        except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
            print(f"linux/{arch}: check failed: {error}", file=sys.stderr)
            failed = True
    if failed:
        sys.exit(1)
    for path, content in records.items():
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)


if __name__ == "__main__":
    main()
