"""The developer image workflow uses the real CLI grammar without Docker."""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
from pathlib import Path

import pytest


@pytest.mark.parametrize("override", [False, True])
def test_load_and_declare_archives_with_spaces_in_cli_path(tmp_path, override):
    home = tmp_path / "a user's home"
    binary = home / ".guildbotics/bin/guildbotics"
    binary.parent.mkdir(parents=True)
    binary.write_text(
        "#!/usr/bin/env python3\n"
        "import json,os,sys\n"
        "with open(os.environ['CLI_LOG'],'a') as log: log.write(json.dumps(sys.argv[1:])+'\\n')\n",
        encoding="utf-8",
    )
    binary.chmod(0o755)
    tools = tmp_path / "tools"
    tools.mkdir()
    docker = tools / "docker"
    docker.write_text(
        """#!/usr/bin/env python3
import hashlib, io, json, sys, tarfile
from pathlib import Path

if sys.argv[1] == "build":
    assert "--pull" in sys.argv and "--no-cache" in sys.argv
elif sys.argv[1:3] == ["image", "inspect"]:
    print("sha256:" + "a" * 64)
elif sys.argv[1] == "save":
    path = Path(sys.argv[sys.argv.index("--output") + 1])
    arch = path.stem.split("-")[-1]
    config = json.dumps({"architecture": arch}).encode()
    digest = hashlib.sha256(config).hexdigest()
    name = f"blobs/sha256/{digest}" if arch == "amd64" else f"{digest}.json"
    manifest = json.dumps([{"Config": name}]).encode()
    with tarfile.open(path, "w") as archive:
        for member, data in [(name, config), ("manifest.json", manifest)]:
            info = tarfile.TarInfo(member)
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
""",
        encoding="utf-8",
    )
    docker.chmod(0o755)
    cpu = tools / "uname"
    cpu.write_text("#!/bin/sh\necho arm64\n", encoding="utf-8")
    cpu.chmod(0o755)
    log = tmp_path / "cli.jsonl"
    env = dict(
        os.environ,
        HOME=str(home),
        PATH=f"{tools}{os.pathsep}{os.environ['PATH']}",
        CLI_LOG=str(log),
        ARCHIVE_DIR=str(tmp_path / "archive files"),
        PLATFORMS="linux/arm64,linux/amd64",
    )
    if override:
        env["GUILDBOTICS_CLI"] = str(binary)
    else:
        env.pop("GUILDBOTICS_CLI", None)
    env.pop("GUILDBOTICS_CLI_ARGS", None)
    script = Path(__file__).parents[2] / "scripts/build-agent-environment-image.sh"
    result = subprocess.run(
        ["bash", str(script), "local/agent:dev"],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    calls = [json.loads(line) for line in log.read_text().splitlines()]

    def digest(arch):
        config = json.dumps({"architecture": arch}).encode()
        return f"{arch}=sha256:{hashlib.sha256(config).hexdigest()}"

    assert calls[-1] == [
        "environment",
        "image",
        "declare",
        "local/agent:dev",
        "--digest",
        digest("arm64"),
        "--digest",
        digest("amd64"),
    ]
    base = tmp_path / "archive files"
    arm = str(base / "local_agent_dev-arm64.tar")
    amd = str(base / "local_agent_dev-amd64.tar")
    assert calls[:-1] == [
        ["environment", "image", "load", "--ci", arm],
        ["environment", "image", "load", arm],
        ["environment", "image", "load", "--ci", amd],
    ]
