"""Turns of Grok Build, the AI CLI tool that speaks the Agent Client Protocol
(``grok agent stdio``), run from the command's entry: what Grok is started
with and sent, and what the command replies and has the host record of what
Grok answers."""

from __future__ import annotations

import asyncio
import copy
import json
import logging
from typing import Any

import pytest

from guildbotics.guest.jsonrpc import METHOD_NOT_FOUND
from guildbotics.intelligences.agent_runtime.models import (
    AgentEventKind,
    ConversationKey,
    ConversationRecord,
)
from guildbotics.intelligences.agent_runtime.wire import CLIENT_INFO
from tests.guildbotics.entry.answers import (
    COMPLETION_CASES,
    assert_completing,
    completing,
    continuation,
)
from tests.guildbotics.entry.fake_tools import argv, read_log, received, rpc_tool

SESSION = "019fad69-10a7-7931-81a0-1639a139c964"
KEY = ConversationKey("aiko", "grok", "manual", "run-1")
#: The login a turn is lent, as Grok Build offers it when the environment
#: names an external auth provider command.
LENT_LOGIN = {"id": "grok.com", "name": "Grok", "_meta": {"external_provider": True}}
#: What Grok Build answers ``initialize`` with.
INITIALIZE: dict[str, Any] = {
    "protocolVersion": 1,
    "agentCapabilities": {
        "loadSession": True,
        "mcpCapabilities": {"http": True, "sse": True},
        "sessionCapabilities": {},
    },
    "authMethods": [
        {"id": "cached_token", "name": "cached_token"},
        LENT_LOGIN,
    ],
    "_meta": {"agentVersion": "1.0.44", "modelState": {"currentModelId": "grok-4"}},
}
#: The command's turn: the conversation of its work is resumed when there is
#: one, as the workflows ask.
TURN = (
    "async def main(context):\n"
    "    return await context.invoke(\n"
    "        'ask', agent_execution_context={'resume_policy': 'auto'}\n"
    "    )\n"
)


def initialize(**changes: Any) -> dict[str, Any]:
    """Grok's ``initialize`` answer with ``changes`` to its capabilities
    (``None`` drops one) or, for the other keys, to the answer."""
    answer = copy.deepcopy(INITIALIZE)
    capabilities = answer["agentCapabilities"]
    for key, value in changes.items():
        target = capabilities if key in capabilities else answer
        if value is None:
            target.pop(key)
        else:
            target[key] = value
    return {"result": answer}


def notification(method: str, params: dict[str, Any]) -> dict[str, Any]:
    return {"jsonrpc": "2.0", "method": method, "params": params}


def update(name: str, /, *, session: str = SESSION, **fields: Any) -> dict[str, Any]:
    """A standard ``session/update`` named ``name``."""
    return notification(
        "session/update",
        {"sessionId": session, "update": {"sessionUpdate": name, **fields}},
    )


def xai(
    name: str, channel: str = "_x.ai/session_notification", /, **fields: Any
) -> dict[str, Any]:
    """A session update on one of xAI's private channels."""
    return notification(
        channel, {"sessionId": SESSION, "update": {"sessionUpdate": name, **fields}}
    )


def chunk(text: str, message_id: str = "") -> dict[str, Any]:
    fields: dict[str, Any] = {"content": {"type": "text", "text": text}}
    if message_id:
        fields["messageId"] = message_id
    return update("agent_message_chunk", **fields)


def config(**values: str) -> list[dict[str, str]]:
    return [{"id": key, "currentValue": value} for key, value in values.items()]


def grok(
    log,
    *updates: Any,
    stop: str = "end_turn",
    error: dict[str, Any] | None = None,
    together: bool = False,
    answers: dict[str, Any] | None = None,
    after: dict[str, Any] | None = None,
) -> str:
    """Grok Build: it answers the handshake and opens the session, then sends
    ``updates`` during the prompt and ends it with ``stop``, or fails it with
    ``error`` -- in one write with them when ``together``."""
    end = {"reply_to": "session/prompt"} | (
        {"error": error} if error else {"result": {"stopReason": stop}}
    )
    return rpc_tool(
        log,
        {
            "initialize": initialize(),
            "session/new": {
                "result": {
                    "sessionId": SESSION,
                    "configOptions": config(model="grok-4", reasoning_effort="high"),
                }
            },
            "session/prompt": {"silent": True},
            **(answers or {}),
        },
        {
            "session/prompt": (
                [{"together": [*updates, end]}] if together else [*updates, end]
            ),
            **(after or {}),
        },
    )


