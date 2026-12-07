"""The effort vocabulary: its spellings and its order."""

from __future__ import annotations

import pytest

from guildbotics.intelligences.effort import (
    EffortError,
    normalize_effort,
    promote_effort,
)


@pytest.mark.parametrize(
    ("value", "expected"),
    [
        ("low", "low"),
        ("HIGH", "high"),
        ("  default  ", "default"),
        ("", ""),
        (None, ""),
    ],
)
def test_normalize_effort_accepts_known_levels_and_blanks(value, expected) -> None:
    assert normalize_effort(value) == expected


def test_an_unknown_level_is_refused_unless_it_was_stored() -> None:
    with pytest.raises(EffortError):
        normalize_effort("extreme")
    assert normalize_effort("extreme", strict=False) == ""


@pytest.mark.parametrize(
    ("current", "candidate", "expected"),
    [
        # Ordering is low < default < high; a string max() would answer "low"
        # for the first case because "low" sorts above "high".
        ("high", "low", "high"),
        ("low", "high", "high"),
        ("default", "high", "high"),
        ("high", "default", "high"),
        ("", "default", "default"),
        ("high", "", "high"),
        ("", "", ""),
        ("high", "bogus", "high"),
    ],
)
def test_promote_effort_never_demotes(current, candidate, expected) -> None:
    assert promote_effort(current, candidate) == expected
