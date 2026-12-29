"""The usage probe the host starts in a login microVM: ``python -B -m
guildbotics.guest.usage_probe <tool>``, which asks the tool's CLI (played by
the test, first on ``PATH``) for the account's usage and writes only the
normalized snapshot on standard output; any failure is a failing exit code
with nothing there, which the host takes for no snapshot."""

from __future__ import annotations

import fcntl
import json
import os
import subprocess
import sys
import time
from pathlib import Path
from typing import Any

import pytest

from guildbotics.intelligences.agent_runtime.wire import CLIENT_INFO
from tests.guildbotics.entry.fake_tools import argv, received, rpc_tool

_GROK = json.loads(
    (
        Path(__file__).parents[1]
        / "guest"
        / "fixtures"
        / "grok_billing_unified_weekly_zero_1_0_34.json"
    ).read_text(encoding="utf-8")
)


class LoginVm:
    """The login microVM: the provider's CLI the probe starts, installed by
    the test, and the probe itself as the host starts it."""

    def __init__(self, root: Path) -> None:
        self.bin = root / "bin"
        self.bin.mkdir(parents=True)
        self.log = root / "tool.log"

    def tool(self, name: str, source: str) -> None:
        path = self.bin / name
        path.write_text(f"#!{sys.executable}\n{source}", encoding="utf-8")
        path.chmod(0o755)

    def probe(self, tool: str) -> subprocess.CompletedProcess[str]:
        env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith("GUILDBOTICS_")
        }
        env["PATH"] = f"{self.bin}{os.pathsep}{env['PATH']}"
        return subprocess.run(
            [sys.executable, "-B", "-m", "guildbotics.guest.usage_probe", tool],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            env=env,
            check=False,
            timeout=60,
        )

    def snapshot(self, tool: str) -> dict[str, Any]:
        done = self.probe(tool)
        assert done.returncode == 0, done.stderr
        snapshot = json.loads(done.stdout)
        assert snapshot.pop("checked_at")
        return snapshot


@pytest.fixture
def vm(tmp_path: Path) -> LoginVm:
    return LoginVm(tmp_path / "vm")


def _window(window: str, used_percent: float, **fields: Any) -> dict[str, Any]:
    return {
        "window": window,
        "used_percent": used_percent,
        "resets_at": "",
        "window_minutes": None,
        "label": "",
        **fields,
    }


def test_codex_usage_is_read_from_the_app_server(vm: LoginVm) -> None:
    """What the App Server writes besides the answer -- a notification, an
    unparsable line, an answer to another request -- is passed over."""
    rate_limits = {
        "rateLimitsByLimitId": {
            "base_model_inference": {
                "limitName": "gpt-reserve",
                "primary": {"usedPercent": 10, "windowDurationMins": 10_080},
            },
            "codex": {
                "primary": {
                    "usedPercent": 42.5,
                    "resetsAt": 2_000_000_000,
                    "windowDurationMins": 300,
                },
                "secondary": {"usedPercent": 78, "windowMinutes": 10_080},
            },
        },
        "rateLimitResetCredits": {
            "availableCount": 1,
            "credits": [
                {
                    "id": "credit-1",
                    "resetType": "codexRateLimits",
                    "status": "available",
                    "expiresAt": 2_000_000_000,
                    "title": " Plan credit ",
                    "description": "Sample",
                }
            ],
        },
    }
    vm.tool(
        "codex",
        rpc_tool(
            vm.log,
            {
                "initialize": {"result": {"userAgent": "codex"}},
                "account/rateLimits/read": {"result": rate_limits},
            },
            {
                "initialize": [
                    {"raw": "not json\n"},
                    {"method": "account/updated", "params": {}},
                    {"jsonrpc": "2.0", "id": 7, "result": {}},
                ]
            },
        ),
    )

    assert vm.snapshot("codex") == {
        "agent": "codex",
        "windows": [
            _window(
                "primary",
                42.5,
                resets_at="2033-05-18T03:33:20+00:00",
                window_minutes=300,
            ),
            _window("secondary", 78.0, window_minutes=10_080),
            _window("primary", 10.0, window_minutes=10_080, label="gpt-reserve"),
        ],
        "limit_reached": False,
        "reset_credits": {
            "available_count": 1,
            "credits": [
                {
                    "id": "credit-1",
                    "reset_type": "codex_rate_limits",
                    "title": "Plan credit",
                    "expires_at": "2033-05-18T03:33:20+00:00",
                }
            ],
        },
    }
    assert argv(vm.log) == [["app-server"]]
    assert received(vm.log, "initialize") == [{"clientInfo": CLIENT_INFO}]
    assert received(vm.log, "initialized") == [{}]


