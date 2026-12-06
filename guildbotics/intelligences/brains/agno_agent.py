import json
from typing import Any

from pydantic import BaseModel, Field

from guildbotics.intelligences.brains.inference import AgnoCall, inference
from guildbotics.intelligences.brains.util import to_plain_text, to_response_class
from guildbotics.intelligences.effort import resolve_effort
from guildbotics.runtime.brain import (
    Brain,
    ExecutionMetadata,
    public_parameters,
)
from guildbotics.utils.correlation import span_scope
from guildbotics.utils.text_utils import replace_placeholders


class RateLimit(BaseModel):
    """Rate limiting configuration for the model.

    Attributes:
        max_requests_per_minute (Optional[int]): Max requests allowed per minute.
    """

    max_requests_per_minute: int | None = None


class ModelConfig(BaseModel):
    """Model configuration."""

    name: str
    model_class: str
    parameters: dict = {}
    rate_limit: RateLimit | None = None
    is_restricted_model: bool = False
    #: Effort level -> provider parameters shallow-merged into ``parameters``.
    #: Replacing ``id`` here is allowed, so a level may switch models entirely.
    effort: dict[str, dict] = Field(default_factory=dict)


class AgnoAgentDefaultBrain(Brain):
    def __init__(
        self,
        *args: Any,
        model: str = "default",
        resolved_model: ModelConfig,
        **kwargs: Any,
    ):
        """Take the :class:`Brain` arguments, and the model slot to run."""
        super().__init__(*args, **kwargs)
        self.model_config = resolved_model
        self.model_slot = model

    @property
    def configuration(self) -> dict[str, Any]:
        return {
            **super().configuration,
            "slot": self.model_slot,
            "definition": self.model_config.name,
            "provider": self.model_config.model_class,
            "restricted_model": self.model_config.is_restricted_model,
            "model": str(self.model_config.parameters.get("id", "")),
            "parameters": public_parameters(self.model_config.parameters),
        }

    async def run(
        self,
        message: str,
        *,
        session_state: dict[str, Any] | None = None,
        response_model: type[BaseModel] | None = None,
        **_: Any,
    ):
        """Expand the template, have the slot's model answer it on the host
        (:func:`inference`), and read the answer as the response class."""
        state = session_state or {}
        description = replace_placeholders(
            self.description, state, self.template_engine
        )
        response_class = response_model or self.response_class
        output_schema = response_class.model_json_schema() if response_class else None
        if self.model_config.is_restricted_model:
            message = to_plain_text(description, message, response_class)
            output_schema = None
        with span_scope("llm") as span:
            answer = await inference().agno(
                self.person_id,
                AgnoCall(
                    brain=self.name,
                    slot=self.model_slot,
                    effort=resolve_effort(state, self.effort, logger=self.logger),
                    description=description,
                    message=self.patch_message(message),
                    output_schema=output_schema,
                    session_state=_agent_session_state(state),
                    span=span,
                ),
            )
        content = answer.content
        if response_class:
            content = to_response_class(
                content if isinstance(content, str) else json.dumps(content),
                response_class,
            )
        self.execution = ExecutionMetadata(model=answer.model, usage=answer.usage)
        return content

    def patch_message(self, message: str) -> str:
        """
        Ensures the message passed to the agent is not empty.

        Args:
            message (str): The input message to be processed by the agent.

        Returns:
            str: The original message if provided; otherwise, a default instruction
                 ("Execute exactly as specified in the system message.") to ensure
                 the agent always receives a valid command.

        This patching is necessary to prevent errors or undefined behavior when the agent
        receives an empty message, by supplying a clear default instruction.
        """
        if message:
            return message

        return "Execute exactly as specified in the system message."


#: Session state entries the agent must not receive. ``context`` is the live
#: runtime handle: it owns open HTTP clients, so agno's per-run
#: ``deepcopy(session_state)`` raises on it, and its repr means nothing to a
#: model. Everything else is prompt data agno resolves placeholders from.
_RUNTIME_ONLY_SESSION_KEYS = frozenset({"context"})


def _agent_session_state(session_state: object) -> dict[str, Any]:
    """The prompt-facing part of the session state, safe to hand to agno."""
    if not isinstance(session_state, dict):
        return {}
    return {
        key: value
        for key, value in session_state.items()
        if key not in _RUNTIME_ONLY_SESSION_KEYS
    }
