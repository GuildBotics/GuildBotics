"""AI CLI tools a turn starts, played by the test: programs that speak a
provider's protocol on standard input and output from a script, and keep
what they were started with and sent in a log the test reads.

:func:`rpc_tool` answers JSON-RPC requests (the Codex App Server, ACP peers
such as Grok); :func:`stream_tool` writes a stream of JSON lines (Claude
Code's ``stream-json``) and exits.
"""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

_RPC = r"""
import json, sys
SCENARIO = json.loads(%(scenario)r)
LOG = %(log)r

def log(entry):
    with open(LOG, "a", encoding="utf-8") as file:
        file.write(json.dumps(entry) + "\n")

def send(message):
    sys.stdout.write(json.dumps(message) + "\n")
    sys.stdout.flush()

log({"argv": sys.argv[1:]})
answers = SCENARIO["answers"]
after = SCENARIO["after"]
for line in sys.stdin:
    try:
        message = json.loads(line)
    except ValueError:
        log({"unparsed": line})
        continue
    log({"received": message})
    method = message.get("method")
    if method is None or "id" not in message:
        for each in after.get(f"notified:{method}", []):
            send(each)
        continue
    answer = answers.get(method, {"result": {}})
    if isinstance(answer, list):
        answer = answer.pop(0) if len(answer) > 1 else answer[0]
    if answer.get("exit") is not None:
        sys.stderr.write(answer.get("stderr", ""))
        sys.stderr.flush()
        sys.exit(answer["exit"])
    if not answer.get("silent"):
        send({"jsonrpc": "2.0", "id": message["id"], **answer})
    queued = after.get(method, [])
    if queued and isinstance(queued[0], list):
        queued = queued.pop(0) if len(queued) > 1 else queued[0]
    for each in queued:
        if each == "exit":
            sys.exit(SCENARIO.get("exit_code", 0))
        if isinstance(each, dict) and "raw" in each:
            sys.stdout.write(each["raw"])
            sys.stdout.flush()
            continue
        send(each)
sys.stderr.write(SCENARIO.get("stderr", ""))
sys.exit(SCENARIO.get("exit_code", 0))
"""

_STREAM = r"""
import json, sys
SCENARIO = json.loads(%(scenario)r)
LOG = %(log)r
with open(LOG, "a", encoding="utf-8") as file:
    file.write(json.dumps({"argv": sys.argv[1:]}) + "\n")
    file.write(json.dumps({"stdin": sys.stdin.read()}) + "\n")
for line in SCENARIO["lines"]:
    sys.stdout.write((line if isinstance(line, str) else json.dumps(line)) + "\n")
sys.stdout.flush()
sys.stderr.write(SCENARIO.get("stderr", ""))
sys.exit(SCENARIO.get("exit_code", 0))
"""


def rpc_tool(
    log: Path,
    answers: dict[str, Any],
    after: dict[str, Any] | None = None,
    *,
    stderr: str = "",
    exit_code: int = 0,
) -> str:
    """A JSON-RPC peer: ``answers`` by method (a response's ``result`` or
    ``error``; a list is answered in turn, its last one from then on;
    ``{"exit": code}`` ends the peer instead), and the messages it sends
    ``after`` answering a method (``notified:<method>`` after a
    notification). It ends with ``stderr`` and ``exit_code`` when its input
    does."""
    scenario = {
        "answers": answers,
        "after": after or {},
        "stderr": stderr,
        "exit_code": exit_code,
    }
    return _RPC % {"scenario": json.dumps(scenario), "log": str(log)}


def stream_tool(
    log: Path, lines: list[Any], *, stderr: str = "", exit_code: int = 0
) -> str:
    """A tool that reads its input whole, writes ``lines`` (JSON values, or
    raw text), then ``stderr``, and exits with ``exit_code``."""
    scenario = {"lines": lines, "stderr": stderr, "exit_code": exit_code}
    return _STREAM % {"scenario": json.dumps(scenario), "log": str(log)}


def read_log(log: Path) -> list[dict[str, Any]]:
    """What the tool was started with and sent, in order."""
    if not log.exists():
        return []
    return [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]


def received(log: Path, method: str) -> list[dict[str, Any]]:
    """The params of every ``method`` the peer received."""
    return [
        entry["received"].get("params", {})
        for entry in read_log(log)
        if "received" in entry and entry["received"].get("method") == method
    ]


def argv(log: Path) -> list[list[str]]:
    """The arguments of every start of the tool."""
    return [entry["argv"] for entry in read_log(log) if "argv" in entry]
