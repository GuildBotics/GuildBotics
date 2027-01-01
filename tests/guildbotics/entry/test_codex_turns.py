"""Turns of the Codex App Server, from the command's entry: what the guest
starts ``codex app-server`` with and asks it over JSON-RPC, and how what it
answers ends the command and is recorded at the host."""

from __future__ import annotations

import asyncio
import signal
from collections.abc import Callable
from typing import Any

import pytest

from guildbotics.guest import entry, interruption, jsonrpc
from guildbotics.intelligences.agent_runtime.models import (
    TURN_TIMEOUT_SECONDS,
    ConversationKey,
    ConversationRecord,
)
from guildbotics.intelligences.agent_runtime.wire import CommandRequest
from tests.guildbotics.entry.answers import (
    COMPLETION_CASES,
    assert_completing,
    completing,
    continuation,
)
from tests.guildbotics.entry.fake_tools import argv, read_log, received, rpc_tool

THREAD = "thread-1"
TURN = "turn-1"
KEY = ConversationKey("aiko", "codex", "manual", "run-1")
METHOD_NOT_FOUND = -32601  # JSON-RPC's own error code.
#: The installation's model catalog, as ``model/list`` pages it.
CATALOG = {
    "data": [
        {
            "id": "gpt-known",
            "isDefault": False,
            "supportedReasoningEfforts": [
                {"reasoningEffort": "low", "description": "Fast"},
                {"reasoningEffort": "high", "description": "Thorough"},
            ],
            "defaultReasoningEffort": "high",
        },
        {
            "id": "gpt-default",
            "isDefault": True,
            "supportedReasoningEfforts": [{"reasoningEffort": "low"}],
            "defaultReasoningEffort": "low",
        },
        {"id": "gpt-bare"},
    ],
    "nextCursor": None,
}
#: What Codex logs as it starts: more lines than are kept, the last too long.
STDERR = "".join(f"line {index}\n" for index in range(150)) + "y" * 9000 + "\n"


def note(method: str, **params: Any) -> dict[str, Any]:
    """A notification of the running turn."""
    return {"method": method, "params": {"threadId": THREAD, "turnId": TURN, **params}}


def completed(status: str = "completed", **turn: Any) -> dict[str, Any]:
    return {
        "method": "turn/completed",
        "params": {"threadId": THREAD, "turn": {"id": TURN, "status": status, **turn}},
    }


def delta(text: str) -> dict[str, Any]:
    return note("item/agentMessage/delta", delta=text)


def codex(
    host: Any,
    log: Any,
    turn: list[Any],
    answers: dict[str, Any] | None = None,
    **kwargs: Any,
) -> None:
    """Install a Codex App Server that starts ``THREAD``, runs ``TURN`` and
    sends ``turn`` once it has started it."""
    host.tool(
        "codex",
        rpc_tool(
            log,
            {
                "model/list": {"result": CATALOG},
                "thread/start": {"result": {"thread": {"id": THREAD}}},
                "thread/resume": {"result": {"thread": {"id": THREAD}}},
                "turn/start": {"result": {"turn": {"id": TURN}}},
                **(answers or {}),
            },
            {"turn/start": turn},
            **kwargs,
        ),
    )


def requests(log: Any) -> list[tuple[str, Any]]:
    """The methods and params of what the guest sent, in order."""
    return [
        (entry["received"]["method"], entry["received"].get("params"))
        for entry in read_log(log)
        if "method" in entry.get("received", {})
    ]


def answers_to(log: Any) -> dict[Any, dict[str, Any]]:
    """What the guest answered the requests Codex sent it, by their id."""
    return {
        entry["received"]["id"]: entry["received"]
        for entry in read_log(log)
        if "received" in entry and "method" not in entry["received"]
    }


def save(host: Any, **fields: Any) -> None:
    """The conversation the host holds for the command's work."""
    host.conversations[KEY] = ConversationRecord(key=KEY, **fields)


