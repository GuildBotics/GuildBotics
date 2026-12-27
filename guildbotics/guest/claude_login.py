"""Claude Code's own login, inside the microVM that is only its own.

The person talks to the official ``claude auth`` in a terminal of this
microVM. The runtime copies what a process here prints into a log on the
host's disk, so the terminal goes to the host over a connection of its own:
all this process prints is one word, how the login stands or that what the
person began did not finish.
"""

from __future__ import annotations

import fcntl
import json
import os
import pty
import select
import socket
import struct
import subprocess
import sys
import termios
from typing import Any

READY = "ready"
SIGNED_OUT = "signed_out"
#: Signed in, but not by the way the person chose to pay.
OTHER_CONTRACT = "other_contract"
CHECK_FAILED = "check_failed"
#: No state: a login from before can still stand, and would look like success.
UNFINISHED = "unfinished"

#: As a turn starts it: a repository's settings name no key for it.
STATUS_COMMAND = (
    *("claude", "--setting-sources", "user"),
    *("auth", "status", "--json"),
)
STATUS_SECONDS = 60.0
#: How the CLI names the login of each contract a person can choose. What it
#: exits with is the same for all of them.
_METHODS = {"claude-ai": "claude.ai"}
#: What the host sends: its kind and length, then that many bytes.
_FRAME = struct.Struct(">BH")
_INPUT, _SIZE = 0, 1


def login_state(returncode: int | None, output: bytes, contract: str) -> str:
    """What ``STATUS_COMMAND`` says of the login. Its output also names the
    account: only what tells the contract is read, and nothing is passed on."""
    try:
        told = json.loads(output)
    except ValueError:
        return CHECK_FAILED
    if not isinstance(told, dict):
        return CHECK_FAILED
    if told.get("loggedIn") is False:
        return SIGNED_OUT
    if returncode != 0 or told.get("loggedIn") is not True:
        return CHECK_FAILED
    method = told.get("authMethod")
    if contract not in _METHODS or method != _METHODS[contract]:
        return OTHER_CONTRACT
    # A key left behind can be the one that is charged.
    return OTHER_CONTRACT if told.get("apiKeySource") else READY


def _check(contract: str) -> str:
    try:
        ended = subprocess.run(
            STATUS_COMMAND,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=STATUS_SECONDS,
            check=False,
        )
    except OSError, subprocess.SubprocessError:
        return CHECK_FAILED
    return login_state(ended.returncode, ended.stdout, contract)


def _resize(terminal: int, size: bytes) -> None:
    fcntl.ioctl(terminal, termios.TIOCSWINSZ, size + bytes(4))


def _write(terminal: int, data: bytes) -> None:
    while data:
        data = data[os.write(terminal, data) :]


def _attach(command: list[str], request: dict[str, Any]) -> bool:
    """Run ``command`` in a terminal whose other end is the host's, and answer
    whether it did what it was run for."""
    address = (request["host"], request["port"])
    with socket.create_connection(address, timeout=30) as host:
        host.settimeout(None)
        host.sendall(request["token"].encode() + b"\n")
        child, terminal = pty.fork()
        if child == 0:
            try:
                _resize(0, struct.pack("HH", request["rows"], request["columns"]))
                os.environ["TERM"] = "xterm-256color"
                os.execvp(command[0], command)
            finally:
                os._exit(127)
        try:
            _relay(terminal, host)
        except OSError:
            # The terminal's end, or the host's, is the end of both.
            pass
        finally:
            # The CLI is told as by any terminal that closes.
            os.close(terminal)
            _, ended = os.waitpid(child, 0)
        return ended == 0


def _relay(terminal: int, host: socket.socket) -> None:
    pending = b""
    while True:
        ready, _, _ = select.select([terminal, host.fileno()], [], [])
        if terminal in ready:
            if not (data := os.read(terminal, 1 << 16)):
                return
            host.sendall(data)
        if host.fileno() in ready:
            if not (data := host.recv(1 << 16)):
                return
            pending += data
            while len(pending) >= _FRAME.size:
                kind, length = _FRAME.unpack_from(pending)
                end = _FRAME.size + length
                if len(pending) < end:
                    break
                body, pending = pending[_FRAME.size : end], pending[end:]
                if kind == _INPUT:
                    _write(terminal, body)
                elif kind == _SIZE:
                    _resize(terminal, struct.pack("HH", *struct.unpack(">HH", body)))


def main(action: str, contract: str) -> None:
    try:
        finished = action == "status" or _attach(
            ["claude", "auth", action], json.load(sys.stdin)
        )
    except OSError, ValueError, KeyError:
        finished = False
    print(_check(contract) if finished else UNFINISHED, flush=True)


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2])
