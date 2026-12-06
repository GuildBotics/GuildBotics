"""Shared durable record for one workflow or command execution."""

from __future__ import annotations

from typing import Any, Literal

from pydantic import BaseModel, ConfigDict, Field

# Keep in sync with gb_base::files::SHARED_RECORD_SCHEMA_VERSION.
SHARED_RECORD_SCHEMA_VERSION = 5

TaskRunExecutionMode = Literal["autonomous", "user_initiated", "remote"]
TaskRunState = Literal[
    "running",
    "succeeded",
    "failed",
    "cancelled",
    "interrupted",
    "result_unknown",
    "deferred",
]


#: How a run's member says it ended: the work is done, it asks the requester
#: something, it is blocked, or -- whatever its work -- it stopped to await the
#: checks of its pull requests, which resume the work when they settle.
TaskRunCompletion = Literal["done", "asking", "blocked", "awaiting_checks"]


class TaskRunResult(BaseModel):
    """Safe subject metadata recorded when a workflow reaches a result."""

    model_config = ConfigDict(extra="forbid")

    subject_type: str
    subject_id: str
    subject_url: str = ""
    status: TaskRunCompletion
    waiting_for: list[str] = Field(default_factory=list)


class TaskRunRecord(BaseModel):
    """The single JSON object stored at ``state/task-runs/<run_id>/result.json``."""

    model_config = ConfigDict(extra="forbid")

    schema_version: int = Field(default=SHARED_RECORD_SCHEMA_VERSION)
    run_id: str
    work_kind: str
    work_identity: dict[str, str] | None = None
    execution_mode: TaskRunExecutionMode
    member_id: str
    device_id: str
    #: The source of the trace the run is (``routine``, ``event_listener``, ...),
    #: so the timeline can place the run without the trace.
    source: str = ""
    #: The trace's attributes as the run's boundary saw them -- the PR / issue
    #: or chat thread the run targets. Mirrored so the run names its work after
    #: its trace is gone.
    attributes: dict[str, str] = Field(default_factory=dict)
    started_at: str
    finished_at: str | None = None
    status: TaskRunState = "running"
    safe_summary: str = ""
    result: TaskRunResult | None = None
    provider_evidence: list[dict[str, Any]] = Field(default_factory=list)
