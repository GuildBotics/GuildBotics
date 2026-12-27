"""Claude Code's own login, as the host starts it in the microVM: ``python -B
-m guildbotics.guest.claude_login <action> <contract>``. The person's terminal
is a connection to the host; the process itself prints one word, the state of
the login or that it did not finish, because the runtime keeps what it prints."""

from __future__ import annotations

import json
import os
import socket
import struct
import subprocess
import sys
from pathlib import Path

import pytest

#: Neither the link nor the code is real.
_LINK = "https://claude.example/oauth?state=fictitious-link"
_CODE = "fictitious-code"

#: The official CLI: it signs in in a terminal, and tells the login it has.
_CLAUDE = """
import json, os, sys
from pathlib import Path

login = Path(os.environ["CLAUDE_CONFIG_DIR"]) / "login.json"
action = sys.argv[sys.argv.index("auth") + 1]
if os.environ.get("CLAUDE_FAILS") == action:
    sys.exit("Failed")
if action == "login":
    assert sys.stdin.isatty() and sys.stdout.isatty()
    print("Open %(link)s", flush=True)
    code = input("Paste the code: ")
    print(f"columns={os.get_terminal_size().columns}")
    login.write_text(json.dumps({"code": code}))
elif action == "logout":
    login.unlink(missing_ok=True)
    print("Logged out")
elif login.exists():
    print(json.dumps({"loggedIn": True, "authMethod": "claude.ai",
                      "email": "aiko@example.com"}))
else:
    print(json.dumps({"loggedIn": False, "authMethod": "none"}))
    sys.exit(1)
"""


class LoginVm:
    """The microVM of a login, and the host's end of its terminal."""

    def __init__(self, root: Path) -> None:
        self.bin, self.state = root / "bin", root / "state"
        self.bin.mkdir()
        self.state.mkdir()

    def claude(self, source: str) -> None:
        path = self.bin / "claude"
        path.write_text(f"#!{sys.executable}\n{source}", encoding="utf-8")
        path.chmod(0o755)

    def sign_in(self) -> None:
        (self.state / "login.json").write_text("{}", encoding="utf-8")

    def start(
        self, action: str, request: dict | None = None, **more: str
    ) -> subprocess.Popen[str]:
        env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith("GUILDBOTICS_")
        }
        # Only the installed CLI, if any, is found.
        env |= {"PATH": str(self.bin), "CLAUDE_CONFIG_DIR": str(self.state)} | more
        process = subprocess.Popen(
            [
                *(sys.executable, "-B", "-m", "guildbotics.guest.claude_login"),
                *(action, "claude-ai"),
            ],
            env=env,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        assert process.stdin is not None
        process.stdin.write(json.dumps(request) if request else "")
        process.stdin.close()
        process.stdin = None
        return process

    def attended(
        self, action: str, **more: str
    ) -> tuple[subprocess.Popen[str], socket.socket]:
        """``action`` with its terminal, once it reached the host."""
        with socket.create_server(("127.0.0.1", 0)) as listener:
            listener.settimeout(20)
            process = self.start(
                action,
                {
                    "host": "127.0.0.1",
                    "port": listener.getsockname()[1],
                    "token": "once",
                    "columns": 80,
                    "rows": 24,
                },
                **more,
            )
            terminal, _ = listener.accept()
        terminal.settimeout(20)
        assert _until(terminal, "\n") == "once\n"
        return process, terminal


def _until(terminal: socket.socket, text: str) -> str:
    shown = ""
    while text not in shown:
        data = terminal.recv(1024)
        assert data, shown
        shown += data.decode()
    return shown


def _send(terminal: socket.socket, kind: int, body: bytes) -> None:
    terminal.sendall(struct.pack(">BH", kind, len(body)) + body)


@pytest.fixture
def login_vm(tmp_path):
    vm = LoginVm(tmp_path)
    vm.claude(_CLAUDE % {"link": _LINK})
    return vm


def test_a_person_signs_in_and_out_in_the_official_screens(login_vm):
    process, terminal = login_vm.attended("login")
    with terminal:
        shown = _until(terminal, "code: ")
        _send(terminal, 1, struct.pack(">HH", 40, 120))
        _send(terminal, 0, f"{_CODE}\r".encode())
        shown += _until(terminal, "columns=120")
        output, errors = process.communicate(timeout=20)
    # The runtime keeps the output: it has the state, and nothing of the login.
    assert (output, errors) == ("ready\n", "")
    assert _LINK in shown
    assert json.loads((login_vm.state / "login.json").read_text())["code"] == _CODE

    process, terminal = login_vm.attended("logout")
    with terminal:
        _until(terminal, "Logged out")
        assert process.communicate(timeout=20) == ("signed_out\n", "")


@pytest.mark.parametrize("before", [False, True], ids=["signed-out", "signed-in"])
def test_a_terminal_that_closes_ends_the_login(login_vm, before):
    if before:
        login_vm.sign_in()
    process, terminal = login_vm.attended("login")
    _until(terminal, "code: ")
    terminal.close()
    assert process.communicate(timeout=20) == ("unfinished\n", "")
    process = login_vm.start("status")
    kept = "ready" if before else "signed_out"
    assert process.communicate(timeout=20) == (f"{kept}\n", "")


@pytest.mark.parametrize("action", ["login", "logout"])
def test_a_login_from_before_does_not_hide_what_failed(login_vm, action):
    login_vm.sign_in()
    process, terminal = login_vm.attended(action, CLAUDE_FAILS=action)
    with terminal:
        _until(terminal, "Failed")
        assert process.communicate(timeout=20) == ("unfinished\n", "")
    process = login_vm.start("status")
    assert process.communicate(timeout=20) == ("ready\n", "")


@pytest.mark.parametrize(
    "told, code, state",
    [
        pytest.param(
            {"loggedIn": True, "authMethod": "claude.ai"}, 0, "ready", id="plan"
        ),
        pytest.param(
            {
                "loggedIn": True,
                "authMethod": "claude.ai",
                "apiKeySource": "ANTHROPIC_API_KEY",
            },
            0,
            "other_contract",
            id="key-left-behind",
        ),
        pytest.param(
            {"loggedIn": True, "authMethod": "api_key"}, 0, "other_contract", id="key"
        ),
        pytest.param(
            {"loggedIn": True, "authMethod": "oauth_token"},
            0,
            "other_contract",
            id="token",
        ),
        pytest.param(
            {"loggedIn": True, "authMethod": "new"}, 0, "other_contract", id="unknown"
        ),
        pytest.param({"loggedIn": True}, 0, "other_contract", id="unnamed"),
        pytest.param(
            {"loggedIn": False, "authMethod": "none"}, 1, "signed_out", id="none"
        ),
        pytest.param(
            {"loggedIn": True, "authMethod": "claude.ai"}, 1, "check_failed", id="fails"
        ),
        pytest.param("broken aiko@example.com", 0, "check_failed", id="broken"),
        pytest.param(None, 0, "check_failed", id="no-cli"),
    ],
)
def test_the_state_is_the_chosen_contracts_only_when_the_cli_says_so(
    login_vm, told, code, state
):
    if told is None:
        (login_vm.bin / "claude").unlink()
    else:
        text = told if isinstance(told, str) else json.dumps(told)
        login_vm.claude(f"import sys\nprint({text!r})\nsys.exit({code})\n")
    process = login_vm.start("status")
    assert process.communicate(timeout=20) == (f"{state}\n", "")
