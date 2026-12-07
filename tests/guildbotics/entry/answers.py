"""AI CLI turns, set up the way most command tests need them."""

from __future__ import annotations

from pathlib import Path

from tests.guildbotics.entry.fake_tools import rpc_tool
from tests.guildbotics.entry.host_double import HostDouble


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
