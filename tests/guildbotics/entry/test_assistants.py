"""The Desktop assistants and diagnostics, as the bundled commands the host
runs for them: what reaches the member's agent or model, and what the
command answers."""

from __future__ import annotations

import json
from typing import Any

import pytest

from tests.guildbotics.entry.answers import codex_answering
from tests.guildbotics.entry.fake_tools import received

PYTHON_SOURCE = "def main(context):\n    return 'new'\n"
CURRENT_SOURCE = "def main(context):\n    return 'old'\n"
AVAILABLE = [
    {
        "command": "ocr/extract-text",
        "format": "python",
        "relative_path": "ocr/extract-text.py",
        "content": "def main(context):\n    return context.pipe\n",
    }
]
_CREATE = {"mode": "create", "command": "", "format": None, "current_content": ""}


def _request(**overrides: Any) -> dict[str, Any]:
    return {
        "mode": "edit",
        "command": "reports/weekly",
        "format": "python",
        "current_content": CURRENT_SOURCE,
        "instruction": "Return the current week.",
        "available_commands": AVAILABLE,
        **overrides,
    }


def _change(**fields: Any) -> dict[str, Any]:
    return {
        "operation": "update",
        "command": "reports/weekly",
        "format": "python",
        "content": PYTHON_SOURCE,
        **fields,
    }


def _proposal(*changes: dict[str, Any]) -> str:
    return json.dumps(
        {
            "action": "propose_changes",
            "message": "Review the proposed changes.",
            "changes": list(changes),
        }
    )


def _answer(message: str) -> str:
    return json.dumps({"action": "answer", "message": message, "changes": []})


@pytest.fixture
def agent(guest, host, tmp_path):
    """The member's agent: Codex, answering in turn what the test says."""
    guest.ai_cli("agent", "codex")
    log = tmp_path / "codex.log"

    def answering(*answers: str) -> Any:
        codex_answering(host, log, *answers)
        return log

    return answering


def _messages(log) -> list[str]:
    """What each turn was sent, past the member transport's preamble."""
    return [turn["input"][0]["text"] for turn in received(log, "turn/start")]


async def _author(guest, **request: Any):
    return await guest.run(
        "assistants/author_command",
        pipe=json.dumps(_request(**request), ensure_ascii=False),
    )


@pytest.mark.asyncio
async def test_authoring_sends_its_scope_in_one_read_only_turn(guest, host, agent):
    log = agent(_proposal(_change()))

    reply = await _author(guest)

    assert reply.failure is None
    assert reply.result["changes"] == [_change()]
    (message,) = _messages(log)
    scope = json.dumps(
        {
            **_request(),
            "allowed_operations": {
                "update_current_command": True,
                "create_shared_commands": True,
                "delete_commands": False,
                "change_current_command_format": False,
                "modify_platform_code": False,
            },
        },
        ensure_ascii=False,
    )
    assert scope in message
    (begin,) = [args for name, args in host.calls if name == "begin_turn"]
    assert begin["cwd"] == guest.workspace.as_posix()


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("answers", "request_fields", "turns"),
    [
        # An answer proposes nothing, and nothing is validated.
        ([_answer("現在の許可範囲で実現可能です。")], {}, 1),
        # A proposal may create the primary command and its helpers.
        (
            [
                _proposal(
                    _change(operation="create", command="translate-file-aware"),
                    _change(operation="create", command="helpers/find-path"),
                )
            ],
            _CREATE,
            1,
        ),
        # A proposal that changes nothing can be corrected to an answer.
        (
            [
                _proposal(_change(content=CURRENT_SOURCE)),
                _answer("No source change was requested."),
            ],
            {},
            2,
        ),
    ],
)
async def test_authoring_answers_or_proposes_in_scope(
    guest, agent, answers, request_fields, turns
):
    log = agent(*answers)

    reply = await _author(guest, **request_fields)

    assert reply.failure is None
    assert reply.result == json.loads(answers[-1])
    assert len(_messages(log)) == turns


@pytest.mark.asyncio
async def test_an_invalid_proposal_is_sent_back_once_in_the_same_conversation(
    guest, host, agent
):
    invalid = _change(
        operation="create",
        command="polish-email",
        format="markdown",
        content="---\nargs:\n  - name: text\n---\nPolish the text.\n",
    )
    corrected = {
        **invalid,
        "content": "---\nbrain: default\ninputs:\n  message: required\n---\nPolish.\n",
    }
    log = agent(_proposal(invalid), _proposal(corrected))

    reply = await _author(guest, **_CREATE, instruction="Polish input email text.")

    assert reply.result["changes"] == [corrected]
    _, correction = _messages(log)
    assert '"original_instruction": "Polish input email text."' in correction
    assert '"validation_error": "Command \'args\' must be a mapping."' in correction
    # The correction resumes the first turn's session.
    _, resumed = [args for name, args in host.calls if name == "resolve"]
    assert resumed["policy"] == "auto"
    assert len(received(log, "thread/resume")) == 1


@pytest.mark.asyncio
async def test_a_second_invalid_proposal_fails_the_command(guest, agent):
    log = agent(_proposal(_change(command="another-command")))

    reply = await _author(guest)

    assert reply.failure is not None
    assert reply.failure.type == "CommandValidationError"
    assert "currently edited command" in reply.failure.message
    assert len(_messages(log)) == 2


@pytest.mark.asyncio
async def test_troubleshooting_is_one_resumable_turn_about_the_question(
    guest, host, agent
):
    answer = {"message": "The token expired.", "trace_ids": ["abc123"]}
    log = agent(json.dumps(answer))
    question = {
        "question": "Why did this fail?",
        "focus": {"view": "trace", "trace_id": "abc123"},
        "directories": {"diagnostics": "/workspace/.guildbotics/local/run"},
    }

    reply = await guest.run("assistants/troubleshoot", pipe=json.dumps(question))

    assert reply.result == answer
    (message,) = _messages(log)
    assert json.dumps(question) in message
    (resolve,) = [args for name, args in host.calls if name == "resolve"]
    assert resolve["policy"] == "auto"


@pytest.mark.asyncio
async def test_the_cli_check_is_one_turn_and_says_how_the_tool_failed(
    guest, host, agent, tmp_path
):
    log = agent("OK")

    reply = await guest.run("diagnostics/cli_agent", pipe="ignored")

    assert reply.text_output == "OK"
    assert len(_messages(log)) == 1
    host.tool("codex", "import sys\nsys.stderr.write('login required')\nsys.exit(2)\n")

    failed = await guest.run("diagnostics/cli_agent")

    assert failed.failure is not None
    assert failed.failure.cli_agent == "agent"
    assert failed.failure.cli_agent_result is not None


@pytest.mark.asyncio
async def test_the_llm_check_asks_the_members_model_one_minimal_request(guest, gateway):
    gateway.answers = [
        json.dumps({"content": " OK ", "author": "aiko", "author_type": "AI"})
    ]

    reply = await guest.run("diagnostics/llm", pipe="ignored")

    assert reply.result == "OK"
    (request,) = gateway.requests
    assert "Reply with exactly OK." in request.prompt()
    assert "diagnostics" in request.prompt()
