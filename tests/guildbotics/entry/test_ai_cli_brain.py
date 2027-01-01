"""An AI CLI brain's turns, from the command that runs them to what the host
keeps of them: the answer or the failure the command gets, the records and
conversation the host holds, and what the tool was told.

The tool is the Codex App Server played by :func:`rpc_tool`; what is checked
here is what every adapter's turn shares (the brain), not Codex's protocol.
"""

from __future__ import annotations

import asyncio
import json
import signal
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

import pytest

from guildbotics.guest import entry, interruption
from guildbotics.guest.codex import CodexAppServerAdapter
from guildbotics.intelligences.agent_runtime.models import (
    AgentEventKind,
    ConversationKey,
    ConversationRecord,
)
from guildbotics.intelligences.agent_runtime.wire import (
    TURN_WORKING_DIRECTORY,
    CommandReply,
    CommandRequest,
)
from guildbotics.runtime.chat_service import message_position
from guildbotics.utils.i18n_tool import t
from tests.guildbotics.entry.fake_tools import (
    argv,
    received,
    rpc_tool,
    stream_tool,
)
from tests.guildbotics.entry.host_double import (
    Gone,
    Guest,
    HostDouble,
    Refused,
    Turned,
)
from tests.guildbotics.entry.test_grok_turns import chunk, grok

THREAD = "thread-1"
ASK = "---\nbrain: agent\n{frontmatter}---\nWork as the member.\n"
DRIVE = """
import json

SPEC = json.loads({spec!r})


async def main(context):
    return await context.invoke(
        "ask",
        message=SPEC["message"],
        agent_execution_context=SPEC["context"],
        **SPEC["params"],
    )
"""


def note(method: str, **params: Any) -> dict[str, Any]:
    """A notification of the turn Codex runs."""
    return {
        "method": method,
        "params": {"threadId": THREAD, "turnId": "turn-1", **params},
    }


def answered(text: str = "done", *before: dict[str, Any]) -> list[dict[str, Any]]:
    """What Codex sends once it has taken the turn: ``before``, then the
    answer ``text`` and the turn's end."""
    return [
        *before,
        note("item/agentMessage/delta", delta=text),
        note("turn/completed", turn={"id": "turn-1", "status": "completed"}),
    ]


def codex(
    log: Path,
    after: list[dict[str, Any]] | None = None,
    answers: dict[str, Any] | None = None,
    **options: Any,
) -> str:
    """Codex logged in, starting or resuming :data:`THREAD`, and sending
    ``after`` (by default the answer ``done``) once a turn starts."""
    return rpc_tool(
        log,
        {
            "account/read": {"result": {"account": {"type": "chatgpt"}}},
            "thread/start": {"result": {"thread": {"id": THREAD}}},
            "thread/resume": {"result": {"thread": {"id": THREAD}}},
            "turn/start": {"result": {"turn": {"id": "turn-1"}}},
            **(answers or {}),
        },
        {"turn/start": answered() if after is None else after},
        **options,
    )


def member(guest: Guest, frontmatter: str = "", **definition: Any) -> None:
    """The member's command ``ask`` runs on the brain slot ``agent``, the
    AI CLI tool Codex."""
    guest.ai_cli("agent", "codex", **definition)
    guest.command("ask", ASK.format(frontmatter=frontmatter), suffix=".md")


def drive(
    guest: Guest,
    message: str = "Fix the build.",
    context: dict[str, Any] | None = None,
    **params: Any,
) -> None:
    """Have the command ``drive`` run ``ask`` with ``message``, the agent
    execution ``context`` and ``params``, as workflow commands do."""
    spec = {"message": message, "context": context or {}, "params": params}
    guest.command("drive", DRIVE.format(spec=json.dumps(spec)))


def prompts(log: Path) -> list[str]:
    """What each turn told the tool."""
    return [params["input"][0]["text"] for params in received(log, "turn/start")]


