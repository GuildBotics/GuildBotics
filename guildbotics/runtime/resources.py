"""What the member's read commands return: pages of Branvil's own views of a
ticket's, a pull request's, or a repository's resources.

Tickets and pull requests are named by their URLs, and the comments, reviews,
threads, and jobs in them by opaque ids that mean something only together
with the item's URL. A repository is named by its path and a CI attempt by
its job URL. The host checks every read's conditions before it reads.
"""

from __future__ import annotations

from typing import Any, Literal

from pydantic import BaseModel, ConfigDict

#: What a resource is part of, which its subject names: a ticket or a pull
#: request by its URL, a repository by its path.
ReadSubject = Literal["ticket", "pull_request", "repository"]

#: Every resource, by what it is part of. ``tracker_tickets`` takes the
#: repository path the tickets are kept in rather than a ticket's URL.
RESOURCE_SUBJECTS: dict[str, ReadSubject] = {
    "tracker_tickets": "ticket",
    "tickets": "ticket",
    "ticket_comments": "ticket",
    "ticket_attachments": "ticket",
    "ticket_pull_requests": "ticket",
    "pull_requests": "pull_request",
    "pull_request_attachments": "pull_request",
    "pull_request_comments": "pull_request",
    "pull_request_reviews": "pull_request",
    "pull_request_files": "pull_request",
    "pull_request_threads": "pull_request",
    "pull_request_readiness": "pull_request",
    "ci_attempts": "repository",
    "ci_job_log": "repository",
    "dependency_alerts": "repository",
}


class ReadPage(BaseModel):
    """One bounded page of a resource's items."""

    model_config = ConfigDict(extra="forbid", strict=True)

    items: list[dict[str, Any]]
    continuation: str | None = None
