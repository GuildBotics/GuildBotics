"""Combine a ticket's resources into a complete inspection, without inference."""

from typing import Any

from guildbotics.commands.repository import RepositoryReader, display

COMMAND_METADATA = {
    "description": {
        "en": "Inspect a ticket, its author, its comments, its progress, its related tickets, its attachments, and the pull requests that refer to it.",
        "ja": "チケットの本文・作者・コメント・進行状況・関係するチケット・添付と、参照している PR を確認します。",
    },
    "read_only": True,
}


async def main(context: Any, url: str) -> str:
    reader = RepositoryReader(context, url)
    result = await reader.one("tickets")
    result["comments"] = await reader.read("ticket_comments")
    result["attachments"] = await reader.read("ticket_attachments")
    result["linked_pull_request_candidates"] = list(
        {
            pull["url"]: pull for pull in await reader.read("ticket_pull_requests")
        }.values()
    )
    return display(result)