def position(seconds: float) -> str:
    """A chat message position ``seconds`` after a fixed instant."""
    return message_position(
        datetime(2026, 10, 1, tzinfo=UTC) + timedelta(seconds=seconds), str(seconds)
    )


async def until(condition: Any) -> None:
    """Wait for ``condition`` to hold, polling the host double."""
    async with asyncio.timeout(10):
        while not condition():
            await asyncio.sleep(0.01)


# -- a turn and its records --------------------------------------------------


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("frontmatter", "requested", "sent", "applied", "unsupported"),
    [
        # The tool's own settings apply whatever effort was asked for.
        ("", "", {"model": "gpt-steady"}, [], False),
        (
            "effort: high\n",
            "",
            {"model": "gpt-strong", "effort": "high"},
            ["effort", "model", "token"],
            False,
        ),
        (
            "",
            "high",
            {"model": "gpt-strong", "effort": "high"},
            ["effort", "model", "token"],
            False,
        ),
        # `default` cancels the frontmatter's level, and imposes nothing.
        ("effort: high\n", "default", {"model": "gpt-steady"}, [], False),
        # A level mapped to nothing is not claimed as applied.
        ("", "low", {"model": "gpt-steady"}, [], True),
    ],
)
async def test_a_turn_answers_the_command_and_the_host_records_it(
    guest, host, tmp_path, frontmatter, requested, sent, applied, unsupported
):
    log = tmp_path / "codex.log"
    usage = note(
        "thread/tokenUsage/updated",
        tokenUsage={"last": {"inputTokens": 7, "outputTokens": 3}},
    )
    host.tool("codex", codex(log, answered("done", usage)))
    member(
        guest,
        frontmatter,
        parameters={"model": "gpt-steady"},
        effort={"high": {"model": "gpt-strong", "effort": "high", "token": "secret"}},
    )
    # What the command's code says of the run and work does not move the
    # turn off the command's own.
    other = {"run_id": "run-other", "work_kind": "ticket", "work_identity": "T-9"}
    drive(guest, context=other, **({"effort": requested} if requested else {}))

    reply = await guest.run("drive")

    assert reply.failure is None and reply.text_output == "done"
    (turn,) = received(log, "turn/start")
    assert {key: turn[key] for key in ("model", "effort") if key in turn} == sent
    request, response = host.io("cli_agent.request"), host.io("cli_agent.response")
    assert [(each["brain"], each["cli_agent"]) for each in request + response] == [
        ("ask", "agent"),
        ("ask", "agent"),
    ]
    assert "Work as the member." in request[0]["prompt"]
    assert "Fix the build." in request[0]["prompt"]
    effort = request[0]["effort"]
    assert (effort["applied_keys"], effort["unsupported"]) == (applied, unsupported)
    # Diagnostics name the settings applied, never their values.
    assert "secret" not in json.dumps(effort)
    assert response[0]["stdout"] == "done" and response[0]["returncode"] == 0
    (summary,) = host.summaries()
    assert (summary.status, summary.slot, summary.tool) == (
        "finished",
        "agent",
        "codex",
    )
    assert (summary.model, summary.effort) == (sent["model"], sent.get("effort", ""))
    assert summary.model_specified is True
    # Every record goes under the turn's span.
    assert all(entry.span == summary.span for entry in host.entries)
    assert [(each.tool, each.failed) for each in host.credentials()] == [
        ("codex", False)
    ]
    (started,) = [
        event
        for event in host.events()
        if event.kind is AgentEventKind.TURN and event.name == "started"
    ]
    assert started.details[TURN_WORKING_DIRECTORY] == str(guest.workspace)
    saved = host.conversation()
    assert saved.key == ConversationKey("aiko", "codex", "manual", "run-1")
    assert (saved.provider_session_id, saved.provider_turn_id) == (THREAD, "turn-1")
    assert (saved.last_run_id, saved.turn_count) == ("run-1", 1)
    assert summary.usage == {
        "input_tokens": 7,
        "output_tokens": 3,
        "context_used_tokens": 7,
    }
    assert (saved.effective_model, saved.effective_effort) == (
        sent["model"],
        sent.get("effort", ""),
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("trace_id", ["trace-7", ""])
async def test_a_member_asking_back_points_at_the_commands_trace(
    guest, host, tmp_path, trace_id
):
    asking = json.dumps({"status": "asking", "message": "Which branch?"})
    host.tool("codex", codex(tmp_path / "codex.log", answered(asking)))
    member(guest, "response_class: guildbotics.intelligences.common.AgentResponse\n")
    drive(guest)

    reply = await guest.run("drive", trace_id=trace_id)

    reference = t("intelligences.cli_agent.trace_reference", trace_id=trace_id)
    assert reply.result["status"] == "asking"
    assert reply.result["message"] == (
        f"Which branch?\n\n{reference}" if trace_id else "Which branch?"
    )


@pytest.mark.asyncio
async def test_what_the_host_refuses_to_keep_does_not_undo_the_turn(
    guest, host, tmp_path
):
    """The turn's work is what it did: records the host refuses, a session
    checkpoint it refuses (tried once, not with every event), and a turn it
    could not end leave the answer standing."""
    log = tmp_path / "codex.log"
    # A turn streaming a token at a time is recorded a batch at a time.
    tokens = [note("item/agentMessage/delta", delta="x") for _ in range(80)]
    progress = [
        note("item/completed", item={"id": f"c{n}", "type": "commandExecution"})
        for n in range(3)
    ]
    host.tool("codex", codex(log, answered("!", *tokens, *progress)))
    member(guest)
    drive(guest)
    saves: list[dict[str, Any]] = []

    def too_large(arguments: dict[str, Any]) -> None:
        raise Turned(413, b"length limit exceeded")

    def refuse(arguments: dict[str, Any]) -> None:
        raise Refused("The turn grant is invalid or expired.")

    def checkpoint(arguments: dict[str, Any]) -> dict[str, Any]:
        saves.append(arguments["record"])
        if len(saves) == 1:
            raise Refused("Invalid provider session ID.")
        return arguments["record"]

    host.on("record", too_large)
    host.on("save", checkpoint)
    host.on("end_turn", refuse)

    reply = await guest.run("drive")

    assert reply.failure is None and reply.text_output == "x" * 80 + "!"
    assert [record["provider_session_id"] for record in saves] == [THREAD, THREAD]
    assert saves[-1]["turn_count"] == 1
    records = host.names().count("record")
    far_fewer_than_tokens = 10
    assert 1 < records < far_fewer_than_tokens


@pytest.mark.asyncio
async def test_a_turn_whose_host_went_away_fails_the_command(guest, host, tmp_path):
    """A host no longer there takes none of the turn's records, and the
    conversation the turn left cannot be kept: the command fails."""
    host.tool("codex", codex(tmp_path / "codex.log"))
    member(guest)
    drive(guest)

    def gone(arguments: dict[str, Any]) -> None:
        raise Gone

    host.on("record", gone)
    host.on("save", gone)

    reply = await guest.run("drive")

    assert reply.failure is not None and reply.failure.cli_agent_result is None
    assert reply.failure.type == "CommandError"
    checkpoint_and_end = 2
    assert host.names().count("save") == checkpoint_and_end
    assert "record" in host.names()


# -- failures ----------------------------------------------------------------


def _refused_login(host: HostDouble, log: Path) -> str:
    host.refusal = "Log in to Codex again."
    return codex(log)


def _refused_login_and_crash(host: HostDouble, log: Path) -> str:
    host.refusal = "Log in to Codex again."
    return codex(log, answers={"turn/start": {"exit": 1}})


def _not_logged_in(host: HostDouble, log: Path) -> str:
    return codex(
        log, answers={"account/read": {"result": {"requiresOpenaiAuth": True}}}
    )


def _login_not_lent(host: HostDouble, log: Path) -> str:
    def refuse(arguments: dict[str, Any]) -> None:
        raise Refused("Codex is not logged in here.", "authentication")

    host.on("begin_turn", refuse)
    return codex(log)


def _rate_limited(host: HostDouble, log: Path, **retry: Any) -> str:
    error = {"code": -32000, "message": "slow down"}
    data = {"type": "rate_limited", **retry}
    return codex(log, answers={"turn/start": {"error": {**error, "data": data}}})


def _crashed(host: HostDouble, log: Path) -> str:
    return codex(
        log,
        answers={"turn/start": {"exit": 2, "stderr": "error: no such option: --foo\n"}},
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("tool", "category", "cli_agent", "said", "login", "healthy"),
    [
        # The login the turn was lent was refused: whatever the tool made of
        # it, an answer or a crash, the turn failed its login, and what the
        # tool said goes along.
        (_refused_login, "authentication", "codex", "done", [True], True),
        (_refused_login_and_crash, "authentication", "codex", "closed", [True], True),
        (_not_logged_in, "authentication", "codex", "", [True], True),
        (_login_not_lent, "authentication", "codex", "", [True], True),
        # Other failures say nothing of the login.
        (_rate_limited, "rate_limited", "codex", "", [], True),
        (_crashed, "process", "agent", "no such option: --foo", [], False),
    ],
)
async def test_a_failed_turn_fails_the_command_with_what_the_host_needs(
    guest, host, tmp_path, tool, category, cli_agent, said, login, healthy
):
    log = tmp_path / "codex.log"
    host.tool("codex", tool(host, log))
    member(guest, parameters={"model": "gpt-steady"})
    drive(guest)

    reply = await guest.run("drive")

    failure = reply.failure
    assert failure is not None and failure.cli_agent == cli_agent
    result = failure.cli_agent_result
    assert result["error_category"] == category and result["returncode"] == 1
    assert result["error_details"]["cli_agent"] == "codex"
    assert said in result["stderr"]
    assert [each.failed for each in host.credentials()] == login
    (summary,) = host.summaries()
    assert (summary.status, summary.model, summary.effort) == ("failed", "", "")
    assert summary.model_specified is True
    failed = [event for event in host.events() if event.kind is AgentEventKind.FAILED]
    assert [event.name for event in failed] == [category]
    if host.conversations:
        assert host.conversation().healthy is healthy


def _session_limit(host: HostDouble, log: Path) -> str:
    limit = "You've hit your session limit · resets 12:50pm (Asia/Tokyo)"
    result = {"type": "result", "is_error": True, "result": limit, "session_id": "s"}
    return stream_tool(log, [result])


def _in(seconds: float) -> Any:
    def within(retry: str) -> bool:
        wait = datetime.fromisoformat(retry) - datetime.now().astimezone()
        return timedelta(seconds=seconds - 60) < wait <= timedelta(seconds=seconds)

    return within


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("tool", "retry", "expected"),
    [
        ("codex", {"retryAfterSeconds": 90}, _in(90)),
        (
            "codex",
            {"retryAfterAt": "2026-12-08T09:00:00+09:00", "retryAfterSeconds": 90},
            "2026-12-08T09:00:00+09:00".__eq__,
        ),
        ("codex", {"retryAfterSeconds": "soon"}, None),
        # A time of day in a time zone is its next instant.
        ("claude", {}, lambda retry: retry.endswith("T12:50:00+09:00")),
    ],
)
async def test_a_rate_limit_says_when_the_work_may_be_retried(
    guest, host, tmp_path, tool, retry, expected
):
    log = tmp_path / f"{tool}.log"
    limited = (
        _session_limit(host, log)
        if tool == "claude"
        else _rate_limited(host, log, **retry)
    )
    host.tool(tool, limited)
    guest.ai_cli("agent", tool)
    guest.command("ask", ASK.format(frontmatter=""), suffix=".md")
    drive(guest)

    reply = await guest.run("drive")

    # A limit is the tool's, whichever slot ran it.
    assert reply.failure is not None and reply.failure.cli_agent == tool
    result = reply.failure.cli_agent_result
    assert result["error_category"] == "rate_limited"
    retry_after = result["error_details"].get("retry_after_at")
    assert retry_after is None if expected is None else expected(retry_after)


