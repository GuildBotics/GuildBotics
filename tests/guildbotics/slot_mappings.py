"""A member's AI CLI tool slots as the host resolved them for a test.

The host resolves every slot and the guest's brain factory hands the brain its
slot's definition (``resolved_cli``). A test that builds the brain itself names
the member's slots here instead.
"""

from __future__ import annotations

import pytest

from guildbotics.guest.cli_agent import CliAgentBrain
from guildbotics.intelligences.cli_agents import ExecutableInfo


def use_cli_agent_slots(
    monkeypatch: pytest.MonkeyPatch, person_id: str, slots: dict[str, ExecutableInfo]
) -> None:
    """A brain built for ``person_id`` without a definition runs the one its
    slot has in ``slots``."""
    init = CliAgentBrain.__init__

    def resolved(self, person, *args, cli_agent="default", **kwargs):
        if person == person_id:
            kwargs.setdefault("resolved_cli", slots[cli_agent])
        init(self, person, *args, cli_agent=cli_agent, **kwargs)

    monkeypatch.setattr(CliAgentBrain, "__init__", resolved)