def test_grok_usage_is_read_with_the_saved_login(vm: LoginVm) -> None:
    """Grok omits the percent while a unified weekly period is at 0%."""
    vm.tool(
        "grok",
        rpc_tool(
            vm.log,
            {
                "initialize": {"result": {"protocolVersion": 1}},
                "authenticate": {"result": {}},
                "_x.ai/billing": {"result": _GROK["billing"]},
                "_x.ai/auth/check_subscription": {"result": _GROK["subscription"]},
            },
        ),
    )

    assert vm.snapshot("grok") == {
        "agent": "grok",
        "windows": [
            _window(
                "subscription",
                0.0,
                resets_at="2026-09-25T07:37:18.756767+00:00",
                window_minutes=10_080,
            )
        ],
        "limit_reached": False,
        "reset_credits": None,
    }
    # The probe never lets the CLI update itself.
    assert argv(vm.log) == [["--no-auto-update", "agent", "stdio"]]
    assert received(vm.log, "initialize") == [
        {"protocolVersion": 1, "clientCapabilities": {}, "clientInfo": CLIENT_INFO}
    ]
    assert received(vm.log, "authenticate") == [{"methodId": "cached_token"}]


@pytest.mark.parametrize(
    ("tool", "source", "reason"),
    [
        (
            "codex",
            lambda log: rpc_tool(
                log,
                {
                    "account/rateLimits/read": {
                        "error": {"code": -32601, "message": "API key login"}
                    }
                },
            ),
            "API key login",
        ),
        (
            "codex",
            lambda log: rpc_tool(log, {"initialize": {"exit": 1}}),
            "Codex App Server closed the stream.",
        ),
        (
            "grok",
            lambda log: rpc_tool(log, {"authenticate": {"exit": 1}}),
            "Grok closed the stream.",
        ),
        (
            "claude",
            lambda log: stream_tool(log, ["Please log in."]),
            "Claude Code printed no usage JSON.",
        ),
        (
            "claude",
            lambda log: stream_tool(
                log, [{"is_error": True, "result": "Not available with API keys"}]
            ),
            "Claude Code /usage failed: Not available with API keys",
        ),
        (
            "claude",
            lambda log: stream_tool(log, [["unexpected"]]),
            "Claude Code /usage failed: None",
        ),
        (
            "claude",
            lambda log: stream_tool(log, [{"is_error": False, "result": "No plan"}]),
            "Claude Code reported no usage windows.",
        ),
        (
            "claude",
            lambda log: _OVERSIZED,
            "The usage response exceeded its size limit",
        ),
    ],
    ids=[
        "codex-error",
        "codex-exit",
        "grok-exit",
        "claude-text",
        "claude-error",
        "claude-shape",
        "claude-no-windows",
        "claude-oversized",
    ],
)
def test_no_usable_usage_is_a_failure_with_no_snapshot(
    vm: LoginVm, tool: str, source: Any, reason: str
) -> None:
    vm.tool(tool, source(vm.log))

    done = vm.probe(tool)

    assert (done.returncode, done.stdout) == (1, "")
    assert reason in done.stderr


def test_the_tools_processes_end_with_the_probe(vm: LoginVm, tmp_path: Path) -> None:
    """A process the tool leaves behind is ended with it: the probe ends the
    tool's whole process group before it exits."""
    lock = tmp_path / "left-behind.lock"
    vm.tool(
        "claude",
        f"""
import json, os, subprocess, sys, time
LOCK = {str(lock)!r}
subprocess.Popen(
    [sys.executable, "-c",
     "import fcntl, sys, time; f = open(sys.argv[1], 'w'); "
     "fcntl.flock(f, fcntl.LOCK_EX); open(sys.argv[1] + '.held', 'w').close(); "
     "time.sleep(60)", LOCK],
    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
)
while not os.path.exists(LOCK + ".held"):
    time.sleep(0.01)
print(json.dumps({{"is_error": False, "result": "Current session: 1% used"}}))
""",
    )

    assert vm.snapshot("claude")["windows"][0]["used_percent"] == 1.0

    with lock.open("w") as held:
        deadline = time.monotonic() + 10
        while True:
            try:
                fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                assert time.monotonic() < deadline, "the left process still runs"
                time.sleep(0.05)


