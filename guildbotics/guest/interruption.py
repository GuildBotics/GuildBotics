"""Whether the host interrupted the command for the server to stop.

The host asks once, with ``SIGTERM`` to the entry, for the command to end its
work so that the work's next run resumes it: the entry cancels the command,
and a turn that is cancelled then stops its provider as a turn that ran out
of time does, and keeps its conversation for that run rather than rotating
it. The host kills the entry when it has not replied within its grace.
"""

from __future__ import annotations

import asyncio
import signal

_requested = False


def requested() -> bool:
    """Whether the host has asked the command to interrupt its work."""
    return _requested


def interrupt_on_request(task: asyncio.Task[object]) -> None:
    """Cancel ``task``, the command, when the host asks for an interrupt."""

    def interrupt() -> None:
        global _requested
        if not _requested:
            _requested = True
            task.cancel()

    asyncio.get_running_loop().add_signal_handler(signal.SIGTERM, interrupt)