@pytest.mark.asyncio
async def test_a_turn_runs_on_a_fresh_thread_and_decodes_what_codex_streams(
    guest, host, tmp_path
):
    log = tmp_path / "codex.log"
    home = host.home.as_posix()
    begin_turn = host._begin_turn
    # The environment's mounts, as the host lists them for the turn: a
    # read-only one, the working directory, the home, and Codex's own
    # persisted state in it.
    host.on(
        "begin_turn",
        lambda arguments: {
            **begin_turn(arguments),
            "mounts": {
                "/data/notes": True,
                arguments["cwd"]: False,
                home: False,
                f"{home}/.codex/sessions": False,
            },
        },
    )
    big = "x" * 100_000  # Longer than asyncio's default line limit.
    codex(
        host,
        log,
        [
            {"id": 900, "method": "item/commandExecution/requestApproval"},
            {"id": 901, "method": "execCommandApproval", "params": {}},
            {"id": 902, "method": "item/permissions/requestApproval"},
            {"id": 903, "method": "item/tool/requestUserInput", "params": {}},
            # What does not belong to the turn, or to anything asked.
            [1],
            {"id": 77, "result": {}},
            {"id": "x", "result": {}},
            {
                "method": "item/agentMessage/delta",
                "params": {"threadId": "thread-0", "turnId": TURN, "delta": "no"},
            },
            note("item/agentMessage/delta", turnId="turn-0", delta="no"),
            {"method": "account/updated", "params": {}},
            note("turn/started", turn={"id": TURN}),
            note("item/started", item={"id": "r", "type": "reasoning"}),
            note("item/completed", item={"id": "r", "type": "reasoning"}),
            note("item/started", item={"id": "u", "type": "userMessage"}),
            note(
                "item/completed",
                item={
                    "id": "u",
                    "type": "userMessage",
                    "content": [{"type": "text", "text": "injected"}],
                },
            ),
            note(
                "item/started",
                item={"id": "c", "type": "commandExecution", "command": "uv run"},
            ),
            note(
                "item/completed",
                item={
                    "id": "c",
                    "type": "commandExecution",
                    "command": ["uv", "run"],
                    "aggregatedOutput": big,
                    "status": "failed",
                },
            ),
            note(
                "item/completed",
                item={
                    "id": "f",
                    "type": "fileChange",
                    "changes": [
                        {"path": "a.py"},
                        "junk",
                        {"path": "a.py"},
                        {"path": "b.py"},
                    ],
                },
            ),
            note(
                "item/completed",
                item={"id": "i", "type": "imageView", "path": "/tmp/shot.png"},
            ),
            note(
                "item/completed",
                item={"id": "m", "type": "mcpToolCall", "content": [{"type": "image"}]},
            ),
            note("error", willRetry=True, error={"message": "reconnecting"}),
            delta("hello "),
            delta("world"),
            note(
                "item/completed", item={"id": "a", "type": "agentMessage", "text": "hi"}
            ),
            note(
                "thread/tokenUsage/updated",
                tokenUsage={
                    "last": {
                        "inputTokens": 3,
                        "cachedInputTokens": 1,
                        "cacheWriteInputTokens": 1,
                        "outputTokens": 2,
                        "totalTokens": 6,
                    },
                    "modelContextWindow": 200000,
                },
            ),
            note(
                "thread/tokenUsage/updated",
                tokenUsage={
                    "last": {
                        "inputTokens": 1000,
                        "cachedInputTokens": 100,
                        "cacheWriteInputTokens": 50,
                        "outputTokens": 10,
                        "reasoningOutputTokens": "n/a",
                        "totalTokens": 1010,
                    },
                    "modelContextWindow": 200000,
                },
            ),
            note("turn/plan/updated"),
            completed(),
        ],
        {"initialize": {"result": {}, "stderr": STDERR}},
    )
    guest.ai_cli("agent", "codex")
    guest.command("hello", "---\nbrain: agent\n---\nSay hello\n", suffix=".md")

    reply = await guest.run("hello")

    assert reply.failure is None
    assert reply.text_output == "hello world"
    cwd = guest.workspace.as_posix()
    gateway = "http://gateway.test/backend-api"
    member = "mcp_servers.guildbotics_member"
    assert argv(log) == [
        [
            "app-server",
            *("-c", f'{member}.url="http://127.0.0.1:1/mcp"'),
            *("-c", f"{member}.tool_timeout_sec=610"),
            *("-c", f'{member}.bearer_token_env_var="GUILDBOTICS_MEMBER_BROKER_TOKEN"'),
            *("-c", f"{member}.required=true"),
            *("-c", f'{member}.enabled_tools=["guildbotics_member"]'),
            *("-c", f'{member}.tools.guildbotics_member.approval_mode="approve"'),
            *("-c", f'chatgpt_base_url="{gateway}/"'),
            *("-c", 'model_provider="guildbotics"'),
            *(
                "-c",
                'model_providers.guildbotics={"name" = "OpenAI", "base_url" = '
                f'"{gateway}/codex", "wire_api" = "responses", '
                '"requires_openai_auth" = true}',
            ),
            # Codex's commands may do what the environment allows, except
            # read Codex's own state, even under a writable mount above it.
            *("-c", 'default_permissions="guildbotics"'),
            *(
                "-c",
                'permissions.guildbotics.filesystem={"/" = "write", '
                f'"/data/notes" = "read", "{cwd}" = "write", "{home}" = "write", '
                f'"{home}/.codex" = "deny"}}',
            ),
            *("-c", "permissions.guildbotics.network.enabled=true"),
        ]
    ]
    sent = requests(log)
    assert [method for method, _ in sent] == [
        "initialize",
        "initialized",
        "account/read",
        "account/rateLimits/read",
        "thread/start",
        "model/list",
        "turn/start",
    ]
    params = dict(sent)
    assert params["initialize"]["clientInfo"]["name"]
    assert params["account/read"] == {"refreshToken": False}
    assert params["thread/start"] == {"cwd": cwd, "approvalPolicy": "never"}
    (text,) = params["turn/start"].pop("input")
    # Nothing was imposed, so the thread keeps its own model and effort.
    assert params["turn/start"] == {
        "threadId": THREAD,
        "cwd": cwd,
        "approvalPolicy": "never",
    }
    assert text["type"] == "text"
    assert "`turn-grant-1`" in text["text"]
    assert text["text"].endswith("Say hello")
    # The Codex dialect carries no JSON-RPC version, and no request id twice.
    entries = [entry["received"] for entry in read_log(log) if "received" in entry]
    assert not any("jsonrpc" in entry for entry in entries)
    ids = [entry["id"] for entry in entries if "method" in entry and "id" in entry]
    assert len(ids) == len(set(ids))
    # Codex's approvals are declined, and what the guest cannot do refused.
    answered = answers_to(log)
    assert answered[900]["result"] == {"decision": "decline"}
    assert answered[901]["result"] == {"decision": "denied"}
    assert answered[902]["error"]["code"] == METHOD_NOT_FOUND
    assert answered[903]["error"]["code"] == METHOD_NOT_FOUND
    # What Codex said of the turn, as the host records it: the reasoning and
    # user-message shells carry nothing, and the rest is not the turn's.
    events = host.events()[2:]
    assert [event.name for event in host.events()[:2]] == ["started", "started"]
    assert [
        (event.kind.value, event.name, event.message, event.command, event.path)
        for event in events
    ] == [
        ("approval", "policy", "", "", ""),
        ("approval", "decision", "", "", ""),
        ("approval", "decision", "", "", ""),
        ("approval", "decision", "", "", ""),
        ("turn", "started", "", "", ""),
        ("tool", "completed", "injected", "", ""),
        ("command", "started", "", "uv run", ""),
        ("command", "completed", big, "uv run", ""),
        ("file_change", "completed", "", "", "a.py"),
        ("tool", "completed", "", "", "/tmp/shot.png"),
        ("tool", "completed", "", "", ""),
        ("failed", "provider", "reconnecting", "", ""),
        ("assistant", "delta", "hello ", "", ""),
        ("assistant", "delta", "world", "", ""),
        ("assistant", "completed", "hi", "", ""),
        ("usage", "updated", "", "", ""),
        ("usage", "updated", "", "", ""),
        ("turn", "plan/updated", "", "", ""),
        ("turn", "completed", "", "", ""),
    ]
    assert [event.approval for event in events[:4]] == ["never", *["decline"] * 3]
    assert [event.details["unsupported"] for event in events[1:4]] == [
        False,
        False,
        True,
    ]
    assert events[0].details["adapter_settings"]["default_permissions"]
    assert events[7].details["status"] == "failed"
    assert events[8].details["paths"] == ["a.py", "b.py"]
    assert events[11].details == {"code": None, "will_retry": True}
    assert events[15].details == {"model_context_window": 200000}
    summary = host.summaries()[-1]
    assert (summary.model, summary.effort) == ("gpt-default", "low")
    assert summary.usage == {
        "input_tokens": 851,
        "cached_input_tokens": 101,
        "cache_creation_input_tokens": 51,
        "output_tokens": 12,
        "total_tokens": 1016,
        "context_used_tokens": 1000,
        "context_size_tokens": 200000,
    }
    record = host.conversation()
    assert (record.context_used_tokens, record.context_size_tokens) == (1000, 200000)
    assert record.healthy
    assert (record.provider_session_id, record.provider_turn_id) == (THREAD, TURN)
    assert (record.effective_model, record.effective_effort) == ("gpt-default", "low")
    # What Codex logged while it ran goes to the host with the response: its
    # last 100 lines, each cut at 8 KiB.
    assert host.io("cli_agent.response")[-1]["stderr"] == "\n".join(
        [*(f"line {index}" for index in range(51, 150)), "y" * 8192]
    )


