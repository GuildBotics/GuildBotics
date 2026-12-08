"""The blackbox launcher accepts an explicitly configured CLI."""

import json
import shlex
import sys

from tests.blackbox.harness import Stack


def test_cli_uses_the_configured_program_and_arguments(monkeypatch, tmp_path):
    script = tmp_path / "cli with spaces.py"
    script.write_text(
        "import json, os, sys\n"
        "print(json.dumps([os.environ.get('PATH'), sys.argv[1:]]))\n",
        encoding="utf-8",
    )
    monkeypatch.setenv(
        "GUILDBOTICS_BLACKBOX_CLI",
        shlex.join([sys.executable, str(script), "--profile", "test"]),
    )
    stack = Stack(tmp_path, {"PATH": "/bin"}, None, None, tmp_path / "server.log")

    path, args = json.loads(stack.cli("member", "context"))
    assert path == "/bin"
    assert args == ["--profile", "test", "member", "context"]
