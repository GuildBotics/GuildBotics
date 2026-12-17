"""The gap between reading a prompt reply and waking the prompt task."""

import asyncio

import pytest

from guildbotics.guest.grok import GrokAcpAdapter


@pytest.mark.asyncio
async def test_finished_prompt_refuses_interjection_before_writing():
    # No process is attached: any attempt to write would raise.
    response = asyncio.get_running_loop().create_future()
    response.set_result({"stopReason": "end_turn"})
    assert not await GrokAcpAdapter()._interject("session", "change", response)
