"""When an AI CLI tool says its limit resets: the time of day it printed,
read as the next such time in its time zone."""

from datetime import UTC, datetime, timedelta

import pytest

from guildbotics.intelligences.agent_runtime.models import (
    normalize_cli_agent_retry_after,
)


@pytest.mark.parametrize(
    ("text", "zone", "clock"),
    [
        ("11:44 AM", "Asia/Tokyo", "11:44+09:00"),
        ("resets 3:15pm", "UTC", "15:15+00:00"),
        ("12:05 am", "UTC", "00:05+00:00"),
        ("12:30 PM", "UTC", "12:30+00:00"),
        ("23:59", "UTC", "23:59+00:00"),
    ],
)
def test_a_printed_time_is_its_next_occurrence(text, zone, clock):
    at = datetime.fromisoformat(normalize_cli_agent_retry_after(text, zone))

    now = datetime.now(UTC)
    assert now < at <= now + timedelta(days=1)
    assert at.isoformat()[11:16] + at.isoformat()[19:] == clock


@pytest.mark.parametrize("zone", ["", "Nowhere/Unknown"])
def test_a_time_without_a_known_zone_is_read_in_the_local_one(zone):
    at = datetime.fromisoformat(normalize_cli_agent_retry_after("10:00", zone))

    assert at.utcoffset() == datetime.now().astimezone().utcoffset()
    assert (at.hour, at.minute) == (10, 0)


@pytest.mark.parametrize("text", ["", "soon", "25:00", "13:00 pm", "10:61"])
def test_what_is_no_time_of_day_says_nothing(text):
    assert normalize_cli_agent_retry_after(text, "UTC") == ""


def test_a_time_already_past_today_is_tomorrows():
    earlier = datetime.now(UTC) - timedelta(hours=1)

    at = datetime.fromisoformat(
        normalize_cli_agent_retry_after(earlier.strftime("%H:%M"), "UTC")
    )

    assert at.date() == (earlier + timedelta(days=1)).date()
