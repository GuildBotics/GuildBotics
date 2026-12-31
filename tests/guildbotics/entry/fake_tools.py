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
import json, os, sys
SCENARIO = json.loads(%(scenario)r)
LOG = %(log)r

def log(entry):
    with open(LOG, "a", encoding="utf-8") as file:
        file.write(json.dumps(entry) + "\n")

def send(message):
    sys.stdout.write(json.dumps(message) + "\n")
    sys.stdout.flush()

def resolve(each):
    if isinstance(each, dict) and "reply_to" in each:
        reply = {k: v for k, v in each.items() if k != "reply_to"}
        return {"jsonrpc": "2.0", "id": asked[each["reply_to"]], **reply}
    return each

log({"argv": sys.argv[1:], "cwd": os.getcwd()})
answers = SCENARIO["answers"]
after = SCENARIO["after"]
asked = {}
for line in sys.stdin:
    try:
        message = json.loads(line)
    except ValueError:
        log({"unparsed": line})
        continue
    log({"received": message})
    method = message.get("method")
    if method is None or "id" not in message:
        queued = after.get(f"notified:{method}", [])
    else:
        asked[method] = message["id"]
        answer = answers.get(method, {"result": {}})
        if isinstance(answer, list):
            answer = answer.pop(0) if len(answer) > 1 else answer[0]
        sys.stderr.write(answer.get("stderr", ""))
        sys.stderr.flush()
        if answer.get("exit") is not None:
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
        if isinstance(each, dict) and "together" in each:
            lines = [json.dumps(resolve(one)) + "\n" for one in each["together"]]
            sys.stdout.write("".join(lines))
            sys.stdout.flush()
            continue
        send(resolve(each))
sys.stderr.write(SCENARIO.get("stderr", ""))
sys.exit(SCENARIO.get("exit_code", 0))
"""

_STREAM = r"""
import json, os, sys, time
SCENARIO = json.loads(%(scenario)r)
LOG = %(log)r
if "auth" in sys.argv:
    with open(LOG, "a", encoding="utf-8") as file:
        file.write(json.dumps({"checked": sys.argv[1:]}) + "\n")
    print(json.dumps(SCENARIO["login"]))
    sys.exit(0 if SCENARIO["login"].get("loggedIn") else 1)
with open(LOG, "a", encoding="utf-8") as file:
    file.write(json.dumps({"argv": sys.argv[1:], "pid": os.getpid()}) + "\n")
    file.write(json.dumps({"env": dict(os.environ)}) + "\n")
if SCENARIO["protects"]:
    sys.stdin.readline()
    policy = {"stdout": os.environ["GUILDBOTICS_CLAUDE_POLICY"]}
    hook = {"subtype": "hook_response", "hook_event": "SessionStart", **policy}
    print(json.dumps({"type": "system", **hook}), flush=True)
with open(LOG, "a", encoding="utf-8") as file:
    file.write(json.dumps({"stdin": sys.stdin.readline()}) + "\n")
for line in SCENARIO["lines"]:
    if line == "read_user":
        sys.stdout.flush()
        incoming = json.loads(sys.stdin.readline())
        with open(LOG, "a", encoding="utf-8") as file:
            file.write(json.dumps({"instruction": incoming}) + "\n")
        continue
    if line == "replay_user":
        line = {**incoming, "isReplay": True}
    sys.stdout.write((line if isinstance(line, str) else json.dumps(line)) + "\n")
sys.stdout.flush()
sys.stderr.write(SCENARIO.get("stderr", ""))
sys.stderr.flush()
if SCENARIO.get("linger"):
    time.sleep(3600)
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
    ``{"exit": code}`` ends the peer instead; an answer's ``stderr`` is
    written to standard error first), and the messages it sends
    ``after`` answering a method (``notified:<method>`` after a
    notification). Among those, ``{"reply_to": method, "result": ...}``
    answers the last request of ``method``, for one answered ``silent`` at
    first; ``{"together": [...]}`` writes its messages in one write; and
    ``"exit"`` ends the peer. It ends with ``stderr`` and ``exit_code`` when its input
    does."""
    scenario = {
        "answers": answers,
        "after": after or {},
        "stderr": stderr,
        "exit_code": exit_code,
    }
    return _RPC % {"scenario": json.dumps(scenario), "log": str(log)}


def stream_tool(
    log: Path,
    lines: list[Any],
    *,
    stderr: str = "",
    exit_code: int = 0,
    linger: bool = False,
    protects: bool = True,
    login: dict[str, Any] | None = None,
) -> str:
    """A tool that shows its managed settings applied, unless ``protects`` is
    false and the ``lines`` do, reads the work, writes ``lines`` (JSON values, or
    raw text), then ``stderr``, and exits with ``exit_code`` -- or, when it
    ``linger``s, keeps running until it is ended. It logs its arguments, its
    process id (``pid``) and its environment (``env``) too. Asked for its
    login (``auth status``), it logs the arguments (``checked``) and tells
    ``login``, by default one of a Claude.ai plan."""
    scenario = {
        "lines": lines,
        "stderr": stderr,
        "exit_code": exit_code,
        "linger": linger,
        "protects": protects,
        "login": login or {"loggedIn": True, "authMethod": "claude.ai"},
    }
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