async def run_turn(guest, host, tool: str, *, level: str = "", **definition: Any):
    """Run the command's turn of Grok, played by ``tool``."""
    host.tool("grok", tool)
    guest.ai_cli("agent", "grok", **definition)
    frontmatter = f"brain: agent\neffort: {level}\n" if level else "brain: agent\n"
    guest.command("ask", f"---\n{frontmatter}---\nDo the work\n", suffix=".md")
    guest.command("turn", TURN)
    return await guest.run("turn")


def events(host) -> list[tuple[str, str]]:
    return [(event.kind.value, event.name) for event in host.events()]


def named(host, name: str) -> list[Any]:
    return [event for event in host.events() if event.name == name]


def failure(reply) -> tuple[str, dict[str, str]]:
    """The category and details of the turn's failure, as the command
    replies it."""
    assert reply.failure is not None
    result = reply.failure.cli_agent_result
    assert result is not None, reply.failure
    return result["error_category"], result["error_details"]


def seed_conversation(host, **fields: Any) -> None:
    """The host holds a conversation of the work, with Grok's session."""
    host.conversations[KEY] = ConversationRecord(
        key=KEY, provider_session_id=SESSION, provider="grok", **fields
    )


# --- a turn ------------------------------------------------------------------


@pytest.mark.asyncio
async def test_a_turn_starts_a_session_and_replies_with_the_whole_answer(
    guest, host, tmp_path
) -> None:
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            update(
                "agent_thought_chunk",
                content={"type": "text", "text": "The user wants it."},
            ),
            # Chunks join per message, in the order the messages began.
            chunk("A1 ", "a"),
            chunk("B1 ", "b"),
            chunk("A2 ", "a"),
            chunk("B2", "b"),
            chunk(""),
            # What arrives with the prompt's answer is still the turn's.
            together=True,
        ),
    )

    assert reply.failure is None
    assert reply.text_output == "A1 A2 B1 B2"
    # A headless turn: no update while it runs, the environment is the
    # sandbox, and only the agent parser passes approvals to the session.
    assert argv(log) == [
        ["--no-auto-update", "--sandbox", "off", "agent", "--always-approve", "stdio"]
    ]
    methods = [
        entry["received"].get("method")
        for entry in read_log(log)
        if "received" in entry
    ]
    assert methods == ["initialize", "authenticate", "session/new", "session/prompt"]
    # Only the capabilities GuildBotics implements are declared.
    assert received(log, "initialize") == [
        {"protocolVersion": 1, "clientCapabilities": {}, "clientInfo": CLIENT_INFO}
    ]
    # The login the turn is lent, not a saved one of the tool's own.
    assert received(log, "authenticate") == [{"methodId": "grok.com"}]
    # The member broker the host bound to the turn, with Grok's own timeout
    # for its tools.
    (session,) = received(log, "session/new")
    assert session == {
        "cwd": str(guest.workspace),
        "mcpServers": [
            {
                "type": "http",
                "name": "guildbotics_member",
                "url": "http://127.0.0.1:1/mcp",
                "headers": [{"name": "Authorization", "value": "Bearer member-token"}],
            }
        ],
        "_meta": {"mcpConfig": {"guildbotics_member": {"toolTimeoutMs": 610_000}}},
    }
    (prompt,) = received(log, "session/prompt")
    assert prompt["sessionId"] == SESSION
    assert "`turn-grant-1`" in prompt["prompt"][0]["text"]
    assert prompt["prompt"][0]["text"].endswith("Do the work")
    assert events(host) == [
        ("turn", "started"),
        ("process", "started"),
        ("approval", "policy"),
        ("turn", "session_ready"),
        ("assistant", "thinking"),
        *[("assistant", "delta")] * 5,
        ("assistant", "completed"),
    ]
    (started,) = [e for e in host.events() if e.kind is AgentEventKind.PROCESS]
    assert started.details == {
        "agent_version": "1.0.44",
        "protocol_version": 1,
        "load_session": True,
        "resume_session": False,
        "auth_method": "grok.com",
    }
    assert named(host, "policy")[0].details == {"sandbox": "off"}
    # The reasoning is in the transcript, never in the reply.
    assert named(host, "thinking")[0].message == "The user wants it."
    assert named(host, "completed")[0].message == "A1 A2 B1 B2"
    conversation = host.conversation()
    assert conversation.provider_session_id == SESSION
    assert conversation.healthy
    # Grok reports the session's settings when it opens it.
    (summary,) = host.summaries()
    assert (summary.model, summary.effort) == ("grok-4", "high")
    assert [c.failed for c in host.credentials()] == [False]


