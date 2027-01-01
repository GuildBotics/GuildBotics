"""The ticket workflow, as the host starts it for the ticket or PR it
selected: one AI CLI turn in the member's clone, driven until the run records
its completion.

Selection, the working-lane move and the status comments of a failed run are
the host's (``go/internal/server``).
"""

from __future__ import annotations

import json
from pathlib import Path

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
from tests.guildbotics.entry.test_grok_turns import chunk, grok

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


@pytest.fixture(autouse=True)
def checkout(guest, host):
    root = guest.clone / "checkout"
    root.mkdir()
    host.answer_member(("git", "prepare"), {"repo_path": str(root), "branch": "topic"})
    return root


@pytest.fixture
def workflow(guest, host, tmp_path):
    guest.ai_cli("agent", "codex")
    host.completed = True
    return tmp_path / "codex.log"


def _prompt(log) -> str:
    (turn, *_) = received(log, "turn/start")
    return json.dumps(turn["input"], ensure_ascii=False)


@pytest.mark.asyncio
async def test_a_ticket_run_is_one_turn_in_the_members_clone(
    guest, host, workflow, checkout
):
    codex_answering(host, workflow, DONE)

    reply = await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(
            ISSUE_URL,
            "dependencies_closed",
            task={"closed_dependencies": [ISSUE_URL + "5", ISSUE_URL + "6"]},
            chat_instructions=[{"text": "方針変更", "thread_id": "origin-thread"}],
        ),
        work_kind="ticket",
        work_identity=ISSUE_URL,
    )

    assert reply.failure is None
    assert reply.result == {"status": "done", "message": "done"}
    (begin,) = [args for name, args in host.calls if name == "begin_turn"]
    assert [call.arguments for call in host.members] == [
        ["git", "prepare", "--person", "aiko", "--issue-url", ISSUE_URL]
    ]
    assert begin["cwd"] == read_log(workflow)[0]["cwd"] == str(checkout)
    assert received(workflow, "turn/start")[0]["cwd"] == str(checkout)
    prompt = _prompt(workflow)
    assert "dependencies_closed" in prompt
    assert ISSUE_URL + "5" in prompt and ISSUE_URL + "6" in prompt
    assert "方針変更" in prompt and "origin-thread" in prompt
    assert str(checkout) in prompt and "topic" in prompt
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
    guest, host, workflow, trigger_reason, work_type, checkout
):
    codex_answering(host, workflow, DONE)

    reply = await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(PR_URL, trigger_reason),
    )

    assert reply.failure is None
    prompt = _prompt(workflow)
    assert [call.arguments for call in host.members] == [
        ["git", "prepare", "--person", "aiko", "--pr-url", PR_URL]
    ]
    assert received(workflow, "turn/start")[0]["cwd"] == str(checkout)
    assert work_type in prompt


