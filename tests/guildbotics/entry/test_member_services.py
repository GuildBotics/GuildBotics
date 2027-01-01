"""What a command reaches through the member's own commands, which the host
runs for it through the command's window: the member's chat, tickets and
code host, and the chat judgment that may answer a chat event without an
agent."""

from __future__ import annotations

import json
import threading
from collections.abc import Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

import pytest

from guildbotics.intelligences.decisions.chat_policy import QUESTIONS
from guildbotics.runtime.member_invocation import ChatSubject, Work
from guildbotics.runtime.workflow_invocation import ChatTurn, WorkflowInvocation
from tests.guildbotics.entry.fake_tools import received, rpc_tool
from tests.guildbotics.entry.host_double import Gone, Refused

TICKET = "local://tickets/acme/team/demo/T-1"
PULL = "local://code/acme/team/demo/pulls/3"
REPOSITORY = "local://code/acme/team/demo"
ATTEMPT = f"{REPOSITORY}/jobs/att_01ARZ3NDEKTSV4RRFFQ69G5FAV"
LOG_PAGE = {"items": [{"log": "tail", "truncated": True}], "continuation": None}
ATTEMPT_PAGE = {
    "items": [{"url": ATTEMPT, "conclusion": "success"}],
    "continuation": "c2",
}
SERVICES = """
from dataclasses import asdict


async def main(context):
    chat = context.get_chat_service()
    tickets = context.get_ticket_service()
    code = context.get_code_hosting_service()
    return {call}
"""
POSTED = {
    "channel_id": "C1",
    "message_id": "2.0",
    "thread_id": "1.0",
    "occurred_at": "2026-10-01T00:00:02+00:00",
}
PAGE = {"items": [{"id": "comment-1", "body": "hello"}], "continuation": "c2"}


def _read(group: str, resource: str, subject: str, params: str = "{}", more=""):
    return [
        group,
        "read",
        "--person",
        "aiko",
        "--resource",
        resource,
        "--subject",
        subject,
        "--params",
        params,
        "--continuation",
        more,
        "--format",
        "json",
    ]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("call", "answer", "result", "arguments", "stdin"),
    [
        (
            'await chat.resolve_channel_id("general")',
            {"channel_id": "C1"},
            "C1",
            ["chat", "resolve-channel", "--channel-name", "general"],
            "",
        ),
        (
            'await chat.resolve_channel_id("general")',
            {"channel_id": ""},
            None,
            ["chat", "resolve-channel", "--channel-name", "general"],
            "",
        ),
        (
            'asdict(await chat.post_message("C1", "hello"))',
            POSTED,
            {**POSTED, "occurred_at": "2026-10-01T00:00:02Z"},
            ["chat", "post", "--channel-id", "C1", "--content-stdin"],
            "hello",
        ),
        (
            'asdict(await chat.post_message("C1", "hello", thread_id="1.0"))',
            POSTED,
            {**POSTED, "occurred_at": "2026-10-01T00:00:02Z"},
            [
                "chat",
                "reply",
                "--thread-id",
                "1.0",
                "--channel-id",
                "C1",
                "--content-stdin",
            ],
            "hello",
        ),
        (
            "(await tickets.read("
            f'"ticket_comments", "{TICKET}", parameters={{"page_size": 10}},'
            ' continuation="c1")).model_dump()',
            PAGE,
            PAGE,
            _read("ticket", "ticket_comments", TICKET, '{"page_size": 10}', "c1"),
            "",
        ),
        (
            f'(await code.read("pull_request_comments", "{PULL}")).model_dump()',
            PAGE,
            PAGE,
            _read("pr", "pull_request_comments", PULL),
            "",
        ),
        (
            f'(await code.read("ci_attempts", "{REPOSITORY}", '
            'parameters={"job": "test"}, continuation="c1")).model_dump()',
            ATTEMPT_PAGE,
            ATTEMPT_PAGE,
            _read("repo-info", "ci_attempts", REPOSITORY, '{"job": "test"}', "c1"),
            "",
        ),
        (
            f'(await code.read("ci_job_log", "{ATTEMPT}", '
            'parameters={"log_tail_bytes": 4})).model_dump()',
            LOG_PAGE,
            LOG_PAGE,
            _read("repo-info", "ci_job_log", ATTEMPT, '{"log_tail_bytes": 4}'),
            "",
        ),
        (
            f'(await code.read("dependency_alerts", "{REPOSITORY}")).model_dump()',
            PAGE,
            PAGE,
            _read("repo-info", "dependency_alerts", REPOSITORY),
            "",
        ),
    ],
)
async def test_a_service_is_the_members_command_of_it(
    guest, host, call, answer, result, arguments, stdin
):
    guest.command("use", SERVICES.format(call=call))
    host.answer_member((arguments[0],), answer)

    reply = await guest.run("use")

    assert reply.failure is None and reply.result == result
    (run,) = host.members
    chat = arguments[0] == "chat"
    assert run.arguments == (
        [*arguments, "--person", "aiko", "--format", "json"] if chat else arguments
    )
    assert run.stdin == stdin


