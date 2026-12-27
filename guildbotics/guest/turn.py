"""An AI CLI turn, from inside the command's isolated environment.

A command runs in its microVM, and so do its turns: the adapter starts the
provider CLI as a process of its own there. What only the host holds -- the
login the turn is lent, the member broker its member commands go through --
the turn asks the host for through the command's window when it starts
(``begin_turn``), and gives back when it ends (``end_turn``). This is the one
module that starts a provider's process.
"""

from __future__ import annotations

import asyncio
import os
from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass
from typing import Any, Protocol

from guildbotics.guest.host_client import (
    HostClient,
    command_window,
)
from guildbotics.intelligences.agent_runtime.models import (
    AgentExecutionContext,
)
from guildbotics.intelligences.agent_runtime.wire import (
    HostCallError,
    HostTurn,
)
from guildbotics.utils.child_process import ChildProcess
from guildbotics.utils.log_utils import get_logger

# The broker allows 300 seconds per command after acquiring its serial lock.
# Allow another command's full budget ahead of this one and time for the reply.
MEMBER_TOOL_TIMEOUT_SECONDS = 300 + 300 + 10

_MEMBER_TOOL_INSTRUCTION = """<guildbotics_member_transport>
A trusted MCP tool named `guildbotics_member` is available. Use it for every
command documented as `guildbotics member ...`; never run those commands in the
terminal. Pass the exact CLI tokens after `member` as `arguments`, without shell
quoting. For any command documented with `--content-file`, pass `--content-stdin`
instead and put the exact UTF-8 content in the tool's `stdin` field. Set
`turn_grant` to `{turn_grant}`. This grant is valid only for this turn.
</guildbotics_member_transport>"""


class TurnError(RuntimeError):
    """A process of the turn could not be started, or a file of it could not
    be written or read."""


class ProviderProcess(Protocol):
    """A provider's process, as an adapter speaks to it: an asyncio
    subprocess whose ``kill`` waits for it to end."""

    stdin: Any
    stdout: asyncio.StreamReader
    stderr: asyncio.StreamReader

    @property
    def returncode(self) -> int | None: ...

    async def wait(self) -> int: ...

    async def kill(self) -> None: ...

    async def communicate(self) -> tuple[bytes, bytes]: ...


@dataclass(frozen=True, slots=True)
class TurnSpec:
    """The turn as its provider sees it: its working directory, home and
    environment, and the microVM's mounts, by where, and whether read-only."""

    cwd: str
    home: str
    env: Mapping[str, str]
    mounts: Mapping[str, bool]


@dataclass(frozen=True, slots=True)
class TurnBroker:
    """The member broker the turn's member commands go through: its MCP
    server, and the grant they carry, valid only for this turn."""

    name: str
    url: str
    authorization: str
    turn_grant: str

    @property
    def mcp_server(self) -> dict[str, Any]:
        """The ACP HTTP MCP server descriptor of the broker."""
        return {
            "type": "http",
            "name": self.name,
            "url": self.url,
            "headers": [{"name": "Authorization", "value": self.authorization}],
        }

    def prompt(self, prompt: str) -> str:
        """Prepend the member-tool contract of the turn to ``prompt``."""
        instruction = _MEMBER_TOOL_INSTRUCTION.format(turn_grant=self.turn_grant)
        return f"{instruction}\n\n{prompt}"


class Turn:
    """One turn, from its start to its end.

    ``spec`` is what the provider starts with, ``broker`` the member broker
    bound to the turn until it ends.
    """

    def __init__(
        self,
        client: HostClient,
        context: AgentExecutionContext,
        started: HostTurn,
        env: Mapping[str, str],
    ) -> None:
        self._client = client
        self._context = context
        self._ended = False
        self._listener: asyncio.Task[None] | None = None
        self._acknowledging = False
        self.spec = TurnSpec(
            cwd=started.cwd,
            home=started.home,
            env={**started.env, **env},
            mounts=started.mounts,
        )
        self.broker = TurnBroker(turn_grant=started.turn_grant, **started.member)

    def listen(self, deliver: Callable[[str], Awaitable[bool]]) -> None:
        """Accept one instruction at a time until the provider finishes."""
        self._listener = asyncio.create_task(self._receive(deliver))

    async def _receive(self, deliver: Callable[[str], Awaitable[bool]]) -> None:
        grant = self.broker.turn_grant
        try:
            while self._listener is not None:
                self._acknowledging = False
                message = await self._client.acall("wait_instruction", turn_grant=grant)
                if not message["id"]:
                    continue
                try:
                    delivered = self._listener is not None and await deliver(
                        message["text"]
                    )
                except RuntimeError, OSError, asyncio.CancelledError:
                    delivered = False
                self._acknowledging = True
                await self._client.acall(
                    "instruction_ack",
                    turn_grant=grant,
                    id=message["id"],
                    delivered=delivered,
                )
        except HostCallError:
            get_logger().warning("The instruction window closed.")

    async def stop_listening(self) -> None:
        """Cancel a long poll, but finish acknowledging an accepted request."""
        task, self._listener = self._listener, None
        if task is not None:
            # Let a reply read alongside the final result settle first.
            await asyncio.sleep(0)
            if not self._acknowledging:
                task.cancel()
            await asyncio.gather(task, return_exceptions=True)

    async def run(self, command: str, *args: str, limit: int) -> ChildProcess:
        """Start ``command`` in the turn's working directory and environment.

        Raises:
            TurnError: When it cannot be started.
        """
        try:
            return await ChildProcess.start(
                command,
                *args,
                limit=limit,
                cwd=self.spec.cwd,
                # What the microVM runs everything with -- its PATH among it --
                # and the turn's own.
                env={**os.environ, "HOME": self.spec.home, **self.spec.env},
            )
        except OSError as exc:
            raise TurnError(f"Could not start {command}: {exc}") from exc

    async def close(self) -> None:
        """End the turn, revoking what it was lent and its broker grant;
        idempotent. Why the login it was lent could not be used, if it could
        not, is the context's from then on (``context.login``). Ending the
        processes the turn started is the adapter's.

        A turn the host could not end stays what it was: the host ends it
        with the command, and refuses the command's next turn until then.
        """
        if self._ended:
            return
        self._ended = True
        await self.stop_listening()
        try:
            refusal = await self._client.end_turn(self.broker.turn_grant)
        except HostCallError as exc:
            get_logger().warning("The host did not end the turn: %s", exc)
            return
        self._context.login.refusal = lambda: refusal


def turn_window() -> HostClient:
    """The command's window to the host, which every AI CLI turn goes through:
    a turn runs only inside a command, which the host starts with one."""
    client = command_window()
    assert client is not None
    return client


async def start_turn(
    context: AgentExecutionContext,
    tool_name: str,
    *,
    env: Mapping[str, str] | None = None,
    own_login: bool = False,
) -> Turn:
    """Start a turn of ``tool_name`` working in ``context.cwd``.

    Args:
        context: The turn: its working directory and who it runs for.
        tool_name: The catalog name of the AI CLI tool.
        env: What the provider process starts with beyond what the host
            gives the turn: the tool's state, its gateway, the broker's token.
        own_login: Whether the tool has its own login here, so that it takes
            none of the host's.

    Raises:
        AgentRuntimeError: What the host refused the turn with (the tool
            not logged in here, a working directory outside what the microVM
            mounted).
    """
    client = turn_window()
    started = await client.begin_turn(
        tool_name,
        str(context.cwd),
        participant_labels=context.participant_labels,
        own_login=own_login,
    )
    return Turn(client, context, started, env or {})
