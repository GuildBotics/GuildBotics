"""Check generated repository files through their command lines."""

import json
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]


@pytest.mark.parametrize(
    ("script", "generated", "damaged"),
    [
        (
            "generate-environment-catalog.py",
            "guildbotics/templates/environment",
            "cli_provision.json",
        ),
        ("generate-wire-schema.py", "wire/schema", "CopiedFile.json"),
    ],
)
def test_catalog_cli_detects_drift_and_restores_the_file(
    tmp_path, script, generated, damaged
):
    copy = tmp_path / "scripts" / script
    copy.parent.mkdir()
    shutil.copyfile(ROOT / "scripts" / script, copy)
    output = tmp_path / generated
    shutil.copytree(
        ROOT / generated, output, ignore=shutil.ignore_patterns("__pycache__")
    )
    file = output / damaged
    expected = file.read_bytes()

    def run(*args):
        return subprocess.run(
            [sys.executable, str(copy), *args],
            capture_output=True,
            encoding="utf-8",
        )

    assert run("--check").returncode == 0
    file.write_text("{}\n", encoding="utf-8")
    obsolete = output / "Obsolete.json"
    if script == "generate-wire-schema.py":
        obsolete.write_text("{}\n", encoding="utf-8")
    assert run("--check").returncode == 1
    assert file.read_text(encoding="utf-8") == "{}\n"
    result = run()
    assert result.returncode == 0, result.stderr
    assert file.read_bytes() == expected
    assert not obsolete.exists()


@pytest.mark.skipif(sys.platform == "win32", reason="Linux snapshot shell")
def test_grok_snapshot_keeps_only_the_executable(tmp_path):
    catalog = ROOT / "guildbotics/templates/environment/cli_provision.json"
    tools = json.loads(catalog.read_text(encoding="utf-8"))
    script = next(tool["install"] for tool in tools if tool["name"] == "grok")
    bindir = tmp_path / "bin"
    bindir.mkdir()
    curl = tmp_path / "curl"
    curl.write_text(
        """#!/bin/sh
cat <<'INSTALL'
set -eu
case ":$PATH:" in *":$GROK_BIN_DIR:"*) ;; *) exit 1 ;; esac
mkdir -p "$HOME/.grok" "$GROK_BIN_DIR"
printf '#!/bin/sh\\necho %s\\n' "$1" > "$HOME/.grok/build"
chmod +x "$HOME/.grok/build"
for name in grok agent gork; do
    ln -s "$HOME/.grok/build" "$GROK_BIN_DIR/$name"
done
INSTALL
""",
        encoding="utf-8",
    )
    curl.chmod(0o755)
    subprocess.run(
        ["bash", "-ec", script.replace("/usr/local/bin", str(bindir))],
        env={"HOME": str(tmp_path), "PATH": f"{tmp_path}:{bindir}:/usr/bin:/bin"},
        check=True,
    )
    assert list(bindir.iterdir()) == [bindir / "grok"]
    assert not (bindir / "grok").is_symlink()
    assert not (tmp_path / ".grok").exists()