@pytest.mark.asyncio
@pytest.mark.parametrize("exit_code,stderr", [(0, ""), (1, "Write refused.")])
async def test_a_script_requests_one_ticket_and_receives_the_result(
    guest, host, exit_code, stderr
):
    guest.command(
        "report",
        """
async def main(context):
    member = context.get_member_service()
    result = await member.run("ticket", "create", "--tracker", "testing/demo",
                              "--title", "Report", "--human-approved", stdin=context.pipe)
    return result.stderr if result.exit_code else result.stdout
""",
    )
    host.answer_member(
        ("ticket", "create"),
        {
            "exit_code": exit_code,
            "stdout": "" if exit_code else TICKET,
            "stderr": stderr,
        },
    )
    reply = await guest.run("report", pipe="本文")
    assert reply.failure is None and reply.result == (stderr or TICKET)
    (run,) = host.members
    assert run.arguments == [
        "ticket",
        "create",
        "--tracker",
        "testing/demo",
        "--title",
        "Report",
        "--human-approved",
        "--person",
        guest.person_id,
        "--content-stdin",
    ]
    assert run.stdin == "本文"


@pytest.mark.asyncio
@pytest.mark.parametrize("category", ["", "refused", "conflict", "unavailable"])
async def test_a_script_can_distinguish_registered_operation_outcomes(
    guest, host, category
):
    guest.command(
        "remember",
        """
from guildbotics.runtime.member_service import HostCallError

async def main(context):
    try:
        return await context.get_member_service().registered(
            "save", repository="testing/demo", revision=1, value={"last": 7}
        )
    except HostCallError as error:
        return [error.category, str(error)]
""",
    )

    def save(arguments):
        if category == "unavailable":
            raise Gone()
        if category:
            raise Refused("Cannot save.", category)
        return {"revision": 2}

    host.on("registered", save)
    reply = await guest.run("remember")
    assert reply.failure is None
    if category:
        assert reply.result[0] == category
        if category != "unavailable":
            assert reply.result[1] == "Cannot save."
    else:
        assert reply.result == {"revision": 2}
    assert [args for call, args in host.calls if call == "registered"] == [
        {
            "operation": "save",
            "arguments": {
                "repository": "testing/demo",
                "revision": 1,
                "value": {"last": 7},
            },
        }
    ]


