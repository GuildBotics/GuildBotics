"""Span correlation for a guest's diagnostics records.

The host opens the trace a run is recorded under; a guest only opens spans
inside it. ``span_id`` identifies an individual operation (an LLM or CLI agent
call), and ``call_id`` pairs that span's request and response records.
"""

from __future__ import annotations

import contextlib
import uuid
from collections.abc import Iterator
from contextvars import ContextVar
from dataclasses import dataclass

_current_span: ContextVar[SpanContext | None] = ContextVar(
    "guildbotics_span", default=None
)


def new_id() -> str:
    """Return a fresh correlation id."""
    return uuid.uuid4().hex


@dataclass
class SpanContext:
    span_id: str
    call_id: str
    parent_id: str | None
    name: str


def current_span() -> SpanContext | None:
    return _current_span.get()


@contextlib.contextmanager
def span_scope(name: str) -> Iterator[SpanContext]:
    """Bind a new span (with a fresh ``call_id``) for an individual operation."""
    parent = _current_span.get()
    span = SpanContext(
        span_id=new_id(),
        call_id=new_id(),
        parent_id=parent.span_id if parent is not None else None,
        name=name,
    )
    token = _current_span.set(span)
    try:
        yield span
    finally:
        _current_span.reset(token)


__all__ = [
    "SpanContext",
    "current_span",
    "span_scope",
]
