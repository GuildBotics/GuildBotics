"""The ticket workflow, as the host starts it for the ticket or PR it
selected: one AI CLI turn in the member's clone, driven until the run records
its completion.

Selection, the working-lane move and the status comments of a failed run are
the host's (``go/internal/server``).
"""

from __future__ import annotations

import json

import pytest

from guildbotics.utils.i18n_tool import t
from tests.guildbotics.entry.answers import codex_answering
from tests.guildbotics.entry.fake_tools import (
    argv,
    read_log,
    received,
    rpc_tool,
    stream_tool,
)
from tests.guildbotics.entry.host_double import Refused

ISSUE_URL = "https://github.com/GuildBotics/GuildBotics/issues/1"
PR_URL = "https://github.com/GuildBotics/GuildBotics/pull/2"
ATTEMPTS = 3
DONE = json.dumps({"status": "done", "message": "done"})


def _invocation(url: str, trigger_reason: str = "", **payload) -> dict:
    kind = payload.pop("work_kind", "ticket")
    return {
        "command": "workflows/ticket_driven_workflow",
        "person_id": "aiko",
        "source": "routine",
        "trigger_type": "ticket",
        "run_id": "run-1",
        "work": {"kind": kind, "identity": payload.pop("work_identity", url)},
        "payload": {
            "ticket_url": url,
            "pull_request_url": url if "/pull/" in url else "",
            "trigger_reason": trigger_reason,
            "awaited_run_id": "",
            "awaited_summary": "",
            "max_completion_attempts": ATTEMPTS,
            **payload,
        },
    }


@pytest.fixture
def workflow(guest, host, tmp_path):
    guest.ai_cli("agent", "codex")
    host.completed = True
    return tmp_path / "codex.log"


def _prompt(log) -> str:
    (turn, *_) = received(log, "turn/start")
    return json.dumps(turn["input"], ensure_ascii=False)


@pytest.mark.asyncio
async def test_a_ticket_run_is_one_turn_in_the_members_clone(guest, host, workflow):
    codex_answering(host, workflow, DONE)

    reply = await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(
            ISSUE_URL,
            chat_instructions=[{"text": "方針変更", "thread_id": "origin-thread"}],
        ),
        work_kind="ticket",
        work_identity=ISSUE_URL,
    )

    assert reply.failure is None
    assert reply.result == {"status": "done", "message": "done"}
    (begin,) = [args for name, args in host.calls if name == "begin_turn"]
    assert begin["cwd"] == str(guest.clone)
    prompt = _prompt(workflow)
    assert "方針変更" in prompt and "origin-thread" in prompt
    assert (
        f"guildbotics member git prepare --person aiko --issue-url {ISSUE_URL}"
        in prompt
    )
    assert "guildbotics_execution_mode=workflow" in prompt
    assert host.conversation().key.work_identity == ISSUE_URL
    assert ("record_completed", {"attempt": 1}) in host.calls


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("trigger_reason", "work_type"),
    [
        ("pull_request_review", "pull_request_review"),
        ("", "pull_request_feedback"),
    ],
)
async def test_pull_request_work_checks_out_the_pull_requests_head(
    guest, host, workflow, trigger_reason, work_type
):
    codex_answering(host, workflow, DONE)

    reply = await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(PR_URL, trigger_reason),
    )

    assert reply.failure is None
    prompt = _prompt(workflow)
    assert f"git prepare --person aiko --pr-url {PR_URL}" in prompt
    assert "git prepare --person aiko --issue-url" not in prompt
    assert work_type in prompt


@pytest.mark.asyncio
async def test_a_resumed_run_is_told_what_the_awaiting_run_said(guest, host, workflow):
    codex_answering(host, workflow, DONE)

    await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(
            PR_URL,
            "pull_request_checks",
            awaited_run_id="run-0",
            awaited_summary="Opened the PR for the thread; report there.",
            work_kind="chat",
            work_identity="slack:U1:C1:T1",
        ),
    )

    prompt = _prompt(workflow)
    assert "Opened the PR for the thread; report there." in prompt
    assert "pull_request_checks" in prompt


@pytest.mark.asyncio
async def test_a_turn_that_did_not_complete_the_run_is_continued(guest, host, workflow):
    codex_answering(host, workflow, DONE)
    checks = iter([False, True])

    def require_completion(_):
        if not next(checks):
            raise Refused("Run completion has not been recorded.")

    host.on("require_completion", require_completion)

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is None
    _, second = received(workflow, "turn/start")
    assert t("commands.workflows.common.agent_continuation", run_id="run-1") in (
        json.dumps(second["input"], ensure_ascii=False)
    )
    assert [
        (name, arguments)
        for name, arguments in host.calls
        if name.startswith("record_complet")
    ] == [
        (
            "record_completion_missing",
            {
                "attempt": 1,
                "max_attempts": ATTEMPTS,
                "error": "Run completion has not been recorded.",
            },
        ),
        ("record_completed", {"attempt": 2}),
    ]