#: A command whose turn resumes the work's conversation when it can.
RESUMING = """
async def main(context):
    return await context.invoke(
        "hello", agent_execution_context={"resume_policy": "auto"}
    )
"""


def resuming(guest: Any, effort: str = "") -> None:
    front = f"effort: {effort}\n" if effort else ""
    guest.command("hello", f"---\nbrain: agent\n{front}---\nSay hello\n", suffix=".md")
    guest.command("resume", RESUMING)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("definition", "effort", "conversation", "answers", "sent", "effective"),
    [
        pytest.param(
            {"effort": {"high": {"model": "gpt-known", "effort": "high"}}},
            "high",
            {},
            {},
            {"model": "gpt-known", "effort": "high"},
            ("gpt-known", "high"),
            id="the level's settings",
        ),
        pytest.param(
            # An unmapped level imposes nothing; its label is no setting.
            {"effort": {"low": {"effort": "low"}}},
            "high",
            {},
            {},
            {},
            ("gpt-default", "low"),
            id="an unmapped level",
        ),
        pytest.param(
            {"parameters": {"model": "gpt-known", "effort": "extra-high"}},
            "",
            {},
            {},
            {"model": "gpt-known"},
            ("gpt-known", "high"),
            id="an effort the model does not support",
        ),
        pytest.param(
            {"parameters": {"model": "gpt-unavailable", "effort": "low"}},
            "",
            {},
            {},
            {"effort": "low"},
            ("gpt-default", "low"),
            id="a model the installation does not offer",
        ),
        pytest.param(
            # With no model named, the turn runs on the default model.
            {"parameters": {"effort": "high"}},
            "",
            {},
            {},
            {},
            ("gpt-default", "low"),
            id="an effort the default model does not support",
        ),
        pytest.param(
            {"parameters": {"effort": "low", "temperature": 0.9}},
            "",
            {},
            {},
            {"effort": "low"},
            ("gpt-default", "low"),
            id="a setting Codex does not take",
        ),
        pytest.param(
            {"parameters": {"model": "gpt-bare", "effort": "high"}},
            "",
            {},
            {},
            {"model": "gpt-bare", "effort": "high"},
            ("gpt-bare", "high"),
            id="a model that lists no efforts",
        ),
        pytest.param(
            {"parameters": {"model": "gpt-x", "effort": "max"}},
            "",
            {},
            {
                "model/list": {"error": {"code": -32601, "message": "unknown"}},
                "account/rateLimits/read": {"error": {"code": -32601}},
            },
            {"model": "gpt-x", "effort": "max"},
            ("gpt-x", "max"),
            id="an installation without a catalog",
        ),
        pytest.param(
            {"parameters": {"effort": "max"}},
            "",
            {},
            {"model/list": {"result": {"data": None}}},
            {"effort": "max"},
            ("", "max"),
            id="a catalog without entries",
        ),
        pytest.param(
            {},
            "",
            {"effective_model": "gpt-earlier", "effective_effort": "high"},
            {},
            {},
            ("gpt-earlier", "high"),
            id="a resumed thread keeps what its last turn imposed",
        ),
        pytest.param(
            {"parameters": {"model": "gpt-known"}},
            "",
            {"effective_effort": "low"},
            {},
            {"model": "gpt-known"},
            ("gpt-known", "low"),
            id="a resumed thread's effort beats the model's default",
        ),
    ],
)
async def test_the_turn_runs_with_the_settings_the_installed_codex_takes(
    guest, host, tmp_path, definition, effort, conversation, answers, sent, effective
):
    log = tmp_path / "codex.log"
    codex(host, log, [delta("done"), completed()], answers)
    if conversation:
        save(host, provider_session_id=THREAD, **conversation)
    guest.ai_cli("agent", "codex", **definition)
    resuming(guest, effort)

    reply = await guest.run("resume")

    assert reply.failure is None and reply.text_output == "done"
    (params,) = received(log, "turn/start")
    assert {key: params[key] for key in ("model", "effort") if key in params} == sent
    assert "temperature" not in params
    summary = host.summaries()[-1]
    assert (summary.model, summary.effort) == effective
    record = host.conversation()
    assert (record.effective_model, record.effective_effort) == effective
    if conversation:
        # A thread started before the gateway resumes on it all the same.
        assert received(log, "thread/resume") == [
            {"threadId": THREAD, "modelProvider": "guildbotics"}
        ]
        assert received(log, "thread/start") == []