@pytest.mark.asyncio
async def test_what_grok_does_in_a_turn_is_recorded_as_events(
    guest, host, tmp_path
) -> None:
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            update(
                "tool_call",
                toolCallId="run",
                title="run tests",
                kind="execute",
                status="in_progress",
                rawInput={"command": ["pytest", "-q"]},
            ),
            update(
                "tool_call",
                toolCallId="edit",
                title="edit file",
                kind="edit",
                locations=[{"path": "src/main.py"}],
            ),
            # Only the id and the new status: the kind declared at the start
            # classifies it.
            update("tool_call_update", toolCallId="edit", status="completed"),
            # A read touches a file, but changes none.
            update(
                "tool_call",
                toolCallId="read",
                title="read config",
                kind="read",
                locations=[{"path": "setup.cfg"}, "not a location"],
            ),
            update("tool_call_update", toolCallId="unseen", status="completed"),
            update("tool_call", title="anonymous", kind="search"),
            update(
                "usage_update",
                used=120_000,
                size=500_000,
                cost={"amount": "0.42", "currency": "USD"},
            ),
            update("usage_update", used="many", size=None),
            update("available_commands_update", availableCommands=[]),
            update("user_message_chunk", content={"type": "text", "text": "echo"}),
            update("brand_new_update", detail=1),
            # Another session's updates are not this turn's.
            update(
                "agent_message_chunk",
                session="other",
                content={"type": "text", "text": "not mine"},
            ),
            notification("session/unknown", {"sessionId": SESSION}),
            chunk("done"),
        ),
    )

    assert reply.text_output == "done"
    tools = {
        (event.item_id, event.name): event
        for event in host.events()
        if event.item_id and event.kind is not AgentEventKind.ASSISTANT
    }
    assert {key: event.kind for key, event in tools.items()} == {
        ("run", "started"): AgentEventKind.COMMAND,
        ("edit", "started"): AgentEventKind.FILE_CHANGE,
        ("edit", "updated"): AgentEventKind.FILE_CHANGE,
        ("read", "started"): AgentEventKind.TOOL,
        ("unseen", "updated"): AgentEventKind.TOOL,
    }
    assert tools["run", "started"].command == "pytest -q"
    assert tools["run", "started"].message == "run tests"
    assert tools["edit", "started"].path == "src/main.py"
    assert tools["edit", "updated"].details == {
        "tool_kind": "edit",
        "status": "completed",
    }
    assert tools["read", "started"].details["paths"] == ["setup.cfg"]
    assert tools["unseen", "updated"].details["tool_kind"] == "unknown"
    # Context usage is the session's absolute size; cost is not a token count.
    (usage,) = [e for e in host.events() if e.kind is AgentEventKind.USAGE]
    assert usage.usage == {
        "context_used_tokens": 120_000,
        "context_size_tokens": 500_000,
    }
    assert usage.details == {"cost": {"amount": "0.42", "currency": "USD"}}
    conversation = host.conversation()
    assert (conversation.context_used_tokens, conversation.context_size_tokens) == (
        120_000,
        500_000,
    )
    (unknown,) = named(host, "unknown_update")
    assert unknown.details == {"session_update": "brand_new_update"}
    (extensions,) = named(host, "protocol_extensions")
    assert extensions.details["unhandled"] == {
        "usage_update:malformed": {
            "count": 1,
            "fields": ["sessionUpdate", "size", "used"],
        },
        "session/update:brand_new_update": {
            "count": 1,
            "fields": ["detail", "sessionUpdate"],
        },
    }
    assert [e.message for e in host.events() if e.name == "delta"] == ["done"]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "channel", ["_x.ai/session_notification", "_x.ai/session/update"]
)
async def test_xai_extensions_report_usage_compaction_and_the_model(
    guest, host, tmp_path, channel
) -> None:
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            notification(
                "_x.ai/announcements/update",
                {"announcements": [{"id": "promo", "message": "Upgrade now"}]},
            ),
            notification("_x.ai/announcements/update", {"announcements": []}),
            notification(
                "_x.ai/quota/update",
                {"remaining": 3, "resets_at": "2026-08-01", "access_token": "secret"},
            ),
            notification("_x.ai/models/update", {"currentModelId": "grok-4.7"}),
            notification("_x.ai/models/update", {"currentModelId": ""}),
            xai("retry_state", channel, retryState={"is_rate_limited": False}),
            xai("plan_update", channel, entries=[]),
            update("usage_update", used=400_000, size=500_000),
            update("usage_update", used=90_000, size=500_000),
            xai("auto_compact_started", channel, tokens_used=460_000),
            chunk("OK"),
            xai(
                "turn_completed",
                channel,
                stop_reason="end_turn",
                usage={
                    "inputTokens": 12593,
                    "outputTokens": 19,
                    "totalTokens": 12612,
                    "cachedReadTokens": 1024,
                    "reasoningTokens": 18,
                    "modelCalls": 1,
                    "apiDurationMs": 1815,
                    "costUsdTicks": 235592000,
                },
            ),
            xai("turn_completed", channel, stop_reason="end_turn", usage={}),
        ),
    )

    assert reply.text_output == "OK"
    turn = named(host, "turn")[0]
    assert turn.usage == {
        "input_tokens": 11569,
        "output_tokens": 19,
        "cached_input_tokens": 1024,
        "reasoning_output_tokens": 18,
        "total_tokens": 12612,
    }
    # Cost and timing are not token counts.
    assert turn.details == {
        "stop_reason": "end_turn",
        "costUsdTicks": 235592000,
        "modelCalls": 1,
        "apiDurationMs": 1815,
    }
    assert [e.name for e in host.events() if e.kind is AgentEventKind.USAGE] == [
        "context",
        "context",
        "turn",
    ]
    # A fall in the session's context, and Grok's own notice, are each a
    # compaction: the conversation is rotated after the turn.
    assert [e.details for e in named(host, "context_compaction")] == [
        {"detected_by": "usage_decrease"},
        {"detected_by": "auto_compact_started"},
    ]
    conversation = host.conversation()
    assert not conversation.healthy
    assert conversation.rotation_reason == "context_compaction"
    assert (conversation.context_used_tokens, conversation.context_size_tokens) == (
        90000,
        500000,
    )
    # The model Grok reports for the turn is the one it ran with.
    assert host.summaries()[0].model == "grok-4.7"
    assert conversation.effective_model == "grok-4.7"
    # Private channels are counted by name; known peer UI state keeps no
    # sample, and no channel keeps a value.
    (extensions,) = named(host, "protocol_extensions")
    assert extensions.details["unhandled"] == {
        "_x.ai/announcements/update": {"count": 2},
        "_x.ai/quota/update": {
            "count": 1,
            "fields": ["access_token", "remaining", "resets_at"],
        },
        "extension:plan_update": {"count": 1, "fields": ["entries", "sessionUpdate"]},
    }
    assert "secret" not in json.dumps([e.details for e in host.events()])
    assert "Upgrade now" not in json.dumps([e.details for e in host.events()])


