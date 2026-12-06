from __future__ import annotations


class CommandError(RuntimeError):
    """Base error raised when a custom command cannot be executed."""