def limits(five_hour: int, weekly: int, **fields) -> dict:
    """An account whose 5-hour window resets before its weekly one."""
    return {
        "result": {
            "rateLimits": {
                "primary": {"usedPercent": five_hour, "resetsAt": 2_000_000_000},
                "secondary": {"usedPercent": weekly, "resetsAt": 2_000_500_000},
                **fields,
            }
        }
    }


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("answers", "turn", "category", "rotated", "details"),
    [
        pytest.param(
            {"initialize": {"error": {"code": -32601, "message": "unknown"}}},
            [],
            "unsupported_version",
            False,
            {"provider_code": "-32601"},
            id="an app server too old",
        ),
        pytest.param(
            {"account/read": {"error": {"code": 1, "data": {"type": "unauthorized"}}}},
            [],
            "authentication",
            False,
            {"provider_type": "unauthorized"},
            id="a login Codex refuses",
        ),
        pytest.param(
            {"account/read": {"result": {"requiresOpenaiAuth": True, "account": None}}},
            [],
            "authentication",
            False,
            {},
            id="no login",
        ),
        pytest.param(
            {"account/rateLimits/read": limits(40, 100)},
            [],
            "rate_limited",
            False,
            {"retry_after_at": "2033-05-23T22:26:40+00:00"},
            id="only the weekly limit reached",
        ),
        pytest.param(
            {"account/rateLimits/read": limits(100, 100)},
            [],
            "rate_limited",
            False,
            {"retry_after_at": "2033-05-23T22:26:40+00:00"},
            id="both limits reached",
        ),
        pytest.param(
            {"thread/start": {"result": {"thread": {}}}},
            [],
            "protocol",
            True,
            {},
            id="no thread",
        ),
        pytest.param(
            {
                "turn/start": {
                    "error": {
                        "code": 429,
                        "data": {"category": "rate_limited", "retryAfterSeconds": 12},
                    }
                }
            },
            [],
            "rate_limited",
            False,
            {"provider_code": "429", "retry_after_seconds": "12"},
            id="a turn refused for the rate limit",
        ),
        pytest.param(
            {"turn/start": {"error": {"code": 500, "message": "boom"}}},
            [],
            "protocol",
            True,
            {"provider_code": "500"},
            id="a turn refused",
        ),
        pytest.param(
            {},
            [
                note(
                    "error",
                    willRetry=False,
                    error={"message": "expired", "codexErrorInfo": "unauthorized"},
                )
            ],
            "authentication",
            True,
            {"provider_code": "unauthorized"},
            id="a login lost during the turn",
        ),
        pytest.param(
            # What the account says of the limit, not the turn, is the reason.
            {
                "account/rateLimits/read": [
                    {"result": {}},
                    limits(
                        40,
                        60,
                        rateLimitReachedType="workspace_member_credits_depleted",
                    ),
                ]
            },
            [note("error", error={"codexErrorInfo": "usageLimitExceeded"})],
            "rate_limited",
            False,
            {"retry_after_at": None},
            id="credits depleted during the turn",
        ),
        pytest.param(
            {},
            [note("error", error={"codexErrorInfo": "rateLimited"})],
            "rate_limited",
            True,
            {"provider_code": "rateLimited"},
            id="a rate limit the account does not show",
        ),
        pytest.param(
            {},
            [note("error")],
            "process",
            True,
            {},
            id="a provider error without its reason",
        ),
        pytest.param(
            {},
            [completed("failed", error={"message": "boom", "codexErrorInfo": {}})],
            "process",
            True,
            {},
            id="a turn that failed",
        ),
        pytest.param(
            {},
            [completed("interrupted")],
            "cancelled",
            True,
            {},
            id="a turn Codex interrupted",
        ),
        pytest.param(
            {}, [completed("failed")], "process", True, {}, id="a turn's bare status"
        ),
        pytest.param(
            {}, [completed()], "protocol", True, {}, id="a turn without an answer"
        ),
        pytest.param(
            {},
            [{"raw": "not-json\n"}],
            "protocol",
            True,
            {},
            id="output that is not JSON",
        ),
        pytest.param(
            {"thread/start": {"exit": 3}},
            [],
            "process",
            True,
            {},
            id="an app server ending while asked",
        ),
        pytest.param(
            {}, [delta("half"), "exit"], "process", True, {}, id="an app server ending"
        ),
    ],
)
async def test_a_turn_codex_cannot_finish_fails_the_command(
    guest, host, tmp_path, answers, turn, category, rotated, details
):
    log = tmp_path / "codex.log"
    codex(host, log, turn, answers)
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await guest.run("resume")

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result is not None
    assert result["error_category"] == category
    reported = result["error_details"]
    assert {name: reported.get(name) for name in details} == details
    record = host.conversation()
    assert record.healthy is not rotated
    assert record.rotation_reason == (category if rotated else "")
    assert [entry.failed for entry in host.credentials()] == (
        [True] if category == "authentication" else []
    )


