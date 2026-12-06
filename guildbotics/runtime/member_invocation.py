"""The work a command run does, as the host that starts the run settled it."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True, slots=True)
class ChatSubject:
    """The chat event a chat workflow run answers, in its source thread."""

    service: str
    channel_id: str
    thread_id: str
    event_id: str
    #: The member's own user on the service, whose messages are no input.
    self_user_id: str


@dataclass(frozen=True, slots=True)
class Work:
    """The work a command run does, settled by the host that starts the run.

    ``kind`` and ``identity`` key the member's conversation with each AI CLI
    tool; a ticket is identified by its URL, which is also its subject.
    ``chat`` is the subject of a chat workflow run. Nothing the run passes
    changes any of it.
    """

    kind: str
    identity: str
    chat: ChatSubject | None = None

    def chat_thread(self) -> tuple[str, str]:
        """The channel and thread a chat thread's work is in, as the host
        keyed them; empty for any other work."""
        values = self.identity.split(":", len(_CHAT_IDENTITY) - 1)
        if self.kind != "chat" or len(values) != len(_CHAT_IDENTITY):
            return "", ""
        fields = dict(zip(_CHAT_IDENTITY, values, strict=True))
        return fields["channel_id"], fields["thread_id"]


#: What a chat thread's work is identified by, in order.
_CHAT_IDENTITY = ("service", "self_user_id", "channel_id", "thread_id")