def _refuse(arguments: dict[str, Any]) -> None:
    raise Refused("The grant does not allow it.")


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("call", "answer", "failure", "message", "asked"),
    [
        # What a member command reports is the service's failure, fit for
        # the user; anything else it says is not.
        (
            'await chat.post_message("C1", "hello")',
            {"exit_code": 1, "stdout": "", "stderr": "Error: Channel not found.\n"},
            "ServiceError",
            "Channel not found.",
            True,
        ),
        (
            f'await code.read("pull_requests", "{PULL}")',
            {"exit_code": 1, "stdout": "", "stderr": "Error: Not found."},
            "ServiceError",
            "Not found.",
            True,
        ),
        (
            'await chat.resolve_channel_id("general")',
            {"exit_code": 1, "stdout": "", "stderr": "Traceback (most recent call)"},
            "MemberCommandError",
            "Traceback (most recent call)",
            True,
        ),
        (
            'await chat.resolve_channel_id("general")',
            {"exit_code": 2, "stdout": "", "stderr": ""},
            "MemberCommandError",
            "The member command exited with 2.",
            True,
        ),
        (
            'await chat.resolve_channel_id("general")',
            _refuse,
            "HostCallError",
            "",
            True,
        ),
        # A page is its items and continuation, nothing more.
        (
            f'await tickets.read("ticket_comments", "{TICKET}")',
            {**PAGE, "target": {"kind": "ticket", "url": TICKET}},
            "ValidationError",
            "target",
            True,
        ),
        # A resource no member command reads is not asked for.
        (
            f'await tickets.read("issue_timeline", "{TICKET}")',
            {},
            "ServiceError",
            "",
            False,
        ),
    ],
)
async def test_a_services_failure_is_what_the_member_command_reported(
    guest, host, call, answer, failure, message, asked
):
    guest.command("use", SERVICES.format(call=call))
    if callable(answer):
        host.on("member", answer)
    else:
        host.answer_member((), answer)

    reply = await guest.run("use")

    assert reply.failure is not None and reply.failure.type == failure
    assert message in reply.failure.message
    assert ("member" in host.names()) is asked


# -- the chat judgment ---------------------------------------------------------

#: The message positions of the thread the judgment ran on, and its snapshot.
SNAPSHOT = [{"message_id": "M1", "occurred_at": "2026-11-05T00:00:00Z", "text": "hi"}]


def judgment(reaction: str = "none", **truths: str) -> dict[str, Any]:
    """Jev's answers: each question false, the context sufficient, then
    ``truths``; and ``reaction``."""
    values = {key: "false" for key, q in QUESTIONS.items() if q.type == "noul"}
    values["context_sufficient"] = "true"
    values.update(truths)
    answers: dict[str, Any] = {
        key: {"type": "noul", "noul": 0.9 if value == "true" else 0.1}
        for key, value in values.items()
    }
    criteria = QUESTIONS["reaction"].criteria
    answers["reaction"] = {
        "type": "choice",
        "probabilities": {c: 0.6 if c == reaction else 0.1 for c in criteria},
        "choice": reaction,
        "confidence": 0.6,
    }
    return {"answers": answers, "model": "jev-1"}


@pytest.fixture
def jev() -> Iterator[dict[str, Any]]:
    """Jev's gateway: what it answers (``answer``), at ``url``."""
    served: dict[str, Any] = {}

    class Gateway(BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            self.rfile.read(int(self.headers["Content-Length"]))
            body = json.dumps(served["answer"]).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, format: str, *args: Any) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Gateway)
    thread = threading.Thread(
        target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
    )
    thread.start()
    served["url"] = f"http://127.0.0.1:{server.server_address[1]}"
    yield served
    server.shutdown()
    server.server_close()


def chat_turn(**prompt: Any) -> WorkflowInvocation:
    """The chat workflow run the host started for the event ``E1``."""
    turn = ChatTurn(
        attempt=1,
        subject=ChatSubject("local", "C1", "T1", "E1", "local-aiko"),
        message_id="M1",
        context_cursor="cursor-1",
        effort="default",
        prompt={
            "unprocessed_messages": [{"content": "hi", "author": "owner"}],
            "chat_participation": "strict",
            "previous_thread_context": {"thread_topic": ""},
            "thread_context": [],
            "thread_context_complete": True,
            "source_cursor": "2026-11-05T00:00:00.000000Z M1",
            "source_snapshot": SNAPSHOT,
            "event_ids": ["E1"],
            **prompt,
        },
    )
    return WorkflowInvocation(
        command="workflows/chat_conversation_workflow",
        person_id="aiko",
        source="event_queue",
        trigger_type="chat",
        payload=turn.model_dump(),
        run_id="run-1",
        work=Work(kind="chat", identity="local:C1:T1"),
    )