# --- settings ----------------------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("definition", "level", "confirmed", "sent", "ran_with"),
    [
        # Nothing asked: Grok's own settings, untouched.
        ({}, "", [], [], ("grok-4", "high")),
        # The slot's model and the level's reasoning effort, each confirmed
        # by Grok on the session before the prompt goes.
        (
            {
                "parameters": {"model": "grok-4.6"},
                "effort": {"low": {"reasoning_effort": "low"}},
            },
            "low",
            [
                {"result": {"configOptions": config(model="grok-4.6")}},
                {
                    "result": {
                        "configOptions": config(
                            model="grok-4.6", reasoning_effort="low"
                        )
                    }
                },
            ],
            [("model", "grok-4.6"), ("reasoning_effort", "low")],
            ("grok-4.6", "low"),
        ),
        # A setting the session already has is not sent again.
        (
            {"parameters": {"model": "grok-4", "reasoning_effort": "medium"}},
            "",
            [
                {
                    "result": {
                        "configOptions": config(
                            model="grok-4", reasoning_effort="medium"
                        )
                    }
                }
            ],
            [("reasoning_effort", "medium")],
            ("grok-4", "medium"),
        ),
        # A setting Grok has no option for is said, and left out.
        ({"parameters": {"temperature": 0.9}}, "", [], [], ("grok-4", "high")),
    ],
)
async def test_the_slots_settings_are_confirmed_on_the_session(
    guest, host, tmp_path, caplog, definition, level, confirmed, sent, ran_with
) -> None:
    log = tmp_path / "grok.log"
    answers = {"session/set_config_option": confirmed} if confirmed else {}

    with caplog.at_level(logging.WARNING):
        reply = await run_turn(
            guest,
            host,
            grok(log, chunk("ok"), answers=answers),
            level=level,
            **definition,
        )

    assert reply.text_output == "ok"
    assert [
        (params["configId"], params["value"])
        for params in received(log, "session/set_config_option")
    ] == sent
    assert all(
        params["sessionId"] == SESSION
        for params in received(log, "session/set_config_option")
    )
    (summary,) = host.summaries()
    assert (summary.model, summary.effort) == ran_with
    conversation = host.conversation()
    assert (conversation.effective_model, conversation.effective_effort) == ran_with
    assert ("temperature" in caplog.text) is ("temperature" in str(definition))


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "answer",
    [
        {"result": {"configOptions": config(model="grok-4")}},
        {"result": {}},
        {"error": {"code": -32602, "message": "unknown model"}},
    ],
)
async def test_a_setting_grok_does_not_confirm_fails_before_the_prompt(
    guest, host, tmp_path, answer
) -> None:
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(log, chunk("ok"), answers={"session/set_config_option": answer}),
        parameters={"model": "grok-4.6"},
    )

    category, _ = failure(reply)
    assert category == "configuration"
    assert received(log, "session/prompt") == []
    # The session is sound; only the settings were refused.
    assert host.conversation().healthy