@pytest.mark.asyncio
async def test_a_thread_codex_cannot_resume_rotates_the_conversation(
    guest, host, tmp_path
):
    log = tmp_path / "codex.log"
    codex(host, log, [], {"thread/resume": {"error": {"code": 1, "message": "gone"}}})
    save(host, provider_session_id="thread-0")
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await guest.run("resume")

    assert reply.failure is not None
    assert reply.failure.cli_agent_result["error_category"] == "session_unavailable"
    assert received(log, "thread/resume")[0]["threadId"] == "thread-0"
    record = host.conversation()
    assert (record.healthy, record.rotation_reason) == (False, "session_unavailable")


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "compaction",
    [
        note("thread/compacted"),
        note("item/completed", item={"id": "k", "type": "contextCompaction"}),
    ],
)
async def test_a_compacted_thread_is_rotated_after_its_turn(
    guest, host, tmp_path, compaction
):
    log = tmp_path / "codex.log"
    codex(host, log, [compaction, delta("done"), completed()])
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await guest.run("resume")

    assert reply.failure is None and reply.text_output == "done"
    assert "context_compaction" in [event.name for event in host.events()]
    record = host.conversation()
    assert (record.healthy, record.rotation_reason) == (False, "context_compaction")


@pytest.mark.asyncio
async def test_an_answer_without_deltas_is_the_completed_message(guest, host, tmp_path):
    log = tmp_path / "codex.log"
    codex(
        host,
        log,
        [
            note(
                "item/completed",
                item={"id": "a", "type": "agentMessage", "text": " hi "},
            ),
            completed(),
        ],
    )
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await guest.run("resume")

    assert reply.failure is None and reply.text_output == "hi"