@pytest.mark.parametrize(
    ("tool", "source", "reason"),
    [
        (
            "codex",
            lambda log: rpc_tool(
                log,
                {
                    "account/rateLimits/read": {
                        "error": {"code": -32601, "message": "API key login"}
                    }
                },
            ),
            "API key login",
        ),
        (
            "codex",
            lambda log: rpc_tool(log, {"initialize": {"exit": 1}}),
            "Codex App Server closed the stream.",
        ),
        (
            "grok",
            lambda log: rpc_tool(log, {"authenticate": {"exit": 1}}),
            "Grok closed the stream.",
        ),
    ],
    ids=[
        "codex-error",
        "codex-exit",
        "grok-exit",
    ],
)
def test_no_usable_usage_is_a_failure_with_no_snapshot(
    vm: LoginVm, tool: str, source: Any, reason: str
) -> None:
    vm.tool(tool, source(vm.log))

    done = vm.probe(tool)

    assert (done.returncode, done.stdout) == (1, "")
    assert reason in done.stderr


def test_the_tools_processes_end_with_the_probe(vm: LoginVm, tmp_path: Path) -> None:
    """A process the tool leaves behind is ended with it: the probe ends the
    tool's whole process group before it exits."""
    lock = tmp_path / "left-behind.lock"
    limits = {"rateLimits": {"primary": {"usedPercent": 1}}}
    answers = {"account/rateLimits/read": {"result": limits}}
    vm.tool(
        "codex",
        f"""
import os, subprocess, sys, time
LOCK = {str(lock)!r}
subprocess.Popen(
    [sys.executable, "-c",
     "import fcntl, sys, time; f = open(sys.argv[1], 'w'); "
     "fcntl.flock(f, fcntl.LOCK_EX); open(sys.argv[1] + '.held', 'w').close(); "
     "time.sleep(60)", LOCK],
    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
)
while not os.path.exists(LOCK + ".held"):
    time.sleep(0.01)
"""
        + rpc_tool(vm.log, answers),
    )

    assert vm.snapshot("codex")["windows"][0]["used_percent"] == 1.0

    with lock.open("w") as held:
        deadline = time.monotonic() + 10
        while True:
            try:
                fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                assert time.monotonic() < deadline, "the left process still runs"
                time.sleep(0.05)


@pytest.mark.parametrize("mode", ["ok", "changed", "failed", "signed_out"])
def test_claude_panel_stays_in_the_running_vm(vm: LoginVm, mode: str) -> None:
    vm.tool(
        "claude",
        f"""
import json, sys
from datetime import UTC, datetime, timedelta
mode = {mode!r}
print("private diagnostics", file=sys.stderr)
if "auth" in sys.argv:
    print(json.dumps(dict(loggedIn=mode != "signed_out", authMethod="claude.ai", account="private")))
else:
    assert sys.argv[1:] == ["--setting-sources","user","-p","/usage","--output-format","json","--no-session-persistence"]
    tomorrow = (datetime.now(UTC) + timedelta(days=1)).strftime("%b %d")
    panel = "Current session: 17% used · 42m of 5h · resets " + tomorrow + " at 10:50pm (UTC)"
    panel += "\\nCurrent week (all models): 23% used · resets " + tomorrow + ", 10am (UTC) · day 2"
    dated = (datetime.now(UTC) + timedelta(days=5)).strftime("%b %d, %Y")
    panel += "\\nCurrent week (Fable): 19% used · resets " + dated + ", 5am (UTC)"
    panel += "\\nCurrent week (Opus): 0% used"
    panel += "\\nCurrent week (Sonnet): 9% used · resets unknown"
    panel += "\\nCurrent week (Haiku): unknown"
    panel += "\\nCurrent week (private): 12% used · resets " + tomorrow + ", 10am (UTC)"
    print(json.dumps(dict(is_error=False, result="private" if mode == "changed" else panel, conversation="private")))
    sys.exit(mode == "failed")
""",
    )
    done = subprocess.run(
        [
            sys.executable,
            "-B",
            "-P",
            "-m",
            "guildbotics.guest.claude_usage",
            "claude-ai",
        ],
        env={"PATH": str(vm.bin), "PYTHONPATH": str(Path(__file__).parents[3])},
        capture_output=True,
        text=True,
        timeout=10,
        check=True,
    )
    assert not done.stderr and "private" not in done.stdout
    reading = json.loads(done.stdout)
    if mode != "ok":
        assert reading is None
        return
    assert reading["checked_at"]
    session, week, fable, opus, sonnet = reading["windows"]
    assert session["window"] == "session" and session["used_percent"] == 17
    assert session["resets_at"].endswith("T22:50:00+00:00")
    assert week["window"] == "week" and week["used_percent"] == 23
    assert week["resets_at"].endswith("T10:00:00+00:00")
    assert fable["resets_at"].endswith("T05:00:00+00:00")
    assert opus == {"window": "Opus", "used_percent": 0}
    assert sonnet == {"window": "Sonnet", "used_percent": 9}
