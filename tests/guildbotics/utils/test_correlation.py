"""Unit tests for the correlation core (``guildbotics.utils.correlation``)."""

from __future__ import annotations

from guildbotics.utils.correlation import current_span, span_scope


def test_span_scope_binds_a_span_with_its_own_call_id() -> None:
    assert current_span() is None
    with span_scope("llm") as first:
        assert current_span() == first
        assert first.name == "llm"
        assert first.parent_id is None
    # Span is unwound after the block.
    assert current_span() is None
    with span_scope("llm") as second:
        assert second.call_id != first.call_id


def test_nested_span_sets_parent_id() -> None:
    with span_scope("outer") as outer:
        with span_scope("inner") as inner:
            assert inner.parent_id == outer.span_id
        assert current_span() == outer
