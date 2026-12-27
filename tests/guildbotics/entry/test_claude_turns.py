"""Claude Code turns, from the command's entry: what the guest starts Claude
Code with and sends it, and what it makes of the ``stream-json`` events
Claude Code prints -- the reply, the turn's records and the conversation the
host keeps."""

from __future__ import annotations

import asyncio
import json
import os
import signal
from functools import partial
from typing import Any

import pytest

from guildbotics.guest import claude, factory, interruption, provider_process
from guildbotics.guest.claude import ClaudeStreamJsonAdapter
from guildbotics.intelligences.agent_runtime.models import (
    AgentEventKind,
    ConversationKey,
    ConversationRecord,
)
from guildbotics.intelligences.agent_runtime.wire import MEMBER_BROKER_TOKEN_ENV
from guildbotics.utils.process_limits import STREAM_READ_LIMIT
from tests.guildbotics.entry.answers import (
    COMPLETION_CASES,
    assert_completing,
    completing,
    continuation,
)
from tests.guildbotics.entry.fake_tools import argv, read_log, stream_tool
from tests.guildbotics.entry.host_double import Refused

_KEY = ConversationKey("aiko", "claude", "manual", "run-1")
_RESET_AT = 1_786_155_000
_RESET_ISO = "2026-08-08T02:10:00+00:00"


def _init(session: str = "session-1", model: str = "claude-sonnet-5") -> dict:
    return {
        "type": "system",
        "subtype": "init",
        "session_id": session,
        "model": model,
        "tools": ["Bash"],
    }


def _result(text: str = "final", **fields: Any) -> dict:
    return {
        "type": "result",
        "subtype": "success",
        "session_id": "session-1",
        "result": text,
        **fields,
    }


def _error_result(text: str, subtype: str = "error_during_execution") -> dict:
    return _result(text, subtype=subtype, is_error=True)


def _api_retry(error: str, delay: Any = 2500) -> dict:
    return {
        "type": "system",
        "subtype": "api_retry",
        "error": error,
        "attempt": 1,
        "max_retries": 1,
        "retry_delay_ms": delay,
    }


def _rate_limit_event(status: str, **info: Any) -> dict:
    return {
        "type": "rate_limit_event",
        "session_id": "session-1",
        "rate_limit_info": {"status": status, **info},
    }


def _claude(
    guest,
    host,
    log,
    lines: list[Any] | None,
    *,
    parameters: dict | None = None,
    effort: dict | None = None,
    level: str = "",
    **tool: Any,
) -> None:
    """Install Claude Code printing ``lines`` (none installed for ``None``),
    the brain slot running it, and the command ``ask`` asking it, at the
    effort ``level``; ``resume`` runs ``ask`` in the work's session."""
    if lines is not None:
        host.tool("claude", stream_tool(log, lines, **tool))
    guest.ai_cli("agent", "claude", parameters=parameters or {}, effort=effort or {})
    frontmatter = f"brain: agent\neffort: {level}\n" if level else "brain: agent\n"
    guest.command("ask", f"---\n{frontmatter}---\nSay hello\n", suffix=".md")
    guest.command(
        "resume",
        "async def main(context):\n"
        "    return await context.invoke(\n"
        "        'ask', agent_execution_context={'resume_policy': 'auto'}\n"
        "    )\n",
    )


def _seed(host, **fields: Any) -> None:
    """The work's conversation as the host holds it before the run."""
    host.conversations[_KEY] = ConversationRecord(
        key=_KEY, provider_session_id="session-1", provider="claude", **fields
    )


def _logged(log, key: str) -> Any:
    (value,) = [entry[key] for entry in read_log(log) if key in entry]
    return value


