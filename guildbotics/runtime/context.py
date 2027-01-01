import asyncio
from collections.abc import Awaitable, Callable
from copy import deepcopy
from typing import Any

from pydantic import BaseModel

from guildbotics.entities.team import Person, Team
from guildbotics.runtime.brain import Brain
from guildbotics.runtime.brain_factory import BrainFactory
from guildbotics.runtime.chat_service import ChatService
from guildbotics.runtime.code_hosting_service import CodeHostingService
from guildbotics.runtime.integration_factory import IntegrationFactory
from guildbotics.runtime.member_service import MemberService
from guildbotics.runtime.ticket_service import TicketService
from guildbotics.utils.i18n_tool import set_language
from guildbotics.utils.import_utils import ClassResolver
from guildbotics.utils.log_utils import get_logger


class Context:
    """
    Context is a class that encapsulates the context for workflows.
    """

    def __init__(
        self,
        integration_factory: IntegrationFactory,
        brain_factory: BrainFactory,
        person: Person,
        message: str = "",
        *,
        team: Team,
        resolved_commands: dict[str, str],
        clone_paths: dict[str, str] | None = None,
    ):
        """
        Initialize the context of a command the host resolved.
        Args:
            integration_factory (IntegrationFactory): Factory for creating integrations.
            brain_factory (BrainFactory): Factory for creating brains.
            person (Person): The member the command runs as.
            message (str): The message or prompt associated with the context.
            team (Team): The team the host resolved for the command.
            resolved_commands (dict[str, str]): The commands the host
                resolved, by name.
            clone_paths (dict[str, str] | None): The member's clones, by
                repository.
        """
        self.integration_factory = integration_factory
        self.brain_factory = brain_factory
        self.logger = get_logger()
        self.team = team
        self.resolved_commands = resolved_commands
        self.clone_paths = dict(clone_paths or {})
        set_language(self.team.project.get_language_code())
        self.person = person
        self.member_service: MemberService | None = None
        self.ticket_service: TicketService | None = None
        self.chat_service: ChatService | None = None
        self.code_hosting_service: CodeHostingService | None = None
        self.pipe = message
        self.shared_state: dict[str, Any] = {}
        self._invoker: Callable[[str, Any], Awaitable[Any]] | None = None

    @property
    def language_code(self) -> str:
        return self.team.project.get_language_code()

    @property
    def language_name(self) -> str:
        return self.team.project.get_language_name()

    def get_brain(
        self, name: str, config: dict | None, class_resolver: ClassResolver | None
    ) -> Brain:
        """
        Get a brain instance by name.
        Args:
            name (str): Name of the brain to get.
            config (dict | None): Optional configuration dictionary for the brain.
            class_resolver (ClassResolver | None): Optional class resolver for custom classes.
        Returns:
            Brain: An instance of the requested brain.
        """
        return self.brain_factory.create_brain(
            self.person.person_id,
            name,
            self.team.project.get_language_code(),
            self.logger,
            config,
            class_resolver,
        )

    def get_member_service(self) -> MemberService:
        """Get the command's member operations."""
        if self.member_service is None:
            self.member_service = self.integration_factory.create_member_service(
                self.person
            )
        return self.member_service

    def get_ticket_service(self) -> TicketService:
        """Get the configured ticket service for the current member."""
        if self.ticket_service is None:
            self.ticket_service = self.integration_factory.create_ticket_service(
                self.logger, self.person, self.team
            )
        return self.ticket_service

    def get_code_hosting_service(self) -> CodeHostingService:
        """Get the configured code-hosting service for the current member."""
        if self.code_hosting_service is None:
            self.code_hosting_service = (
                self.integration_factory.create_code_hosting_service(
                    self.logger, self.person, self.team
                )
            )
        return self.code_hosting_service

    def get_chat_service(self) -> ChatService:
        """Get a chat service for the current person/team."""
        if self.chat_service is None:
            self.chat_service = self.integration_factory.create_chat_service(
                self.logger, self.person, self.team
            )
        return self.chat_service

    def set_invoker(self, invoker: Callable[[str, Any], Awaitable[Any]]) -> None:
        self._invoker = invoker

    async def invoke(self, name: str, /, *args: Any, **kwargs: Any) -> Any:
        assert self._invoker is not None
        return await self._invoker(name, *args, **kwargs)

    def update(self, key: str, value: Any, text_value: str) -> None:
        shared_value = self._normalize_for_shared_state(value)
        self.shared_state[key] = shared_value
        self.pipe = text_value

    async def aclose(self) -> None:
        """Close cached integrations that hold network resources."""
        await _maybe_aclose(self.code_hosting_service)
        self.code_hosting_service = None
        await _maybe_aclose(self.ticket_service)
        self.ticket_service = None
        await _maybe_aclose(self.chat_service)
        self.chat_service = None

    def _normalize_for_shared_state(self, value: Any) -> Any:
        if isinstance(value, BaseModel):
            return value.model_dump()
        if isinstance(value, list):
            if not value:
                return []
            if isinstance(value[0], BaseModel):
                return [item.model_dump() for item in value]
        if isinstance(value, dict):
            return deepcopy(value)
        return value


async def _maybe_aclose(obj: Any) -> None:
    if obj is None:
        return
    close = getattr(obj, "aclose", None)
    if not callable(close):
        return
    result = close()
    if asyncio.iscoroutine(result):
        await result
