"""The bundled inspections a member runs
(``python -P -m guildbotics.guest.entry repository/issue_inspect url=...``):
they read every page through the member's read commands, combine them, keep
the evidence, and fail rather than answer with a gap."""

from __future__ import annotations

import json
from typing import Any

import pytest

from guildbotics.runtime.resources import MAX_LOG_TAIL_BYTES
from guildbotics.utils.process_limits import STREAM_READ_LIMIT
from guildbotics.utils.i18n_tool import t

TICKET_URL = "https://tickets.example.com/browse/OPS-7"
PR_URL = "https://code.example.com/org/repo/pull/7"


def page(*items: Any, continuation: str | None = None) -> dict[str, Any]:
    return {"items": list(items), "continuation": continuation}


def _linked(url: str, title: str = "Fix") -> dict[str, Any]:
    return {
        "url": url,
        "label": "#9",
        "title": title,
        "state": "closed",
        "merged": True,
    }


class Pages:
    """The pages each resource reads, in turn, as the member's read commands
    answer them; a ``str`` is a failure the command reported."""

    def __init__(self, host, pages: dict[str, list[Any]]) -> None:
        self.pages = pages
        self.reads: list[dict[str, str]] = []
        for group in ("ticket", "pr", "repo-info"):
            host.answer_member((group, "read"), self._read)

    def _read(self, arguments: list[str], _stdin: str) -> Any:
        options = dict(zip(arguments[2::2], arguments[3::2], strict=True))
        self.reads.append({"group": arguments[0], **options})
        answer = self.pages[options["--resource"]].pop(0)
        if isinstance(answer, str):
            return {"exit_code": 1, "stdout": "", "stderr": f"Error: {answer}\n"}
        return answer

    def resources(self) -> list[tuple[str, str, str]]:
        return [
            (read["group"], read["--resource"], read["--subject"])
            for read in self.reads
        ]


@pytest.mark.asyncio
async def test_an_issue_joins_every_page_and_keeps_one_candidate_per_url(guest, host):
    linked = _linked("https://code.example.com/org/repo/pull/9")
    other = _linked("https://code.example.com/org/repo/pull/10", "Other")
    pages = Pages(
        host,
        {
            "tickets": [
                page(
                    {
                        "title": "Ticket",
                        "labels": ["bug"],
                        "assignee": {"name": "aiko", "assigned_at": "2026-11-18"},
                        "author": "yuki-service",
                    }
                )
            ],
            "ticket_comments": [
                page({"id": "1"}, continuation="comments-2"),
                page({"id": "2"}),
            ],
            "ticket_attachments": [
                page({"id": "a1"}, continuation="attachments-2"),
                page(
                    {
                        "id": "a2",
                        "name": "notes.csv",
                        "media_type": "application/octet-stream",
                    }
                ),
            ],
            "ticket_pull_requests": [
                page(linked, other, continuation="prs-2"),
                page({**linked, "title": "Fix, read again"}),
            ],
        },
    )

    reply = await guest.run("repository/issue_inspect", f"url={TICKET_URL}")

    result = json.loads(reply.text_output)
    assert result["author"] == "yuki-service"
    assert result["comments"] == [{"id": "1"}, {"id": "2"}]
    assert result["attachments"] == [
        {"id": "a1"},
        {"id": "a2", "name": "notes.csv", "media_type": "application/octet-stream"},
    ]
    assert result["labels"] == ["bug"]
    assert result["assignee"]["name"] == "aiko"
    assert result["linked_pull_request_candidates"] == [
        {**linked, "title": "Fix, read again"},
        other,
    ]
    assert [resource for _, resource, _ in pages.resources()] == [
        "tickets",
        "ticket_comments",
        "ticket_comments",
        "ticket_attachments",
        "ticket_attachments",
        "ticket_pull_requests",
        "ticket_pull_requests",
    ]
    assert {subject for _, _, subject in pages.resources()} == {TICKET_URL}
    assert [read["--continuation"] for read in pages.reads[1:3]] == ["", "comments-2"]
    assert all(read["--person"] == "aiko" for read in pages.reads)


@pytest.mark.asyncio
async def test_a_pull_request_combines_every_page_of_feedback_and_its_diff(guest, host):
    readiness = {"required_checks": "running"}
    pages = Pages(
        host,
        {
            "pull_requests": [page({"changed_files": 2, "head_repo": "fork/repo"})],
            "pull_request_readiness": [page(readiness)],
            "pull_request_comments": [
                page({"id": "1"}, continuation="more"),
                page({"id": "2"}),
            ],
            "pull_request_reviews": [
                page({"verdict": "comment"}, continuation="more"),
                page({"verdict": "approve"}),
            ],
            "pull_request_threads": [
                page(
                    {
                        "id": "thread1",
                        "resolved": True,
                        "outdated": True,
                        "comments": [
                            {"id": "10", "reply_to_id": None},
                            {"id": "11", "reply_to_id": "10"},
                        ],
                    },
                    continuation="more",
                ),
                page(
                    {
                        "id": "thread2",
                        "resolved": False,
                        "outdated": False,
                        "comments": [],
                    }
                ),
            ],
            "pull_request_files": [
                page(
                    {
                        "path": "a",
                        "patch_complete": True,
                        "commentable_lines": [{"line": 1, "side": "RIGHT"}],
                    },
                    continuation="more",
                ),
                page({"path": "binary", "patch": None, "patch_complete": False}),
            ],
        },
    )

    reply = await guest.run(
        "repository/pr_inspect",
        f"url={PR_URL}",
        "include_comments=true",
        "include_diff=true",
    )

    result = json.loads(reply.text_output)
    assert result["checks"] == readiness
    assert result["diff_complete"] is False
    assert len(result["conversation_comments"]) == len(result["review_summaries"]) == 2
    assert len(result["files"]) == 2
    thread, empty = result["review_threads"]
    assert thread["resolved"] and thread["outdated"] and thread["replyable"]
    assert thread["reply_target_id"] == "10"
    assert len(thread["comments"]) == 2
    assert not empty["replyable"]
    assert empty["reply_target_id"] is None
    assert {subject for _, _, subject in pages.resources()} == {PR_URL}
    assert {
        read["--params"]
        for read in pages.reads
        if read["--resource"] == "pull_request_files"
    } == {'{"page_size": 5}'}


