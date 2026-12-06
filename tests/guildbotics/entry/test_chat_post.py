"""``workflows/chat_post_command``: run a command and post what it said to
the member's chat, through the member's chat commands."""

from __future__ import annotations

from typing import Any

import pytest


class Chat:
    """The member's chat as its commands answer: ``dev-chat`` exists, and
    posting to ``../etc`` is refused."""

    def __init__(self, host) -> None:
        self.posts: list[tuple[str, str]] = []
        host.answer_member(("chat", "resolve-channel"), self._resolve)
        host.answer_member(("chat", "post"), self._post)

    def _resolve(self, arguments: list[str], _stdin: str) -> Any:
        name = arguments[arguments.index("--channel-name") + 1]
        if name == "../etc":
            return {
                "exit_code": 1,
                "stdout": "",
                "stderr": "Error: Unsupported local chat channel\n",
            }
        return {"channel_id": "dev-chat" if name.lstrip("#") == "dev-chat" else ""}

    def _post(self, arguments: list[str], stdin: str) -> Any:
        channel = arguments[arguments.index("--channel-id") + 1]
        if channel == "../etc":
            return {
                "exit_code": 1,
                "stdout": "",
                "stderr": "Error: Unsupported local chat channel\n",
            }
        self.posts.append((channel, stdin))
        return {
            "channel_id": channel,
            "message_id": "m1",
            "thread_id": "m1",
            "occurred_at": "2026-12-07T00:00:00+00:00",
        }


@pytest.fixture
def chat(guest, host) -> Chat:
    guest.command("summary", "def main(query=''):\n    return query or 'daily'\n")
    guest.command("silent", "def main():\n    return None\n")
    return Chat(host)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("channel", "command", "posted"),
    [
        ("channel_id=dev-chat", "command=summary", "daily"),
        ("channel_name=#dev-chat", 'command=summary query="Open AI"', "Open AI"),
    ],
)
async def test_the_commands_output_is_posted_to_the_channel(
    guest, chat, channel, command, posted
):
    reply = await guest.run("workflows/chat_post_command", channel, command)

    assert reply.failure is None
    assert reply.result == posted
    assert chat.posts == [("dev-chat", posted)]


@pytest.mark.asyncio
async def test_an_empty_output_posts_nothing(guest, chat):
    reply = await guest.run(
        "workflows/chat_post_command", "channel_id=dev-chat", "command=silent"
    )

    assert reply.failure is None
    assert chat.posts == []


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("arguments", "message"),
    [
        (["command=summary"], "channel_id or channel_name is required"),
        (
            ["channel_name=missing", "command=summary"],
            "Chat channel was not found: missing",
        ),
        (["channel_id=dev-chat", 'command=summary "OpenAI'], "Invalid command syntax"),
        (["channel_id=dev-chat", "command=  "], "A command to post is required"),
        (["channel_id=../etc", "command=summary"], "Unsupported local chat channel"),
        (["channel_name=../etc", "command=summary"], "Unsupported local chat channel"),
    ],
)
async def test_a_post_that_cannot_be_made_fails_the_command(
    guest, chat, arguments, message
):
    reply = await guest.run("workflows/chat_post_command", *arguments)

    assert reply.failure is not None
    assert reply.failure.command
    assert message in reply.failure.message
    assert chat.posts == []