@pytest.mark.asyncio
async def test_a_turn_whose_tool_cannot_start_fails_as_its_process(
    guest, host, tmp_path
):
    """A turn with no tool to start fails as its process, and the command
    is told which slot failed."""
    # The turn's PATH holds no Codex.
    host.turn_env["PATH"] = str(host.bin)
    member(guest)
    drive(guest)

    reply = await guest.run("drive")

    assert reply.failure is not None and reply.failure.cli_agent == "agent"
    assert reply.failure.cli_agent_result["error_category"] == "process"
    assert host.names().count("begin_turn") == host.names().count("end_turn") == 1


# -- the conversation across turns ---------------------------------------------


@pytest.mark.asyncio
async def test_a_works_turns_continue_its_conversation(guest, host, tmp_path):
    log = tmp_path / "codex.log"
    host.tool("codex", codex(log))
    member(guest)

    async def turn(run_id: str, **context: Any) -> CommandReply:
        drive(guest, f"Turn of {run_id}.", {"continuation_input": "Go on.", **context})
        return await guest.run("drive", run_id=run_id, work_identity="T-1")

    # A first turn starts a session, a later run's resumes it with its input.
    await turn("run-1")
    await turn("run-2", resume_policy="auto")
    # A retry of the run the session last worked on continues it.
    await turn("run-2", resume_policy="auto", attempt=2)
    # A retry of another run cannot: the session starts again.
    await turn("run-3", resume_policy="auto", attempt=2)
    # A fresh turn starts a new session, whatever the session was.
    await turn("run-4")
    # A turn that must resume, with no session to resume, never starts.
    host.conversations[host.conversation().key].healthy = False
    refused = await turn("run-5", resume_policy="resume")

    assert [len(received(log, m)) for m in ("thread/start", "thread/resume")] == [3, 2]
    assert prompts(log)[1].endswith("Turn of run-2.\n</Conversation>")
    assert prompts(log)[2].endswith("Go on.")
    assert prompts(log)[3].endswith("Turn of run-3.\n</Conversation>")
    rejected = [e for e in host.events() if e.name == "continuation_rejected"]
    assert [e.details["reason"] for e in rejected] == ["identity_mismatch"]
    assert (rejected[0].details["run_id"], rejected[0].details["last_run_id"]) == (
        "run-3",
        "run-2",
    )
    # Each turn speaks to a tool of its own; the refused one starts none.
    turns_started = 5
    assert len(argv(log)) == turns_started
    assert refused.failure is not None and refused.failure.type == "CommandError"
    assert "no healthy provider session" in refused.failure.message
    saved = host.conversation()
    assert (saved.generation, saved.rotation_reason) == (2, "fresh")
    assert (saved.last_run_id, saved.turn_count) == ("run-4", 1)


