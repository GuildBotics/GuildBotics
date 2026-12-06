"""What every port of an external service shares: how its operations fail,
and the reactions a member adds.
"""

from __future__ import annotations

from typing import Literal


class ServiceError(RuntimeError):
    """An operation of a service failed. The message is fit for the user: it
    carries neither what the service answered nor a credential."""


SemanticReaction = Literal["ack", "agree", "celebrate", "support"]
SEMANTIC_REACTIONS: tuple[SemanticReaction, ...] = (
    "ack",
    "agree",
    "celebrate",
    "support",
)
