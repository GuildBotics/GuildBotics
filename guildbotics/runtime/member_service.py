"""Member commands and registered operations available to Python commands."""

from abc import ABC, abstractmethod
from collections.abc import Mapping
from typing import Any

from pydantic import BaseModel


class HostCallError(Exception):
    """A call the host refused (``category`` ``refused``), could not be
    reached for (``unavailable``: the command's grant ended with it), or that
    failed there; the message is fit to show."""

    def __init__(
        self, category: str, message: str, details: Mapping[str, Any] | None = None
    ) -> None:
        super().__init__(message)
        self.category = category
        self.details = dict(details or {})


class MemberCommandResult(BaseModel):
    """The exit code and streams of one member invocation."""

    exit_code: int
    stdout: str
    stderr: str


class MemberService(ABC):
    @abstractmethod
    async def run(
        self, *arguments: str, stdin: str | None = None
    ) -> MemberCommandResult:
        """Run the arguments after member, supplying the person and stdin flags."""

    @abstractmethod
    async def registered(self, operation: str, **arguments: Any) -> Any:
        """Return the operation's result or raise HostCallError with its category."""