CHAT = "slack:bot:C1:100.1"


def _thread(*seconds: float) -> str:
    return json.dumps(
        [{"timestamp": position(s), "content": f"message at {s}"} for s in seconds]
    )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("session", "context", "mode", "shown", "rejected", "resumed", "cursor"),
    [
        # A new session is fed the thread before the event, whole.
        (None, {}, "full", [97.1, 98.1, 99.1], "", False, 100.1),
        # ... or is told to read it live when the snapshot is incomplete.
        # A session that took the thread up to an earlier event is fed
        # what came between, once.
        (
            {"context_cursor": position(97.1), "last_run_id": "run-0"},
            {},
            "incremental",
            [98.1, 99.1],
            "",
            True,
            100.1,
        ),
        # A retry of the event the session last worked on continues it.
        (
            {"context_cursor": position(100.1), "last_event_id": "E1"},
            {"attempt": 2},
            "continuation",
            [],
            "",
            True,
            100.1,
        ),
        # Any other session at the same event, or past it, or one whose
        # position cannot be ordered, starts again with the whole thread.
        (
            {"context_cursor": position(100.1), "last_run_id": "run-0"},
            {},
            "full",
            [97.1, 98.1, 99.1],
            "identity_mismatch",
            False,
            100.1,
        ),
        (
            {"context_cursor": position(100.1), "last_run_id": ""},
            {},
            "full",
            [97.1, 98.1, 99.1],
            "identity_mismatch",
            False,
            100.1,
        ),
        (
            {"context_cursor": position(200.1)},
            {},
            "full",
            [97.1, 98.1, 99.1],
            "cursor_regression",
            False,
            100.1,
        ),
        (
            {"context_cursor": ""},
            {},
            "full",
            [97.1, 98.1, 99.1],
            "cursor_unordered",
            False,
            100.1,
        ),
        # A run resumed in the thread's work feeds none of the thread, and
        # leaves the session where the thread's last event left it.
        (
            {"context_cursor": position(100.1)},
            {"context_cursor": "", "event_id": ""},
            None,
            [],
            "",
            True,
            100.1,
        ),
    ],
)
async def test_a_chat_turn_feeds_the_session_the_thread_it_has_not_seen(
    guest, host, tmp_path, session, context, mode, shown, rejected, resumed, cursor
):
    log = tmp_path / "codex.log"
    host.tool("codex", codex(log))
    member(guest)
    key = ConversationKey("aiko", "codex", "chat", CHAT)
    if session is not None:
        host.conversations[key] = ConversationRecord(
            key=key,
            provider_session_id="thread-0",
            **{"last_run_id": "run-1", "last_event_id": "E1", **session},
        )
    snapshot = _thread(97.1, 98.1, 99.1, 100.1, 101.1)
    chat = {
        "resume_policy": "auto",
        "context_cursor": position(100.1),
        "event_id": "E1",
        "rebuild_context": snapshot,
        "rebuild_context_complete": True,
        "continuation_input": "Continue the event.",
        "attempt": 1,
        **context,
    }
    drive(guest, "<unprocessed_messages>[...]</unprocessed_messages>", chat)

    reply = await guest.run("drive", work_kind="chat", work_identity=CHAT)

    assert reply.failure is None
    (prompt,) = prompts(log)
    if mode is None:
        assert "guildbotics_thread_context" not in prompt
    else:
        assert f'<guildbotics_thread_context mode="{mode}"' in prompt
    assert [s for s in (97.1, 98.1, 99.1, 100.1, 101.1) if f"at {s}" in prompt] == shown
    assert ("Continue the event." in prompt) is (mode == "continuation")
    assert ("<unprocessed_messages>" in prompt) is (mode != "continuation")
    assert [
        e.details["reason"] for e in host.events() if e.name == "continuation_rejected"
    ] == ([rejected] if rejected else [])
    assert bool(received(log, "thread/resume")) is resumed
    saved = host.conversations[key]
    assert (saved.context_cursor, saved.generation) == (
        position(cursor),
        int(bool(rejected)),
    )
    assert (saved.last_run_id, saved.rotation_reason) == ("run-1", rejected)