def judging(guest, host, tmp_path: Path, jev: dict[str, Any], answers) -> Path:
    """The member's chat workflow, judging on Jev with ``answers`` and
    responding on Codex; the thread as the snapshot left it."""
    log = tmp_path / "codex.log"
    note = {"threadId": "thread-1", "turnId": "turn-1"}
    host.tool(
        "codex",
        rpc_tool(
            log,
            {
                "account/read": {"result": {"account": {"type": "chatgpt"}}},
                "thread/start": {"result": {"thread": {"id": "thread-1"}}},
                "thread/resume": {"result": {"thread": {"id": "thread-1"}}},
                "turn/start": {"result": {"turn": {"id": "turn-1"}}},
            },
            {
                "turn/start": [
                    {
                        "method": "item/agentMessage/delta",
                        "params": {
                            **note,
                            "delta": '{"status": "done", "message": "Replied."}',
                        },
                    },
                    {
                        "method": "turn/completed",
                        "params": {
                            **note,
                            "turn": {"id": "turn-1", "status": "completed"},
                        },
                    },
                ]
            },
        ),
    )
    jev["answer"] = answers
    guest.brains["chat_decision"] = {"kind": "jev", "slot": "jev-latest"}
    guest.inference_urls["jev"] = jev["url"]
    guest.inference_keys["jev"] = "jev-key"
    guest.ai_cli("agent", "codex", effort={"high": {"effort": "high"}})
    guest.command(
        "functions/handle_chat_event",
        "---\nbrain: agent\n---\nAnswer the thread.\n",
        suffix=".md",
    )
    guest.clone_paths = {"aiko": str(guest.workspace)}
    host.answer_member(("chat",), {})
    host.answer_member(("chat", "updates"), {"status": "up_to_date"})
    host.answer_member(("chat", "inspect"), {"messages": SNAPSHOT, "next_cursor": ""})
    host.completed = True
    return log


def chat_commands(host) -> list[str]:
    return [" ".join(run.arguments[:2]) for run in host.members]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("reaction", "fast"),
    [("none", "chat noop"), ("ack", "chat reaction")],
)
async def test_a_chat_event_needing_no_agent_is_completed_without_one(
    guest, host, tmp_path, jev, reaction, fast
):
    """The judgment acts only on the thread it judged, rechecked around
    each step, and completes the run through the member's completion gate."""
    log = judging(guest, host, tmp_path, jev, judgment(reaction))

    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is None
    assert received(log, "turn/start") == []
    assert chat_commands(host) == [
        "chat updates",
        "chat inspect",
        "chat updates",
        fast,
        "chat updates",
        "chat complete",
    ]
    acted = host.members[3].arguments
    if reaction != "none":
        assert acted[acted.index("--message-id") + 1] == "M1"
        assert acted[acted.index("--reaction") + 1] == reaction
    assert all(run.arguments[-2:] == ["--person", "aiko"] for run in host.members)
    assert host.names()[-2:] == ["require_completion", "record_completed"]


@pytest.mark.asyncio
async def test_a_chat_event_needing_work_is_answered_by_the_agent_at_more_effort(
    guest, host, tmp_path, jev
):
    log = judging(
        guest, host, tmp_path, jev, judgment(pending_request="true", work_files="true")
    )
    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(unexpected="raw"),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is None
    (response,) = received(log, "turn/start")
    assert response["effort"] == "high"
    assert host.members == []
    # The judgment's input is the frozen batch the host selected, recorded
    # before the decision, which the response then adopts the effort of.
    stored = [args["payload"] for name, args in host.calls if name == "required_io"]
    state = stored[0]["input"]["state"]
    assert "unexpected" not in state and "source_snapshot" not in state
    assert state["reaction_target"] == "M1"
    assert state["member"] == {"person_id": "aiko"}
    prompt = response["input"][0]["text"]
    for excluded in (
        "handoff_candidates",
        "handoffs",
    ):
        assert excluded not in prompt and excluded not in json.dumps(state)
    assert stored[-1]["selection"]["response_effort"] == "high"
    assert stored[-1]["adopt_response_effort"] is True
    (evaluated,) = [args for name, args in host.calls if name == "decision_evaluated"]
    assert evaluated["payload"]["route"] == "agent"