# --- resuming the conversation ------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("capabilities", "method"),
    [
        ({}, "session/load"),
        ({"sessionCapabilities": {"resume": True}}, "session/resume"),
        # Advertised but disabled is a refusal, not an offer.
        ({"sessionCapabilities": {"resume": False}}, "session/load"),
        (
            {"loadSession": False, "sessionCapabilities": {"resume": True}},
            "session/resume",
        ),
    ],
)
async def test_the_conversations_exact_session_is_resumed_without_its_history(
    guest, host, tmp_path, capabilities, method
) -> None:
    seed_conversation(host, input_tokens=100)
    log = tmp_path / "grok.log"
    replay = [
        chunk("an answer from a previous turn"),
        update("tool_call", toolCallId="old", title="old tool", kind="execute"),
        update("usage_update", used=4_000, size=500_000),
        update("usage_update", used="many", size=500_000),
        xai(
            "turn_completed",
            "_x.ai/session/update",
            usage={"inputTokens": 999_999, "outputTokens": 111},
        ),
        notification("_x.ai/sessions/changed", {"sessions": []}),
        notification("session/unknown", {}),
    ]

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            chunk("fresh answer"),
            xai("turn_completed", usage={"inputTokens": 12, "outputTokens": 3}),
            answers={
                "initialize": initialize(**capabilities),
                # Grok replays the session before it answers.
                method: {"silent": True},
            },
            after={
                method: [
                    *replay,
                    {
                        "reply_to": method,
                        "result": {"configOptions": config(model="grok-4.6")},
                    },
                ]
            },
        ),
    )

    assert reply.text_output == "fresh answer"
    assert received(log, "session/new") == []
    (resumed,) = received(log, method)
    assert resumed["sessionId"] == SESSION
    assert resumed["cwd"] == str(guest.workspace)
    assert resumed["_meta"] == {
        "mcpConfig": {"guildbotics_member": {"toolTimeoutMs": 610_000}}
    }
    # The replayed history is counted, never told again as this turn's.
    (rehydrated,) = named(host, "history_rehydrated")
    assert rehydrated.details == {"replayed_updates": 5, "session_method": method}
    assert [e.message for e in host.events() if e.name == "delta"] == ["fresh answer"]
    assert not [e for e in host.events() if e.item_id == "old"]
    conversation = host.conversation()
    assert conversation.provider_session_id == SESSION
    assert host.summaries()[0].usage["input_tokens"] == 12
    # The context the session was restored with is the replay's last one.
    assert (conversation.context_used_tokens, conversation.context_size_tokens) == (
        4_000,
        500_000,
    )
    assert conversation.effective_model == "grok-4.6"
    (extensions,) = named(host, "protocol_extensions")
    assert extensions.details["unhandled"] == {"_x.ai/sessions/changed": {"count": 1}}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("definition", "sent", "ran_with"),
    [
        # The session keeps what it has; what the conversation last ran
        # with is not imposed again.
        ({}, [], ("grok-4.6", "high")),
        (
            {"parameters": {"model": "grok-4.7"}},
            [("model", "grok-4.7")],
            ("grok-4.7", "high"),
        ),
    ],
)
async def test_a_resumed_session_takes_the_slots_settings_again(
    guest, host, tmp_path, definition, sent, ran_with
) -> None:
    seed_conversation(host, effective_model="grok-4.5", effective_effort="low")
    log = tmp_path / "grok.log"
    reloaded = config(model="grok-4.6", reasoning_effort="high")

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            chunk("ok"),
            answers={
                "session/load": {"result": {"configOptions": reloaded}},
                "session/set_config_option": {
                    "result": {
                        "configOptions": config(
                            model="grok-4.7", reasoning_effort="high"
                        )
                    }
                },
            },
        ),
        **definition,
    )

    assert reply.text_output == "ok"
    assert [
        (params["configId"], params["value"])
        for params in received(log, "session/set_config_option")
    ] == sent
    # A session that had nothing to replay has no history to tell of.
    assert not named(host, "history_rehydrated")
    conversation = host.conversation()
    assert (conversation.effective_model, conversation.effective_effort) == ran_with


@pytest.mark.asyncio
async def test_a_session_grok_cannot_resume_is_unavailable_and_rotated(
    guest, host, tmp_path
) -> None:
    seed_conversation(host)
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            chunk("never"),
            answers={
                "session/load": {"error": {"code": -32001, "message": "not found"}}
            },
        ),
    )

    category, details = failure(reply)
    assert category == "session_unavailable"
    assert details["session_method"] == "session/load"
    assert received(log, "session/new") == []
    assert received(log, "session/prompt") == []
    conversation = host.conversation()
    assert not conversation.healthy
    assert conversation.rotation_reason == "session_unavailable"