@pytest.mark.asyncio
async def test_a_compacted_session_is_rebuilt_from_the_thread(guest, host, tmp_path):
    log = tmp_path / "codex.log"
    member(guest)
    chat = {
        "resume_policy": "auto",
        "context_cursor": position(100.1),
        "rebuild_context": _thread(99.1),
        "rebuild_context_complete": True,
    }
    drive(guest, "First.", chat)
    host.tool("codex", codex(log, answered("done", note("thread/compacted"))))
    await guest.run("drive", work_kind="chat", work_identity=CHAT)
    compacted = replace(host.conversation())
    host.tool("codex", codex(log))
    drive(guest, "Second.", {**chat, "context_cursor": position(101.1)})

    await guest.run("drive", work_kind="chat", work_identity=CHAT, run_id="run-2")

    assert (compacted.healthy, compacted.rotation_reason) == (
        False,
        "context_compaction",
    )
    first_and_rebuilt = 2
    assert len(received(log, "thread/start")) == first_and_rebuilt
    assert 'mode="full"' in prompts(log)[1] and "at 99.1" in prompts(log)[1]
    assert host.conversation().generation == 1


# -- turns that do not end -------------------------------------------------------


def _hanging(log: Path) -> str:
    """Codex naming the session when the turn starts, then working on until
    it is stopped."""
    return codex(log, [note("turn/started")])