@pytest.mark.asyncio
async def test_a_codex_that_is_not_installed_fails_the_command(guest, host):
    host.turn_env["PATH"] = str(host.bin)  # Where no codex is.
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await guest.run("resume")

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result["error_category"] == "process"
    assert "Could not start Codex App Server" in result["stderr"]
    assert host.conversation().healthy
    # The turn the host began for it is over.
    assert host.names().count("begin_turn") == host.names().count("end_turn") == 1


#: A Codex that stops reading its input once it has answered ``initialize``,
#: and does not exit when its input closes.
DEAF = r"""
import json, os, sys, time
request = json.loads(sys.stdin.readline())
os.close(0)
sys.stdout.write(json.dumps({"id": request["id"], "result": {}}) + "\n")
sys.stdout.flush()
time.sleep(60)
"""


@pytest.mark.asyncio
async def test_a_codex_that_stops_reading_is_ended(guest, host, monkeypatch):
    # The grace an app server has to exit once its input closes, shortened.
    monkeypatch.setattr(jsonrpc, "_EXIT_GRACE_SECONDS", 0.1)
    host.tool("codex", DEAF)
    guest.ai_cli("agent", "codex")
    resuming(guest)

    reply = await asyncio.wait_for(guest.run("resume"), timeout=30)

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result["error_category"] == "process"
    assert "connection closed" in result["stderr"]
    assert host.conversation().rotation_reason == "process"