@pytest.mark.asyncio
@pytest.mark.parametrize("required_checks", ["passed", "running", "failed"])
async def test_checks_show_what_the_host_answered_verbatim(
    guest, host, required_checks
):
    readiness = {
        "required_checks": required_checks,
        "head_sha": "head",
        "checks": [{"name": "gate", "details": "Conflicts: src/one.py"}],
        "failed_logs": [{"log": "failure", "truncated": True}],
        "feedback": {"reviews": {"count": 2, "latest": None}},
    }
    pages = Pages(host, {"pull_request_readiness": [page(readiness)]})

    reply = await guest.run(
        "repository/pr_checks",
        f"url={PR_URL}",
        "failed_logs=true",
        "log_tail_bytes=123",
    )

    assert json.loads(reply.text_output) == readiness
    (read,) = pages.reads
    assert read["--subject"] == PR_URL
    assert json.loads(read["--params"]) == {"failed_logs": True, "log_tail_bytes": 123}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "resource", ["ticket_comments", "ticket_attachments", "ticket_pull_requests"]
)
async def test_a_page_that_could_not_be_read_fails_the_inspection(
    guest, host, resource
):
    """A failed page is not an empty list: the inspection fails rather than
    return the ticket as if it had nothing there."""
    pages = {
        "tickets": [page({"title": "Ticket"})],
        "ticket_comments": [page()],
        "ticket_attachments": [page()],
        "ticket_pull_requests": [page()],
    }
    pages[resource] = [page({"id": "1"}, continuation="next"), "Read denied"]
    Pages(host, pages)

    reply = await guest.run("repository/issue_inspect", f"url={TICKET_URL}")

    assert reply.failure is not None
    assert reply.failure.command
    assert "Read denied" in reply.failure.message


@pytest.mark.asyncio
async def test_an_issue_with_nothing_more_is_complete(guest, host):
    Pages(
        host,
        {
            "tickets": [page({"title": "Ticket"})],
            "ticket_comments": [page()],
            "ticket_attachments": [page()],
            "ticket_pull_requests": [page()],
        },
    )

    reply = await guest.run("repository/issue_inspect", f"url={TICKET_URL}")

    result = json.loads(reply.text_output)
    assert result["comments"] == result["attachments"] == []
    assert result["linked_pull_request_candidates"] == []


@pytest.mark.asyncio
@pytest.mark.parametrize("failure", ["cycle", "pages"])
async def test_endless_pages_never_answer_a_complete_result(guest, host, failure):
    comments: list[Any] = (
        [page({"body": "same"}, continuation="next")] * 2
        if failure == "cycle"
        else [page(continuation=str(i)) for i in range(100)]
    )
    Pages(
        host,
        {
            "tickets": [page({"title": "Ticket"})],
            "ticket_comments": comments,
        },
    )

    reply = await guest.run("repository/issue_inspect", f"url={TICKET_URL}")

    assert reply.failure is not None
    assert reply.failure.message == t(
        "commands.repository.inspect.incomplete", resource="ticket_comments"
    )


@pytest.mark.asyncio
async def test_a_diff_beyond_the_code_hosts_file_limit_fails(guest, host):
    Pages(
        host,
        {
            "pull_requests": [page({"changed_files": 3001})],
            "pull_request_readiness": [page({})],
            "pull_request_files": [page({"path": "a"})],
        },
    )

    reply = await guest.run(
        "repository/pr_inspect", f"url={PR_URL}", "include_diff=true"
    )

    assert reply.failure is not None
    assert reply.failure.command


@pytest.mark.asyncio
@pytest.mark.parametrize("size", ["abc", "0", "-1", "65537"])
async def test_a_log_size_out_of_range_is_explained_without_reading(guest, host, size):
    pages = Pages(host, {})

    reply = await guest.run(
        "repository/pr_checks", f"url={PR_URL}", f"log_tail_bytes={size}"
    )

    assert reply.failure is not None
    assert reply.failure.message == t(
        "commands.repository.inspect.log_size", maximum=MAX_LOG_TAIL_BYTES
    )
    assert pages.reads == []


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("arguments", "pages", "message"),
    [
        (["include_comments=maybe"], {}, t("commands.repository.inspect.flag")),
        (
            [],
            {"pull_requests": [page()]},
            t("commands.repository.inspect.incomplete", resource="pull_requests"),
        ),
        (
            [],
            {"pull_requests": [page({"body": "x" * (STREAM_READ_LIMIT // 4)})]},
            t("commands.repository.inspect.incomplete", resource="pull_requests"),
        ),
    ],
)
async def test_an_inspection_that_cannot_be_whole_fails(
    guest, host, arguments, pages, message
):
    Pages(host, pages)

    reply = await guest.run("repository/pr_inspect", f"url={PR_URL}", *arguments)

    assert reply.failure is not None
    assert reply.failure.message == message