async def _serve(guest: Guest, name: str, **facts: Any) -> CommandReply:
    """Run the command ``name`` as the host starts it, interruptible."""
    command_facts = guest.facts(**facts)
    client = guest.boot(command_facts)
    request = CommandRequest(
        path=guest.commands[name], name=name, args=[], cwd=guest.workspace.as_posix()
    )
    return await entry.serve(request, command_facts, client)


def _checkpointed(host: HostDouble) -> bool:
    return any(
        name == "save" and arguments["record"]["provider_session_id"] == THREAD
        for name, arguments in host.calls
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("ending", ["stop", "timeout", "cancelled"])
async def test_a_turn_that_does_not_end_leaves_the_next_run_its_session(
    guest, host, tmp_path, monkeypatch, ending
):
    """The host holds a session as soon as the tool names it. A turn then
    interrupted for the server to stop, or out of time, leaves it to the
    work's next run; one cancelled otherwise leaves it for a fresh one."""
    log = tmp_path / "codex.log"
    host.tool("codex", _hanging(log))
    member(guest)
    drive(guest, "Work on the ticket.", {"resume_policy": "auto"})
    facts = {"work_kind": "ticket", "work_identity": "T-1"}
    monkeypatch.setattr(interruption, "_requested", False)
    if ending == "timeout":
        monkeypatch.setitem(CodexAppServerAdapter.__init__.__kwdefaults__, "timeout", 2)
        reply = await guest.run("drive", **facts)
        assert reply.failure is not None
        assert reply.failure.cli_agent_result["error_category"] == "timeout"
    else:
        handler = signal.getsignal(signal.SIGTERM)
        task = asyncio.create_task(
            _serve(guest, "drive", **facts)
            if ending == "stop"
            else guest.run("drive", **facts)
        )
        try:
            await until(lambda: _checkpointed(host))
            # The host holds the session before any of the work came back.
            assert host.conversation().provider_session_id == THREAD
            if ending == "stop":
                signal.raise_signal(signal.SIGTERM)
                reply = await task
                assert reply.failure is not None
                assert reply.failure.type == "InterruptedForStop"
            else:
                task.cancel()
                with pytest.raises(asyncio.CancelledError):
                    await task
        finally:
            signal.signal(signal.SIGTERM, handler)
    kept = ending != "cancelled"
    left = host.conversation()
    assert left.healthy is kept
    assert left.last_run_id == ("run-1" if kept else "")
    assert left.rotation_reason == ("" if kept else "cancelled")
    assert [e.name for e in host.events() if e.name == "interrupted"] == (
        ["interrupted"] if ending == "stop" else []
    )
    assert host.names().count("begin_turn") == host.names().count("end_turn")

    monkeypatch.setattr(interruption, "_requested", False)
    host.tool("codex", codex(log))
    reply = await guest.run("drive", run_id="run-2", **facts)

    assert reply.failure is None
    assert bool(received(log, "thread/resume")) is kept
    assert host.conversation().last_run_id == "run-2"


# -- what the host lends a turn ----------------------------------------------------


@pytest.mark.asyncio
async def test_the_files_the_host_lends_a_turn_are_there_when_it_starts(
    guest, host, tmp_path
):
    """The files are the turn's own, written over what a previous turn left."""
    log = tmp_path / "codex.log"
    host.tool("codex", codex(log))
    member(guest)
    drive(guest)
    lent = tmp_path / "lent"
    lent.mkdir()
    (lent / "auth.json").write_text("the previous turn's", encoding="utf-8")
    host.turn_files = {
        str(lent / "auth.json"): '{"stand_in": true}',
        str(lent / "stand-in.json"): '{"access_token": "stand-in"}',
    }

    reply = await guest.run("drive")

    assert reply.failure is None
    assert (lent / "auth.json").read_text(encoding="utf-8") == '{"stand_in": true}'
    owner_only = 0o600
    assert (lent / "stand-in.json").stat().st_mode & 0o777 == owner_only


@pytest.mark.asyncio
@pytest.mark.parametrize("tool", ["codex", "grok"])
async def test_gateway_trust_is_readable_under_the_tool_policy(guest, host, tool):
    """Commands can read both the gateway CA and the combined trust roots."""
    log = host.home / "tool.log"
    probe = r"""
import os
from pathlib import Path
home = Path.home()
for name in ("NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE"):
    path = Path(os.environ[name]).resolve()
    assert path.parent == home
    system = "" if name == "NODE_EXTRA_CA_CERTS" else "system authority\n\n"
    assert path.read_text() == system + "gateway authority\n"
"""
    host.tool(tool, probe + (codex(log) if tool == "codex" else grok(log, chunk("ok"))))
    guest.ai_cli("agent", tool)
    guest.command("ask", ASK.format(frontmatter=""), suffix=".md")
    drive(guest)
    ca = str(host.home / f"guildbotics-{tool}-ca.pem")
    host.turn_files = {ca: "gateway authority\n"}
    host.turn_env = dict.fromkeys(
        ("NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE"), ca
    )

    reply = await guest.run("drive")

    assert reply.failure is None
    (policy,) = [event.details for event in host.events() if event.name == "policy"]
    if tool == "codex":
        settings = policy["adapter_settings"]
        rules = settings[f"permissions.{settings['default_permissions']}.filesystem"]
        assert rules["/"] == "write"
        assert rules[str(host.home / ".codex")] == "deny"
    else:
        assert policy["sandbox"] == "off"


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "lent", ["link", "device", "missing authority", "empty authority"]
)
async def test_a_turn_whose_lent_files_cannot_be_set_up_gives_its_grant_back(
    guest, host, tmp_path, lent
):
    """A file the host lends is written only as a regular file of the turn's
    own; when one cannot be, or the gateway's authority it names cannot be
    trusted, the turn ends before its tool starts."""
    log = tmp_path / "codex.log"
    host.tool("codex", codex(log))
    member(guest)
    drive(guest)
    kept = tmp_path / "kept"
    kept.write_text("not the turn's", encoding="utf-8")
    link = tmp_path / "auth.json"
    link.symlink_to(kept)
    if lent == "link":
        host.turn_files = {str(link): "{}"}
    elif lent == "device":
        host.turn_files = {"/dev/null": "{}"}
    else:
        authority = tmp_path / "ca.pem"
        if lent == "empty authority":
            host.turn_files = {str(authority): ""}
        host.turn_env["NODE_EXTRA_CA_CERTS"] = str(authority)

    reply = await guest.run("drive")

    assert reply.failure is not None
    assert host.names()[host.names().index("begin_turn") + 1] == "end_turn"
    assert argv(log) == []
    assert kept.read_text(encoding="utf-8") == "not the turn's"