# --- how a turn fails --------------------------------------------------------


RATE_LIMIT_NOTICE = xai(
    "retry_state",
    retryState={
        "is_rate_limited": True,
        "exhausted": False,
        "error_type": "rate_limit",
        "max_retries": 3,
    },
)


def rejected(method: str, error: dict[str, Any]) -> dict[str, Any]:
    return {"answers": {method: {"error": error}}}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("scenario", "category", "rotated", "details"),
    [
        # How the prompt ended, when it did not end its turn.
        ({"stop": "cancelled"}, "cancelled", True, {"stop_reason": "cancelled"}),
        ({"stop": "max_tokens"}, "process", True, {"stop_reason": "max_tokens"}),
        (
            {"stop": "max_turn_requests"},
            "process",
            True,
            {"stop_reason": "max_turn_requests"},
        ),
        ({"stop": "refusal"}, "process", True, {"stop_reason": "refusal"}),
        ({"stop": "something_new"}, "protocol", True, {"stop_reason": "something_new"}),
        ({"stop": ""}, "protocol", True, {"stop_reason": "missing"}),
        # An ended turn without an answer.
        ({"updates": []}, "protocol", True, {}),
        # What Grok must be able to do.
        (
            {"answers": {"initialize": initialize(protocolVersion=2)}},
            "unsupported_version",
            False,
            {"protocol_version": "2"},
        ),
        (
            {
                "answers": {
                    "initialize": initialize(loadSession=False, sessionCapabilities={})
                }
            },
            "unsupported_version",
            False,
            {"agent_version": "1.0.44"},
        ),
        (
            {"answers": {"initialize": initialize(mcpCapabilities={"http": False})}},
            "unsupported_version",
            False,
            {"agent_version": "1.0.44"},
        ),
        (
            rejected("initialize", {"code": -32601, "message": "Method not found"}),
            "unsupported_version",
            False,
            {"provider_code": "-32601"},
        ),
        # A turn runs on the login it is lent, or not at all.
        (
            {
                "answers": {
                    "initialize": initialize(
                        authMethods=[
                            {"id": "cached_token", "name": "cached_token"},
                            {"id": "xai.api_key", "name": "API key"},
                        ]
                    )
                }
            },
            "authentication",
            False,
            {"advertised_methods": "['cached_token', 'xai.api_key']"},
        ),
        (
            rejected("authenticate", {"code": -32000, "message": "token expired"}),
            "authentication",
            False,
            {"auth_method": "grok.com"},
        ),
        (
            rejected(
                "session/new",
                {"code": -32000, "message": "no", "data": {"type": "unauthorized"}},
            ),
            "authentication",
            False,
            {"provider_type": "unauthorized"},
        ),
        ({"answers": {"session/new": {"result": {}}}}, "protocol", True, {}),
        # The account's limits, said by the error or by the notice before it.
        (
            {
                "error": {
                    "code": -32003,
                    "message": "slow down",
                    "data": {"code": "usage_limit_reached", "reset_at": "2026-07-30"},
                }
            },
            "rate_limited",
            False,
            {"retry_after_at": "2026-07-30"},
        ),
        (
            {
                "updates": [RATE_LIMIT_NOTICE],
                "error": {"code": -32003, "message": "Internal"},
            },
            "rate_limited",
            False,
            {"error_type": "rate_limit", "provider_code": "-32003"},
        ),
        (
            {"error": {"code": -32003, "message": "Internal"}},
            "protocol",
            True,
            {"provider_code": "-32003"},
        ),
        # Grok ends.
        (
            {"updates": [chunk("partial answer"), "exit"]},
            "process",
            True,
            {},
        ),
        (
            {"answers": {"initialize": {"exit": 7, "stderr": "boom\n"}}},
            "process",
            True,
            {},
        ),
    ],
)
async def test_a_turn_grok_does_not_complete_fails_with_the_reason(
    guest, host, tmp_path, scenario, category, rotated, details
) -> None:
    log = tmp_path / "grok.log"
    scenario = dict(scenario)
    updates = scenario.pop("updates", [chunk("partial answer")])

    reply = await run_turn(guest, host, grok(log, *updates, **scenario))

    found, said = failure(reply)
    assert found == category
    assert said.items() >= details.items()
    assert said["cli_agent"] == "grok"
    (failed,) = [e for e in host.events() if e.kind is AgentEventKind.FAILED][-1:]
    assert failed.name == category
    # What was answered stays in the transcript, but a failed turn has no
    # whole reply.
    assert not named(host, "completed")
    assert "partial answer" not in reply.failure.cli_agent_result["stderr"]
    assert (not host.conversation().healthy) is rotated
    # The turn ended, whatever ended it.
    assert host.names().count("begin_turn") == host.names().count("end_turn") == 1
    assert [c.failed for c in host.credentials()] == (
        [True] if category == "authentication" else []
    )