async def until(condition: Callable[[], Any]) -> None:
    """Wait until ``condition`` holds; the bound only guards a deadlock."""
    async with asyncio.timeout(30):
        while not condition():
            await asyncio.sleep(0.01)


def running(host: Any) -> bool:
    """Whether the guest runs the turn: it has checkpointed it at the host,
    which it does once Codex has said something of the turn it started."""
    record = host.conversations.get(KEY)
    return record is not None and record.provider_turn_id == TURN


@pytest.fixture
def turn_deadline(monkeypatch) -> list[asyncio.Timeout]:
    """The turns' deadlines, which the test makes pass: each is the turn's
    whole budget and never passes on its own."""
    native = asyncio.timeout
    deadlines: list[asyncio.Timeout] = []

    def timeout(delay: float | None) -> asyncio.Timeout:
        if delay != TURN_TIMEOUT_SECONDS:
            return native(delay)
        deadlines.append(native(None))
        return deadlines[-1]

    monkeypatch.setattr(asyncio, "timeout", timeout)
    return deadlines


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("silent", "interrupts"),
    [
        pytest.param("initialize", [], id="while starting"),
        pytest.param(
            "",
            [{"threadId": THREAD, "turnId": TURN}],
            id="while running its turn",
        ),
    ],
)
async def test_a_turn_out_of_time_is_interrupted_and_keeps_its_thread(
    guest, host, tmp_path, turn_deadline, silent, interrupts
):
    log = tmp_path / "codex.log"
    # The turn never ends, and Codex refuses to interrupt it.
    codex(
        host,
        log,
        [delta("half")],
        {
            "turn/interrupt": {"error": {"code": 1, "message": "no"}},
            **({silent: {"silent": True}} if silent else {}),
        },
    )
    guest.ai_cli("agent", "codex")
    resuming(guest)
    run = asyncio.create_task(guest.run("resume"))
    await until(lambda: received(log, silent) if silent else running(host))
    # One deadline bounds the whole turn, its start included.
    (deadline,) = turn_deadline
    deadline.reschedule(asyncio.get_running_loop().time())

    reply = await run

    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result["error_category"] == "timeout"
    assert result["error_details"]["timeout_seconds"] == str(TURN_TIMEOUT_SECONDS)
    assert received(log, "turn/interrupt") == interrupts
    record = host.conversation()
    assert record.healthy
    assert record.provider_session_id == ("" if silent else THREAD)