@pytest.mark.asyncio
async def test_grok_continues_chat_work_in_the_pr_checkout(
    guest, host, workflow, checkout
):
    guest.ai_cli("agent", "grok")
    host.tool("grok", grok(workflow, chunk(DONE)))

    reply = await guest.run(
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

    assert reply.failure is None
    assert read_log(workflow)[0]["cwd"] == str(checkout)
    assert host.members[0].arguments[-2:] == ["--pr-url", PR_URL]
    assert received(workflow, "session/new")[0]["cwd"] == str(checkout)
    prompt = json.dumps(received(workflow, "session/prompt"))
    assert "Opened the PR for the thread; report there." in prompt
    assert "pull_request_checks" in prompt


@pytest.mark.asyncio
async def test_a_mention_needs_no_checkout(guest, host, workflow):
    codex_answering(host, workflow, DONE)
    reply = await guest.run(
        "workflows/ticket_driven_workflow",
        invocation=_invocation(ISSUE_URL, work_kind="ticket_mention"),
    )
    assert reply.failure is None
    assert host.members == []
    assert received(workflow, "turn/start")[0]["cwd"] == str(guest.clone)


@pytest.mark.asyncio
async def test_checkout_failure_ends_the_run_before_any_turn(guest, host, workflow):
    host.answer_member(
        ("git", "prepare"),
        {"exit_code": 1, "stdout": "", "stderr": "Error: checkout refused"},
    )
    codex_answering(host, workflow, DONE)
    reply = await guest.run(
        "workflows/ticket_driven_workflow", invocation=_invocation(ISSUE_URL)
    )
    assert reply.failure is not None and "checkout refused" in reply.failure.message
    assert "begin_turn" not in host.names()


@pytest.mark.asyncio
async def test_claude_reads_only_instructions_and_skills_from_the_checkout(
    guest, host, checkout, tmp_path
):
    guest.ai_cli("agent", "claude")
    host.completed = True
    log = tmp_path / "claude.log"
    skills = checkout / ".claude" / "skills"
    skills.mkdir(parents=True)
    (skills.parent / "settings.json").write_text("{}")
    (skills.parent / "hooks").mkdir()
    (checkout / "CLAUDE.md").write_text("@AGENTS.md")
    (checkout / "AGENTS.md").write_text("Instructions")
    host.tool(
        "claude",
        """
import json, pathlib, sys
if "--plugin-dir" in sys.argv:
    plugin = pathlib.Path(sys.argv[sys.argv.index("--plugin-dir") + 1])
    view = {item.name: str(item.resolve()) for item in plugin.iterdir()}
    pathlib.Path("observed.json").write_text(json.dumps(view))
"""
        + stream_tool(
            log, [{"type": "result", "session_id": "session-1", "result": DONE}]
        ),
    )

    for run in ("run-1", "run-2"):
        reply = await guest.run(
            "workflows/ticket_driven_workflow",
            invocation=_invocation(ISSUE_URL),
            run_id=run,
            work_kind="ticket",
            work_identity=ISSUE_URL,
        )
        assert reply.failure is None
        args = argv(log)[-1]
        assert args[args.index("--setting-sources") + 1] == "user"
        assert args[args.index("--add-dir") + 1] == str(checkout)
        assert json.loads(args[args.index("--settings") + 1]) == {
            "env": {"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD": "1"}
        }
        assert json.loads((checkout / "observed.json").read_text()) == {
            "skills": str(skills)
        }
        assert not Path(args[args.index("--plugin-dir") + 1]).exists()
    first, second = argv(log)
    assert "--resume" not in first
    assert second[second.index("--resume") + 1] == "session-1"


@pytest.mark.asyncio
async def test_claude_restarts_when_the_previous_session_is_missing(
    guest, host, checkout, tmp_path
):
    guest.ai_cli("agent", "claude")
    host.completed = True
    log = tmp_path / "claude.log"
    host.tool(
        "claude",
        stream_tool(log, [{"type": "result", "session_id": "old", "result": DONE}]),
    )
    command = "workflows/ticket_driven_workflow"
    work = {
        "invocation": _invocation(
            PR_URL, "pull_request_review", work_kind="pull_request_review"
        ),
        "work_kind": "pull_request_review",
        "work_identity": PR_URL,
    }
    assert (await guest.run(command, **work)).failure is None

    other = checkout.with_name("another-checkout")
    other.mkdir()
    host.answer_member(("git", "prepare"), {"repo_path": str(other), "branch": "topic"})
    host.tool(
        "claude",
        """
import sys
if "--resume" in sys.argv:
    sys.stdin.readline()
    print('{"type":"result","subtype":"error_during_execution","is_error":true}')
    sys.exit(1)
"""
        + stream_tool(log, [{"type": "result", "session_id": "new", "result": DONE}]),
    )
    reply = await guest.run(command, **work, run_id="run-2")
    assert reply.failure is None
    assert [args["cwd"] for name, args in host.calls if name == "begin_turn"] == [
        str(checkout),
        str(other),
        str(other),
    ]
    assert host.conversation().provider_session_id == "new"
    assert "--resume" not in argv(log)[-1]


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