@pytest.mark.asyncio
async def test_a_grok_that_cannot_start_fails_the_turn(guest, host) -> None:
    # Nothing named grok on the turn's PATH.
    host.turn_env["PATH"] = str(host.bin)
    guest.ai_cli("agent", "grok")
    guest.command("ask", "---\nbrain: agent\n---\nDo the work\n", suffix=".md")
    guest.command("turn", TURN)

    reply = await guest.run("turn")

    category, details = failure(reply)
    assert category == "process"
    assert details["cli_agent"] == "grok"
    assert host.names().count("begin_turn") == host.names().count("end_turn") == 1


# --- what Grok asks of the client --------------------------------------------


ALLOW = {"optionId": "opt-a1", "name": "Allow once", "kind": "allow_once"}
REJECT_ONCE = {"optionId": "opt-r7", "name": "Reject once", "kind": "reject_once"}
REJECT_ALWAYS = {"optionId": "opt-r9", "name": "Always reject", "kind": "reject_always"}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("options", "outcome"),
    [
        # The agent's own id for rejecting once: a decline once is not
        # memorized.
        (
            [ALLOW, REJECT_ALWAYS, REJECT_ONCE],
            {"outcome": "selected", "optionId": "opt-r7"},
        ),
        ([ALLOW, REJECT_ALWAYS], {"outcome": "selected", "optionId": "opt-r9"}),
        # Never an allow option, when no rejection is offered.
        ([ALLOW, {"kind": "reject_once"}], {"outcome": "cancelled"}),
        ("not a list", {"outcome": "cancelled"}),
    ],
)
async def test_grok_is_refused_what_it_asks_of_the_client(
    guest, host, tmp_path, options, outcome
) -> None:
    log = tmp_path / "grok.log"

    reply = await run_turn(
        guest,
        host,
        grok(
            log,
            {
                "jsonrpc": "2.0",
                "id": 9001,
                "method": "session/request_permission",
                "params": {
                    "sessionId": SESSION,
                    "toolCall": {"toolCallId": "t1", "title": "rm -rf /"},
                    "options": options,
                },
            },
            # No client capability was declared: none is faked.
            {
                "jsonrpc": "2.0",
                "id": 9002,
                "method": "fs/write_text_file",
                "params": {"path": "/etc/passwd", "content": ""},
            },
            chunk("done"),
        ),
    )

    assert reply.text_output == "done"
    answered = {
        entry["received"]["id"]: entry["received"]
        for entry in read_log(log)
        if "received" in entry and entry["received"].get("id") in (9001, 9002)
    }
    assert answered[9001]["result"] == {"outcome": outcome}
    assert answered[9002]["error"]["code"] == METHOD_NOT_FOUND
    (decision,) = named(host, "decision")
    assert decision.approval == "decline"
    assert decision.provider_session_id == SESSION
    assert decision.details == {"tool_call": "rm -rf /", "outcome": outcome["outcome"]}


# --- stopping a turn ---------------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize("honoured", [True, False])
async def test_a_stopped_turn_cancels_its_session_before_grok_is_stopped(
    guest, host, tmp_path, honoured
) -> None:
    """A command cancelled while Grok works -- the server stopping -- cancels
    the turn the ACP way: ``session/cancel`` for its session, after which
    the prompt ends ``cancelled``; Grok is stopped then, or at once when it
    ends instead."""
    log = tmp_path / "grok.log"
    on_cancel = (
        [{"reply_to": "session/prompt", "result": {"stopReason": "cancelled"}}]
        if honoured
        else ["exit"]
    )
    host.tool(
        "grok",
        rpc_tool(
            log,
            {
                "initialize": initialize(),
                "session/new": {"result": {"sessionId": SESSION}},
                "session/prompt": {"silent": True},
            },
            {
                "session/prompt": [chunk("working")],
                "notified:session/cancel": on_cancel,
            },
        ),
    )
    guest.ai_cli("agent", "grok")
    guest.command("ask", "---\nbrain: agent\n---\nDo the work\n", suffix=".md")
    guest.command("turn", TURN)
    command = asyncio.create_task(guest.run("turn"))
    while not received(log, "session/prompt"):
        assert not command.done()
        await asyncio.sleep(0.01)

    command.cancel()
    with pytest.raises(asyncio.CancelledError):
        await command

    assert received(log, "session/cancel") == [{"sessionId": SESSION}]
    turn = [
        (event.name, event.details)
        for event in host.events()
        if event.kind is AgentEventKind.TURN
    ]
    assert ("session_ready", {}) in turn
    assert (turn[-1] == ("cancelled", {"stop_reason": "cancelled"})) is honoured
    assert host.names().count("begin_turn") == host.names().count("end_turn") == 1


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("answer", "accepted"),
    [
        ({"result": {"result": {"status": "queued"}}}, True),
        ({"error": {"code": -32602, "message": "Invalid params"}}, False),
        ({"silent": True}, False),
    ],
)
async def test_grok_interjects_during_the_prompt(
    guest, host, tmp_path, answer, accepted
):
    log = tmp_path / "grok.log"
    host.instruct("change")
    method = "_x.ai/interject"
    tool = grok(
        log,
        answers={method: answer},
        after={
            "session/prompt": [],
            method: [
                chunk("done"),
                {"reply_to": "session/prompt", "result": {"stopReason": "end_turn"}},
            ],
        },
    )
    reply = await run_turn(guest, host, tool)
    assert reply.text_output == "done"
    (params,) = received(log, method)
    assert params["sessionId"] == SESSION and params["text"] == "change"
    assert params["interjectionId"] and params["interjectionId"] != "offer"
    assert host.deliveries() == [("offer", accepted)]