@pytest.mark.asyncio
async def test_a_run_never_completed_fails_after_its_budget(guest, host, workflow):
    codex_answering(host, workflow, DONE)
    host.completed = False

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is not None
    assert f"did not complete after {ATTEMPTS} attempt(s)" in reply.failure.message
    assert len(received(workflow, "turn/start")) == ATTEMPTS
    assert host.names().count("record_completion_missing") == ATTEMPTS


def _codex_refusing_turns(host, log, error: dict) -> None:
    host.tool(
        "codex",
        rpc_tool(
            log,
            {
                "account/read": {"result": {"account": {"type": "chatgpt"}}},
                "thread/start": {"result": {"thread": {"id": "thread-1"}}},
                "thread/resume": {"result": {"thread": {"id": "thread-1"}}},
                "turn/start": {"error": error},
            },
        ),
    )


@pytest.mark.asyncio
async def test_a_failed_turn_is_tried_again_within_the_budget(guest, host, workflow):
    _codex_refusing_turns(host, workflow, {"code": -1, "message": "broken"})

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is not None
    assert reply.failure.type == "CompletionRetryExhausted"
    assert len(received(workflow, "turn/start")) == ATTEMPTS
    assert "record_completion_missing" not in host.names()


@pytest.mark.asyncio
async def test_a_rate_limited_turn_ends_the_run_at_once(guest, host, workflow):
    _codex_refusing_turns(
        host,
        workflow,
        {"code": 429, "data": {"category": "rate_limited", "retryAfterSeconds": 12}},
    )

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is not None
    assert reply.failure.cli_agent_result is not None
    assert reply.failure.cli_agent_result["error_category"] == "rate_limited"
    assert len(received(workflow, "turn/start")) == 1


@pytest.mark.asyncio
async def test_an_attempt_in_a_new_session_is_told_the_run_is_not_complete(
    guest, host, tmp_path
):
    """An attempt after one that ended without the run's completion, in a new
    session -- Claude Code ran work in the background in the last, and ended
    without answering what continued it -- is told that the run has not
    completed."""
    log = tmp_path / "claude.log"
    subagent = {"type": "tool_use", "id": "tool-1", "name": "Agent", "input": {}}
    host.tool(
        "claude",
        stream_tool(
            log,
            [
                {"type": "system", "subtype": "init", "session_id": "session-1"},
                {"type": "assistant", "message": {"content": [subagent]}},
                {"type": "result", "session_id": "session-1", "result": DONE},
                "read_user",
            ],
        ),
    )
    guest.ai_cli("agent", "claude")
    host.complete_after(False, True)

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is None
    _, second = argv(log)
    assert "--resume" not in second
    _, prompt = [entry["stdin"] for entry in read_log(log) if "stdin" in entry]
    assert (
        t("commands.workflows.common.agent_continuation", run_id="run-1")
        in (json.loads(prompt)["message"]["content"][0]["text"])
    )
    assert "guildbotics_execution_mode=workflow" in prompt
    assert ("record_completed", {"attempt": ATTEMPTS}) in host.calls


@pytest.mark.asyncio
async def test_an_attempt_is_not_given_the_last_attempts_reply(guest, host, gateway):
    """A model the agent slot runs ends its turn as it answers; the next
    attempt reads what the first did, not that answer."""
    guest.model("agent", guest.brains["default"]["definition"])
    gateway.answers = [json.dumps({"status": "done", "message": "the earlier answer"})]
    host.complete_after(False, True)

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is None
    first, second = gateway.requests
    assert "the earlier answer" not in second.prompt()
    assert first.prompt() == second.prompt()


@pytest.mark.asyncio
async def test_a_run_complete_before_its_turn_failed_is_not_tried_again(
    guest, host, workflow
):
    """A turn whose login the host refused at its end, after the run recorded
    its completion, leaves the run complete."""
    codex_answering(host, workflow, DONE)
    host.refusal = "The login expired."

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is None
    assert len(received(workflow, "turn/start")) == 1
    assert ("record_completed", {"attempt": 1}) in host.calls


@pytest.mark.asyncio
async def test_a_completion_the_host_cannot_record_fails_the_run(guest, host, workflow):
    codex_answering(host, workflow, DONE)

    def unavailable(_):
        raise Refused("The host is not there.", "unavailable")

    host.on("record_completed", unavailable)

    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )

    assert reply.failure is not None
    assert "The host is not there." in reply.failure.message
    assert len(received(workflow, "turn/start")) == 1
    # The turn itself ended well: its session is the work's to resume.
    assert host.conversation().healthy
