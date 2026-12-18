"""AI CLI turns, set up the way most command tests need them."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import pytest

from guildbotics.utils.i18n_tool import t
from tests.guildbotics.entry.fake_tools import rpc_tool
from tests.guildbotics.entry.host_double import Guest, HostDouble

#: The attempts a run of :func:`completing` has to record its completion.
COMPLETION_ATTEMPTS = 2


def completing(guest: Guest, name: str) -> None:
    """Install the command ``complete``, whose turn of the command ``name``
    goes on until the run records its completion, as the workflows' do."""
    guest.command(
        "complete",
        "async def main(context):\n"
        "    return await context.invoke(\n"
        f"        {name!r},\n"
        "        agent_execution_context={\n"
        f"            'max_completion_attempts': {COMPLETION_ATTEMPTS}\n"
        "        },\n"
        "    )\n",
    )


#: How a turn of :func:`completing` goes: the provider's first reply, the
#: run's completion as it is checked after each of the provider's turns
#: (``True`` when recorded), and the run's reply -- none when its attempts run
#: out first, empty when its completion came without one.
COMPLETION_CASES = pytest.mark.parametrize(
    ("first", "checks", "answer"),
    [
        pytest.param("first", [False, True], "second", id="continued"),
        pytest.param("first", [True], "first", id="complete"),
        pytest.param("first", [False, False], None, id="out-of-attempts"),
        pytest.param("", [False, True], "second", id="continued-after-no-reply"),
        pytest.param("", [True], "", id="complete-without-a-reply"),
    ],
)


def continuation() -> str:
    """What a turn of :func:`completing` is continued with."""
    return t("commands.workflows.common.agent_continuation", run_id="run-1")


def assert_completing(reply: Any, answer: str | None) -> None:
    """The run of :func:`completing` replied ``answer`` -- nothing for an
    empty one -- or failed out of attempts for none."""
    if answer is None:
        assert reply.failure is not None
        assert reply.failure.type == "CompletionRetryExhausted"
    else:
        assert reply.failure is None and reply.result == (answer or None)


def codex_answering(host: HostDouble, log: Path, *answers: str) -> None:
    """Codex, answering its turns with ``answers`` in turn (the last one from
    then on); each turn starts a process of its own."""
    count = log.with_suffix(".turns")
    host.tool(
        "codex",
        f"""
import json, pathlib, sys
ANSWERS = {list(answers)!r}
count = pathlib.Path({str(count)!r})
turn = int(count.read_text()) if count.exists() else 0
count.write_text(str(turn + 1))
REPLY = ANSWERS[min(turn, len(ANSWERS) - 1)]
"""
        + rpc_tool(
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
                            "threadId": "thread-1",
                            "turnId": "turn-1",
                            "delta": "@ANSWER@",
                        },
                    },
                    {
                        "method": "turn/completed",
                        "params": {
                            "threadId": "thread-1",
                            "turn": {"id": "turn-1", "status": "completed"},
                        },
                    },
                ]
            },
        ).replace(
            "def send(message):\n",
            "def send(message):\n"
            "    message = json.loads(json.dumps(message).replace('\"@ANSWER@\"', "
            "json.dumps(REPLY)))\n",
        ),
    )