@pytest.mark.asyncio
async def test_a_turn_interrupted_for_the_server_to_stop_keeps_its_thread(
    guest, host, tmp_path, monkeypatch
):
    monkeypatch.setattr(interruption, "_requested", False)
    log = tmp_path / "codex.log"
    codex(host, log, [delta("half")])
    guest.ai_cli("agent", "codex")
    resuming(guest)
    facts = guest.facts()
    request = CommandRequest(
        path=guest.commands["resume"],
        name="resume",
        args=[],
        cwd=guest.workspace.as_posix(),
    )
    previous = signal.getsignal(signal.SIGTERM)
    try:
        serving = asyncio.create_task(entry.serve(request, facts, guest.boot(facts)))
        await until(lambda: running(host))
        # The host asks the entry to stop, as SIGTERM delivers it.
        signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
        reply = await serving
    finally:
        signal.signal(signal.SIGTERM, previous)

    assert reply.failure is not None and reply.failure.type == "InterruptedForStop"
    assert received(log, "turn/interrupt") == [{"threadId": THREAD, "turnId": TURN}]
    record = host.conversation()
    assert (record.healthy, record.provider_session_id) == (True, THREAD)
    assert "interrupted" in [event.name for event in host.events()]


@pytest.mark.asyncio
@pytest.mark.parametrize("accepted", [True, False])
async def test_codex_steers_the_active_turn(guest, host, tmp_path, accepted):
    log = tmp_path / "codex.log"
    host.instruct("change")
    answer = (
        {"result": {"turnId": TURN}}
        if accepted
        else {"error": {"code": -32600, "message": "no active turn to steer"}}
    )
    host.tool(
        "codex",
        rpc_tool(
            log,
            {
                "model/list": {"result": CATALOG},
                "thread/start": {"result": {"thread": {"id": THREAD}}},
                "turn/start": {"result": {"turn": {"id": TURN}}},
                "turn/steer": answer,
            },
            {"turn/steer": [delta("done"), completed()]},
        ),
    )
    guest.ai_cli("agent", "codex")
    guest.command("hello", "---\nbrain: agent\n---\nSay hello\n", suffix=".md")
    reply = await guest.run("hello")
    assert reply.text_output == "done"
    assert (
        "turn/steer",
        {
            "threadId": THREAD,
            "expectedTurnId": TURN,
            "input": [{"type": "text", "text": "change"}],
        },
    ) in requests(log)
    assert host.deliveries() == [("offer", accepted)]


@pytest.mark.asyncio
@COMPLETION_CASES
async def test_a_turn_goes_on_in_codex_until_its_run_completes(
    guest, host, tmp_path, turn_deadline, first, checks, answer
):
    """A turn that ends without its run's completion goes on in the same
    Codex thread with a turn of what continues the run, within the run's
    attempts, each with the whole deadline: a turn that has completed cannot
    be steered."""
    log = tmp_path / "codex.log"
    host.complete_after(*checks)
    codex(host, log, [[delta(first), completed()], [delta("second"), completed()]])
    guest.ai_cli("agent", "codex")
    guest.command("hello", "---\nbrain: agent\n---\nSay hello\n", suffix=".md")
    completing(guest, "hello")

    reply = await guest.run("complete")

    sent = [params for method, params in requests(log) if method == "turn/start"]
    assert [params["input"][0]["text"] for params in sent[1:]] == [continuation()] * (
        len(checks) - 1
    )
    assert {params["threadId"] for params in sent} == {THREAD}
    assert len(argv(log)) == 1
    (deadline,) = turn_deadline
    # The test's deadline never passes until a continued turn sets it anew.
    assert (deadline.when() is not None) == (len(checks) > 1)
    assert_completing(reply, answer)