@pytest.mark.asyncio
@pytest.mark.parametrize("queued_first", [False, True])
async def test_grok_delivery_follows_wire_order_in_one_write(
    guest, host, tmp_path, queued_first
):
    log = tmp_path / "grok.log"
    host.instruct("change")
    method = "_x.ai/interject"
    queued = {"reply_to": method, "result": {"result": {"status": "queued"}}}
    end = {"reply_to": "session/prompt", "result": {"stopReason": "end_turn"}}
    replies = [queued, end] if queued_first else [end, queued]
    tool = grok(
        log,
        answers={method: {"silent": True}},
        after={
            "session/prompt": [],
            method: [{"together": [chunk("done"), *replies]}],
        },
    )
    reply = await run_turn(guest, host, tool)
    assert reply.text_output == "done"
    assert host.deliveries() == [("offer", queued_first)]


@pytest.mark.asyncio
async def test_grok_run_usage_and_latest_input(guest, host, tmp_path):
    # Grok Build 1.0.112 ACP with a local chat completions endpoint.
    model = "grok-4.7"
    models = {
        "currentModelId": model,
        "availableModels": [
            {"modelId": model, "_meta": {"totalContextTokens": 256000}}
        ],
    }
    await run_turn(
        guest,
        host,
        grok(
            tmp_path / "grok.log",
            xai(
                "response_completed",
                usage={
                    "input_tokens": 500,
                    "cache_read_input_tokens": 0,
                    "output_tokens": 1,
                },
            ),
            chunk("OK"),
            xai(
                "response_completed",
                usage={
                    "input_tokens": 11569,
                    "cache_read_input_tokens": 1024,
                    "cache_creation_input_tokens": 0,
                    "output_tokens": 19,
                },
            ),
            xai(
                "turn_completed",
                usage={
                    "inputTokens": 13093,
                    "cachedReadTokens": 1024,
                    "cacheCreationTokens": 0,
                    "outputTokens": 20,
                    "modelCalls": 2,
                },
            ),
            answers={
                "session/new": {"result": {"sessionId": SESSION, "models": models}}
            },
        ),
    )
    assert host.summaries()[0].usage == {
        "input_tokens": 12069,
        "cached_input_tokens": 1024,
        "cache_creation_input_tokens": 0,
        "output_tokens": 20,
        "context_used_tokens": 12593,
        "context_size_tokens": 256000,
    }
    record = host.conversation()
    assert (record.context_used_tokens, record.context_size_tokens) == (12593, 256000)


@pytest.mark.asyncio
@COMPLETION_CASES
async def test_a_turn_goes_on_in_grok_until_its_run_completes(
    guest, host, tmp_path, first, checks, answer
):
    """A turn that ends without its run's completion goes on in the same
    Grok session with a prompt of what continues the run, within the run's
    attempts: an interjection after the prompt's answer starts a turn that
    never reports its end."""
    log = tmp_path / "grok.log"
    host.complete_after(*checks)
    end = {"reply_to": "session/prompt", "result": {"stopReason": "end_turn"}}
    host.tool(
        "grok",
        grok(
            log,
            after={"session/prompt": [[chunk(first), end], [chunk("second"), end]]},
        ),
    )
    guest.ai_cli("agent", "grok")
    guest.command("ask", "---\nbrain: agent\n---\nDo the work\n", suffix=".md")
    completing(guest, "ask")

    reply = await guest.run("complete")

    prompts = received(log, "session/prompt")
    assert [params["prompt"][0]["text"] for params in prompts[1:]] == [
        continuation()
    ] * (len(checks) - 1)
    assert {params["sessionId"] for params in prompts} == {SESSION}
    assert len(argv(log)) == 1
    assert_completing(reply, answer)