@pytest.mark.asyncio
async def test_the_agent_is_told_people_by_name_first_and_when_it_goes_on(
    guest, host, tmp_path, jev
):
    """The agent reads who wrote and who is mentioned, without the accounts
    behind them, in its first input and in the one that continues it."""
    log = judging(guest, host, tmp_path, jev, judgment(pending_request="true"))
    # The bundled prompt, as a run gets it.
    del guest.commands["functions/handle_chat_event"]
    host.complete_after(False, True)

    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(
            unprocessed_messages=[{"content": "@aiko ask @yuki", "author": "owner"}],
        ),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is None
    first, continued = (
        turn["input"][0]["text"] for turn in received(log, "turn/start")
    )
    assert "@aiko ask @yuki" in first and '"author": "owner"' in first
    assert "participant_labels" not in first + continued
    # The member's own account comes with the run, for the host's use.
    assert "local-aiko" not in first + continued


@pytest.mark.asyncio
async def test_a_response_that_never_completes_is_reported_to_the_run(
    guest, host, tmp_path, jev
):
    """Each attempt of the response that ends without the run's completion
    is recorded on the run, up to the attempts the workflow allows."""
    log = judging(guest, host, tmp_path, jev, judgment(pending_request="true"))
    host.completed = False

    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is not None
    assert reply.failure.type == "CompletionRetryExhausted"
    missing = [args for name, args in host.calls if name == "record_completion_missing"]
    assert [(each["attempt"], each["max_attempts"]) for each in missing] == [
        (1, 2),
        (2, 2),
    ]
    assert len(received(log, "turn/start")) == 2


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "change",
    [
        "updates stale",
        "thread changed",
        "page repeated",
        "outcome failed",
        "completion failed",
    ],
)
async def test_an_unconfirmed_judgment_leaves_the_event_pending(
    guest, host, tmp_path, jev, change
):
    """What the judgment cannot confirm -- the chat moved on, the thread is
    not the one judged, the member's completion did not go through -- leaves
    the event to be judged again, and never starts an agent."""
    log = judging(guest, host, tmp_path, jev, judgment())
    if change == "updates stale":
        host.answer_member(("chat", "updates"), {"status": "unavailable"})
    elif change == "thread changed":
        edited = [{**SNAPSHOT[0], "text": "edited"}]
        host.answer_member(("chat", "inspect"), {"messages": edited})
    elif change == "page repeated":
        host.answer_member(
            ("chat", "inspect"), {"messages": SNAPSHOT, "next_cursor": "page-2"}
        )
    elif change == "outcome failed":
        failed = {"exit_code": 1, "stdout": "", "stderr": "Error: Not posted."}
        host.answer_member(("chat", "noop"), failed)
    else:
        host.completed = False

    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is not None and reply.failure.type == "JudgmentIncomplete"
    assert received(log, "turn/start") == []
    assert "record_completed" not in host.names()
    if change in ("updates stale", "thread changed", "page repeated"):
        assert "chat noop" not in chat_commands(host)
    if change != "completion failed":
        assert "chat complete" not in chat_commands(host)


@pytest.mark.asyncio
async def test_a_long_thread_is_compared_by_its_pages_and_bounded_history(
    guest, host, tmp_path, jev
):
    """The thread is read page by page; of what precedes the event only the
    last hundred messages are compared, as the snapshot holds."""
    messages = [
        {"message_id": f"M{i:03}", "occurred_at": "2026-11-05T00:00:00Z", "text": ""}
        for i in range(1, 151)
    ]
    judging(guest, host, tmp_path, jev, judgment())

    def page(arguments: list[str], _stdin: str) -> dict[str, Any]:
        second = "--cursor" in arguments
        rows = messages[100:] if second else messages[:100]
        return {"messages": rows, "next_cursor": "" if second else "page-2"}

    host.answer_member(("chat", "inspect"), page)

    reply = await guest.run(
        "workflows/chat_conversation_workflow",
        invocation=chat_turn(
            source_cursor="2026-11-05T00:00:00.000000Z M150",
            source_snapshot=messages[49:],
        ),
        work_kind="chat",
        work_identity="local:C1:T1",
    )

    assert reply.failure is None
    inspected = [run.arguments for run in host.members if run.arguments[1] == "inspect"]
    assert len(inspected) == 2 and "--cursor" not in inspected[0]
    assert inspected[1][inspected[1].index("--cursor") + 1] == "page-2"
    assert "record_completed" in host.names()