def _ended(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    return False


@pytest.mark.asyncio
async def test_a_resumed_turn_runs_claude_in_its_session_and_records_what_it_did(
    guest, host, tmp_path, monkeypatch
):
    # The turn inherits the environment's variables: the guest sets this one.
    monkeypatch.delenv("IS_SANDBOX", raising=False)
    log = tmp_path / "claude.log"
    _seed(host, effective_model="claude-opus-5[1m]", effective_effort="high")
    large = "x" * (2 * 2**16)  # Beyond asyncio's default line limit.
    _claude(
        guest,
        host,
        log,
        [
            _init(),
            # Lines that hold no object carry nothing.
            "[1, 2]",
            '"text"',
            # The prompt, replayed.
            {
                "type": "user",
                "session_id": "session-1",
                "message": {"content": [{"type": "text", "text": "Say hello"}]},
            },
            {
                "type": "stream_event",
                "session_id": "session-1",
                "event": {"type": "message_start"},
            },
            {
                "type": "stream_event",
                "session_id": "session-1",
                "event": {"delta": {"type": "text_delta", "text": "working"}},
            },
            # The allowed status that opens every turn is not recorded; one
            # with a reading is, and so is every rejection, which does not
            # fail a turn that recovers.
            _rate_limit_event("allowed", resetsAt=_RESET_AT),
            _rate_limit_event(
                "allowed",
                resetsAt=_RESET_AT,
                rateLimitType="five_hour",
                utilization=56,
            ),
            *(
                _rate_limit_event("rejected", resetsAt=resets_at)
                for resets_at in ("soon", -1, 10**20)
            ),
            _api_retry("rate_limit"),
            {
                "type": "assistant",
                "session_id": "session-1",
                "message": {
                    "content": [
                        {
                            "type": "tool_use",
                            "id": "bash-1",
                            "name": "Bash",
                            "input": {"command": "uv run pytest"},
                        },
                        {
                            "type": "tool_use",
                            "id": "write-1",
                            "name": "Write",
                            "input": {"file_path": "guildbotics/a.py"},
                        },
                        {
                            "type": "tool_use",
                            "id": "grep-1",
                            "name": "Grep",
                            "input": {"path": "tests"},
                        },
                        "not a block",
                        {"type": "thinking", "thinking": "hmm"},
                        {"type": "text", "text": "done"},
                    ]
                },
            },
            {
                "type": "user",
                "session_id": "session-1",
                "message": {
                    "content": [
                        {
                            "type": "tool_result",
                            "tool_use_id": "bash-1",
                            "content": large,
                        },
                        {
                            "type": "tool_result",
                            "tool_use_id": "write-1",
                            "content": [{"type": "text", "text": "written"}],
                        },
                        {
                            "type": "tool_result",
                            "tool_use_id": "grep-1",
                            "content": None,
                            "is_error": True,
                        },
                        # Of a tool use this turn did not see start.
                        {"type": "tool_result", "tool_use_id": "old-1", "content": 3},
                    ]
                },
            },
            {
                "type": "system",
                "subtype": "compact_boundary",
                "session_id": "session-1",
                "compact_metadata": {"trigger": "auto", "pre_tokens": 150_000},
            },
            _result(
                usage={
                    "input_tokens": 4,
                    "output_tokens": 3,
                    "cache_read_input_tokens": -2,
                    "cache_creation_input_tokens": "many",
                }
            ),
        ],
    )

    reply = await guest.run("resume")

    assert reply.failure is None and reply.text_output == "final"
    (args,) = argv(log)
    assert args[args.index("--resume") + 1] == "session-1"
    # Resuming sends the recorded model and effort again.
    assert args[args.index("--model") + 1] == "claude-opus-5[1m]"
    assert args[args.index("--effort") + 1] == "high"
    assert args[args.index("--permission-mode") + 1] == "bypassPermissions"
    assert json.loads(args[args.index("--settings") + 1]) == {
        "sandbox": {"enabled": False}
    }
    # The member broker the host lent the turn is the only MCP server, its
    # token read from the environment rather than written in the arguments.
    assert "--strict-mcp-config" in args
    assert json.loads(args[args.index("--mcp-config") + 1]) == {
        "mcpServers": {
            "guildbotics_member": {
                "type": "http",
                "url": "http://127.0.0.1:1/mcp",
                "timeout": 610_000,
                "headers": {"Authorization": f"Bearer ${{{MEMBER_BROKER_TOKEN_ENV}}}"},
                "alwaysLoad": True,
            }
        }
    }
    env = _logged(log, "env")
    assert env[MEMBER_BROKER_TOKEN_ENV] == "member-token"
    # Root inside the microVM: without it Claude Code refuses the mode above.
    assert env["IS_SANDBOX"] == "1"
    (sent,) = [json.loads(line) for line in _logged(log, "stdin").splitlines()]
    assert sent["type"] == "user" and sent["message"]["role"] == "user"
    (prompt,) = sent["message"]["content"]
    assert "turn-grant-1" in prompt["text"]
    assert prompt["text"].endswith("\n\nSay hello")

    events = host.events()
    (policy,) = [event for event in events if event.kind is AgentEventKind.APPROVAL]
    assert (policy.approval, policy.details) == (
        "bypassPermissions",
        {"bash_sandbox": False},
    )
    (initialized,) = [event for event in events if event.name == "initialized"]
    assert initialized.details == {"model": "claude-sonnet-5", "tools": ["Bash"]}
    assert [
        (event.kind, event.message)
        for event in events
        if event.kind is AgentEventKind.ASSISTANT
    ] == [(AgentEventKind.ASSISTANT, "working"), (AgentEventKind.ASSISTANT, "done")]
    assert [event.details for event in events if event.name == "rate_limit_status"] == [
        {
            "status": "allowed",
            "rate_limit_type": "five_hour",
            "utilization": 56,
            "retry_after_at": _RESET_ISO,
        },
        {"status": "rejected"},
        {"status": "rejected"},
        {"status": "rejected"},
    ]
    assert [
        (event.kind, event.name, event.item_id, event.command, event.path)
        for event in events
        if event.item_id
    ] == [
        (AgentEventKind.COMMAND, "started", "bash-1", "uv run pytest", ""),
        (AgentEventKind.FILE_CHANGE, "started", "write-1", "Write", "guildbotics/a.py"),
        (AgentEventKind.TOOL, "started", "grep-1", "Grep", "tests"),
        (AgentEventKind.COMMAND, "completed", "bash-1", "uv run pytest", ""),
        (
            AgentEventKind.FILE_CHANGE,
            "completed",
            "write-1",
            "Write",
            "guildbotics/a.py",
        ),
        (AgentEventKind.TOOL, "completed", "grep-1", "Grep", "tests"),
        (AgentEventKind.TOOL, "completed", "old-1", "", ""),
    ]
    completed = {
        event.item_id: (event.message, event.details["is_error"])
        for event in events
        if event.item_id and event.name == "completed"
    }
    assert completed == {
        "bash-1": (large, False),
        "write-1": ("written", False),
        "grep-1": ("", True),
        "old-1": ("", False),
    }
    (compaction,) = [event for event in events if event.name == "context_compaction"]
    assert compaction.details["compact_metadata"] == {
        "trigger": "auto",
        "pre_tokens": 150_000,
    }
    (finished,) = [
        event
        for event in events
        if event.kind is AgentEventKind.TURN and event.name == "completed"
    ]
    assert finished.usage == {
        "input_tokens": 4,
        "output_tokens": 3,
        "cached_input_tokens": 0,
    }

    record = host.conversation()
    assert record.provider_session_id == "session-1"
    # The model Claude Code reported, and the effort sent this turn.
    assert (record.effective_model, record.effective_effort) == (
        "claude-sonnet-5",
        "high",
    )
    # A compacted session is not resumed again.
    assert (record.healthy, record.rotation_reason) == (False, "context_compaction")
    (summary,) = host.summaries()
    assert (summary.status, summary.model, summary.effort) == (
        "finished",
        "claude-sonnet-5",
        "high",
    )


def _applied(policy: str = "policy-1") -> dict:
    """What Claude Code prints of the managed settings' session start hook."""
    return {
        "type": "system",
        "subtype": "hook_response",
        "hook_event": "SessionStart",
        "stdout": f"{policy}\n",
    }


@pytest.fixture
def own_environment(host, monkeypatch):
    """The microVM that is Claude Code's own, whose host still lends a turn a
    login, an endpoint and a state directory."""
    for name in ("IS_SANDBOX", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"):
        monkeypatch.delenv(name, raising=False)
    monkeypatch.setenv("PATH", f"{host.bin}{os.pathsep}{os.environ['PATH']}")
    monkeypatch.setenv("GUILDBOTICS_CLAUDE_POLICY", "policy-1")
    monkeypatch.setenv("GUILDBOTICS_CLAUDE_CONTRACT", "claude-ai")
    monkeypatch.setenv("CLAUDE_CONFIG_DIR", "/fixture/claude")
    host.turn_env = {
        "ANTHROPIC_AUTH_TOKEN": "lent-token",
        "CLAUDE_CONFIG_DIR": "/fixture/other",
        "PATH": "/fixture/bin",
    }


@pytest.mark.asyncio
@pytest.mark.usefixtures("own_environment")
async def test_claude_in_its_own_environment_runs_with_its_own_login_and_sandbox(
    guest, host, tmp_path
):
    log = tmp_path / "claude.log"
    login = tmp_path / ".credentials.json"
    login.write_text("its own", encoding="utf-8")
    host.turn_files = {str(login): '{"stand_in": true}'}
    # Its first line is the start of a session, answered with its protection;
    # the work follows only then.
    _claude(guest, host, log, [_applied(), "read_user", _init(), _result()])

    reply = await guest.run("ask")

    assert reply.failure is None
    (args,) = argv(log)
    assert args[args.index("--permission-mode") + 1] == "dontAsk"
    # Nothing on the command line loosens the managed settings, and the
    # repository's settings are not read.
    assert "--settings" not in args
    assert args[args.index("--setting-sources") + 1] == "user"
    # Of what the host lends a turn, only the member broker's token arrives.
    assert login.read_text(encoding="utf-8") == "its own"
    env = _logged(log, "env")
    # The login was asked for as the work runs: a repository names no key.
    asked = _logged(log, "checked")
    assert asked[:2] == ["--setting-sources", "user"]
    assert asked[:2] == args[(at := args.index("--setting-sources")) : at + 2]
    assert env[MEMBER_BROKER_TOKEN_ENV] == "member-token"
    assert env["CLAUDE_CONFIG_DIR"] == "/fixture/claude"
    assert env["PATH"].startswith(str(host.bin))
    assert not {"IS_SANDBOX", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"} & set(env)
    (policy,) = [e for e in host.events() if e.kind is AgentEventKind.APPROVAL]
    assert (policy.approval, policy.details) == ("dontAsk", {"bash_sandbox": True})
    assert "Say hello" not in _logged(log, "stdin")
    (work,) = _logged(log, "instruction")["message"]["content"]
    assert work["text"].endswith("\n\nSay hello")


@pytest.mark.asyncio
@pytest.mark.usefixtures("own_environment")
@pytest.mark.parametrize(
    ("login", "said"),
    [
        pytest.param(
            {"loggedIn": False, "authMethod": "none"}, "is not signed in", id="none"
        ),
        # A key left behind answers with the exit code of the plan's login.
        pytest.param(
            {
                "loggedIn": True,
                "authMethod": "claude.ai",
                "apiKeySource": "ANTHROPIC_API_KEY",
                "email": "aiko@example.com",
            },
            "of the contract you chose",
            id="another-contract",
        ),
        pytest.param({"unknown": True}, "could not be checked", id="untold"),
    ],
)
async def test_claude_whose_login_is_not_the_chosen_contracts_starts_no_work(
    guest, host, tmp_path, login, said
):
    log = tmp_path / "claude.log"
    _claude(guest, host, log, [_applied(), "read_user", _result()], login=login)

    reply = await guest.run("ask")

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result is not None and result["error_category"] == "configuration"
    assert said in json.dumps(result)
    # It was asked, and never started; what it told of the account is not kept.
    assert argv(log) == []
    assert _logged(log, "checked")
    assert "aiko@example.com" not in reply.model_dump_json()


@pytest.mark.asyncio
@pytest.mark.usefixtures("own_environment")
@pytest.mark.parametrize(
    "start",
    [
        pytest.param([_init()], id="settings-ignored"),
        pytest.param([_applied("policy-0"), _init()], id="other-settings"),
        pytest.param([_result()], id="no-start"),
        pytest.param([], id="silent"),
    ],
)
async def test_claude_that_did_not_apply_its_protection_is_given_no_work(
    guest, host, tmp_path, monkeypatch, start
):
    if not start:
        monkeypatch.setattr(claude, "_START_SECONDS", 0.5)
    log = tmp_path / "claude.log"
    _claude(guest, host, log, [*start, "read_user"], linger=True)

    reply = await guest.run("ask")

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result is not None and result["error_category"] == "configuration"
    entries = read_log(log)
    assert all(_ended(entry["pid"]) for entry in entries if "pid" in entry)
    # Neither the work nor an instruction for it was sent, or asked for.
    assert not [entry for entry in entries if "instruction" in entry]
    assert "Say hello" not in json.dumps(entries)
    assert "wait_instruction" not in host.names()
    assert not [e for e in host.events() if e.kind is AgentEventKind.APPROVAL]


@pytest.mark.asyncio
@pytest.mark.usefixtures("own_environment")
@pytest.mark.parametrize("start", [[], [_applied()]], ids=["first", "after-its-hook"])
async def test_claude_whose_sandbox_cannot_start_says_so_itself(
    guest, host, tmp_path, start
):
    lines = [*start, _error_result("sandbox required")]
    _claude(guest, host, tmp_path / "log", lines)

    reply = await guest.run("ask")

    assert reply.failure is not None
    assert "sandbox required" in reply.failure.message


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("seeded", "parameters", "effort", "level", "flags", "reported_effort"),
    [
        pytest.param(None, {}, {}, "high", {}, "", id="nothing-to-impose"),
        pytest.param(
            None,
            {"model": "opus-x"},
            {"high": {"effort": "XHigh"}},
            "high",
            {"--model": "opus-x", "--effort": "xhigh"},
            "xhigh",
            id="model-and-level",
        ),
        pytest.param(
            None,
            {},
            {"high": {"effort": "extreme"}},
            "high",
            {},
            "",
            id="level-claude-does-not-offer",
        ),
        pytest.param(
            None,
            {},
            {"high": {"model": "opus-x", "reasoning_effort": "high"}},
            "high",
            {"--model": "opus-x"},
            "",
            id="model-only-and-a-setting-claude-has-not",
        ),
        pytest.param(
            {"effective_model": "claude-opus-5[1m]", "effective_effort": "low"},
            {"model": "claude-sonnet-5"},
            {"high": {"effort": "high"}},
            "high",
            {"--resume": "session-1", "--model": "claude-sonnet-5", "--effort": "high"},
            "high",
            id="configured-settings-win-when-resuming",
        ),
    ],
)
async def test_the_model_and_effort_claude_runs_with(
    guest, host, tmp_path, seeded, parameters, effort, level, flags, reported_effort
):
    log = tmp_path / "claude.log"
    if seeded is not None:
        _seed(host, **seeded)
    _claude(
        guest,
        host,
        log,
        [_init(model="claude-sonnet-5"), _result()],
        parameters=parameters,
        effort=effort,
        level=level,
    )

    reply = await guest.run("resume")

    assert reply.failure is None
    (args,) = argv(log)
    assert {
        flag: args[args.index(flag) + 1]
        for flag in ("--resume", "--model", "--effort")
        if flag in args
    } == flags
    # The model is the one Claude Code reported; the effort, which it does
    # not report, the level the turn imposed.
    (summary,) = host.summaries()
    assert (summary.model, summary.effort) == ("claude-sonnet-5", reported_effort)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("lines", "tool", "category", "details", "rotated"),
    [
        pytest.param(["not-json"], {}, "protocol", {}, True, id="malformed-line"),
        pytest.param(
            ['{"type": "user", "pad": "' + "x" * STREAM_READ_LIMIT + '"}'],
            {},
            "protocol",
            {},
            True,
            id="line-beyond-the-stream-limit",
        ),
        pytest.param([], {}, "protocol", {}, True, id="no-terminal-result"),
        pytest.param(
            [
                _rate_limit_event("allowed"),
                _init(),
                _result(""),
            ],
            {},
            "protocol",
            {},
            True,
            id="empty-response",
        ),
        pytest.param(
            [{"type": "result", "subtype": "success", "result": "final"}],
            {},
            "protocol",
            {},
            True,
            id="no-session",
        ),
        pytest.param(
            [_api_retry("authentication_failed")],
            {},
            "authentication",
            {},
            True,
            id="authentication",
        ),
        pytest.param(
            [
                _api_retry("overloaded"),
                _init(),
                _api_retry("rate_limit"),
                _error_result(""),
            ],
            {},
            "rate_limited",
            {"retry_after_seconds": "2.5", "retry_delay_ms": "2500"},
            False,
            id="rate-limit-retry",
        ),
        pytest.param(
            [_api_retry("rate_limit", delay="soon"), _error_result("rate limited")],
            {},
            "rate_limited",
            {"retry_after_seconds": "0.0"},
            False,
            id="rate-limit-retry-without-a-delay",
        ),
        pytest.param(
            [
                _rate_limit_event(
                    "rejected", resetsAt=_RESET_AT, rateLimitType="five_hour"
                ),
                _api_retry("rate_limit"),
                _error_result("rate limited"),
            ],
            {},
            "rate_limited",
            {
                "status": "rejected",
                "rate_limit_type": "five_hour",
                "retry_after_at": _RESET_ISO,
            },
            False,
            id="rejection-names-the-exact-reset",
        ),
        pytest.param(
            [
                _api_retry("rate_limit"),
                _rate_limit_event("rejected", resetsAt=_RESET_AT),
                _error_result("rate limited"),
            ],
            {},
            "rate_limited",
            {"retry_after_at": _RESET_ISO},
            False,
            id="later-rejection-names-the-exact-reset",
        ),
        pytest.param(
            [
                _error_result(
                    "You've hit your session limit · resets 12:50pm (Asia/Tokyo)",
                    subtype="success",
                )
            ],
            {},
            "rate_limited",
            {
                "retry_after_text": "resets 12:50pm (Asia/Tokyo)",
                "retry_after_timezone": "Asia/Tokyo",
            },
            False,
            id="session-limit",
        ),
        pytest.param(
            [_error_result("You've hit your session limit")],
            {},
            "rate_limited",
            {},
            False,
            id="session-limit-without-a-reset",
        ),
        pytest.param(
            [_error_result("provider stopped unexpectedly")],
            {},
            "process",
            {"subtype": "error_during_execution"},
            True,
            id="error-result",
        ),
        pytest.param(
            [],
            {"exit_code": 9, "stderr": "provider stopped\n"},
            "process",
            {"returncode": "9"},
            True,
            id="exit-without-a-result",
        ),
        pytest.param(None, {}, "process", {}, False, id="not-installed"),
    ],
)
async def test_how_a_failed_claude_turn_ends(
    guest, host, tmp_path, lines, tool, category, details, rotated
):
    log = tmp_path / "claude.log"
    if lines is None:
        # Nothing the tests' own environment offers either.
        host.turn_env = {"PATH": str(host.bin)}
    _claude(guest, host, log, lines, **tool)

    reply = await guest.run("ask")

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result is not None
    assert result["error_category"] == category
    assert details.items() <= result["error_details"].items()
    if "returncode" in details:
        assert "provider stopped" in result["stderr"]
    unhealthy = [
        arguments["reason"]
        for name, arguments in host.calls
        if name == "mark_unhealthy"
    ]
    # A session is given up when it cannot be trusted; one only held back
    # by a limit stays the work's to resume.
    assert unhealthy == ([category] if rotated else [])
    if not rotated and lines:
        record = host.conversation()
        assert (record.provider_session_id, record.healthy) == ("session-1", True)


@pytest.mark.asyncio
async def test_a_turn_that_answered_ends_claude_left_running(
    guest, host, tmp_path, monkeypatch
):
    """Claude Code still running after its result -- waiting for what it
    started -- is ended, and the turn keeps its answer and session, even
    when the host cannot end the turn (it ends it with the command)."""
    monkeypatch.setattr(provider_process, "_PROCESS_EXIT_GRACE_SECONDS", 0.05)

    def unavailable(_: dict) -> None:
        raise Refused("The host is not there.", "unavailable")

    host.on("end_turn", unavailable)
    log = tmp_path / "claude.log"
    _claude(guest, host, log, [_init(), _result("valid response")], linger=True)

    reply = await guest.run("ask")

    assert reply.failure is None and reply.text_output == "valid response"
    assert _ended(_logged(log, "pid"))
    record = host.conversation()
    assert (record.provider_session_id, record.healthy) == ("session-1", True)


@pytest.mark.asyncio
@pytest.mark.parametrize("cut", ["timeout", "stop"])
async def test_a_turn_cut_short_ends_claude_and_keeps_its_session(
    guest, host, tmp_path, monkeypatch, cut
):
    """A turn out of time, or interrupted for the server to stop, ends
    Claude Code, and the session it named is the work's next run's."""
    log = tmp_path / "claude.log"
    _claude(guest, host, log, [_init("unfinished")], linger=True)
    if cut == "timeout":
        monkeypatch.setitem(
            factory._ADAPTERS, "claude", partial(ClaudeStreamJsonAdapter, timeout=0.5)
        )
        reply = await guest.run("ask")
    else:
        # The entry's process is this one: what the request sets is undone.
        monkeypatch.setattr(interruption, "_requested", False)
        handler = signal.getsignal(signal.SIGTERM)
        try:
            run = asyncio.create_task(guest.run("ask", serve=True))
            while _KEY not in host.conversations or (
                host.conversations[_KEY].provider_session_id != "unfinished"
            ):
                assert not run.done(), run.result()
                await asyncio.sleep(0.01)
            os.kill(os.getpid(), signal.SIGTERM)
            reply = await run
        finally:
            signal.signal(signal.SIGTERM, handler)

    assert reply.failure is not None
    if cut == "timeout":
        result = reply.failure.cli_agent_result
        assert result is not None
        assert result["error_category"] == "timeout"
        assert result["error_details"]["timeout_seconds"] == "0.5"
    else:
        assert reply.failure.type == "InterruptedForStop"
    assert _ended(_logged(log, "pid"))
    record = host.conversation()
    assert (record.provider_session_id, record.healthy) == ("unfinished", True)


@pytest.mark.asyncio
@pytest.mark.parametrize("late", [True, False])
async def test_claude_reads_the_instruction_and_returns_the_last_result(
    guest, host, tmp_path, late
):
    log = tmp_path / "claude.log"
    text = 'one\n{"type":"result"}'
    host.instruct(text)
    lines = [_init(), "read_user"]
    if late:
        lines.append(_result("first"))
    _claude(guest, host, log, [*lines, "replay_user", _result("updated")])
    reply = await guest.run("ask")
    assert reply.text_output == "updated"
    assert _logged(log, "instruction") == {
        "type": "user",
        "message": {"role": "user", "content": [{"type": "text", "text": text}]},
    }
    assert host.deliveries() == [("offer", True)]


@pytest.mark.asyncio
async def test_claude_exits_without_replaying_the_instruction(guest, host, tmp_path):
    host.instruct("change")
    _claude(guest, host, tmp_path / "log", [_init(), "read_user", _result()])
    reply = await guest.run("ask")
    assert reply.text_output == "final"
    assert host.deliveries() == [("offer", False)]


@pytest.mark.asyncio
async def test_claude_run_usage_and_latest_input(guest, host, tmp_path):
    # Claude Code 2.1.346 stream-json with a local Messages endpoint.
    model = "claude-sonnet-4-6"

    def assistant(n):
        return {
            "type": "assistant",
            "message": {
                "model": model,
                "content": [{"type": "text", "text": "OK"}],
                "usage": {
                    "input_tokens": n,
                    "cache_read_input_tokens": 56,
                    "cache_creation_input_tokens": 23,
                    "output_tokens": 1,
                },
            },
        }

    _claude(
        guest,
        host,
        tmp_path / "claude.log",
        [
            _init(model=model),
            assistant(12),
            assistant(8),
            _result(
                usage={
                    "input_tokens": 20,
                    "cache_read_input_tokens": 112,
                    "cache_creation_input_tokens": 46,
                    "output_tokens": 2,
                },
                modelUsage={
                    model + "[1m]": {"canonicalModel": model, "contextWindow": 1000000}
                },
            ),
        ],
    )
    await guest.run("resume")
    assert host.summaries()[0].usage == {
        "input_tokens": 20,
        "cached_input_tokens": 112,
        "cache_creation_input_tokens": 46,
        "output_tokens": 2,
        "context_used_tokens": 87,
        "context_size_tokens": 1000000,
    }
    record = host.conversation()
    assert (record.context_used_tokens, record.context_size_tokens) == (87, 1000000)


@pytest.mark.asyncio
@COMPLETION_CASES
async def test_a_turn_goes_on_in_claude_until_its_run_completes(
    guest, host, tmp_path, first, checks, answer
):
    """A turn that ends without its run's completion goes on in the same
    Claude Code, told what continues the run, within the run's attempts."""
    log = tmp_path / "claude.log"
    host.complete_after(*checks)
    lines: list[Any] = [_init(), _result(first)]
    if len(checks) > 1:
        lines += ["read_user", "replay_user", _result("second")]
    _claude(guest, host, log, lines)
    completing(guest, "ask")

    reply = await guest.run("complete")

    sent = [
        entry["instruction"]["message"]["content"][0]["text"]
        for entry in read_log(log)
        if "instruction" in entry
    ]
    assert sent == [continuation()] * (len(checks) - 1)
    assert len(argv(log)) == 1
    assert_completing(reply, answer)


@pytest.mark.asyncio
async def test_a_result_before_claude_reads_the_continuation_does_not_end_it(
    guest, host, tmp_path
):
    """A turn Claude Code ran before it read what continues the run -- one a
    background task's end started -- is not the continued turn."""
    log = tmp_path / "claude.log"
    host.complete_after(False, True)
    _claude(
        guest,
        host,
        log,
        [
            _init(),
            _result("first"),
            _result("notified"),
            "read_user",
            "replay_user",
            _result("second"),
        ],
    )
    completing(guest, "ask")

    reply = await guest.run("complete")

    assert reply.failure is None and reply.result == "second"


def _tool_use(name: str, **arguments: Any) -> dict:
    content = [{"type": "tool_use", "id": "tool-1", "name": name, "input": arguments}]
    return {"type": "assistant", "message": {"content": content}}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("call", "resumed"),
    [
        pytest.param(_tool_use("Agent", prompt="check"), False, id="subagent"),
        pytest.param(
            _tool_use("Bash", command="make", run_in_background=True),
            False,
            id="background-shell",
        ),
        pytest.param(
            _tool_use("Agent", prompt="check", run_in_background=False),
            True,
            id="foreground-subagent",
        ),
    ],
)
async def test_a_session_that_ran_work_in_the_background_is_not_resumed(
    guest, host, tmp_path, call, resumed
):
    """Claude Code can fail to resume a session that ran work in the
    background, even work that ended in the turn: the next run starts anew."""
    log = tmp_path / "claude.log"
    _claude(guest, host, log, [_init(), call, _result()])

    await guest.run("resume")
    await guest.run("resume")

    first, second = argv(log)
    assert "--resume" not in first
    assert ("--resume" in second) is resumed
