"""Drive a workflow agent turn until its run records completion."""

from __future__ import annotations

import asyncio
import json
from collections.abc import Awaitable, Callable, Mapping
from typing import Any, Protocol

from guildbotics.intelligences.agent_runtime.wire import Evidence
from guildbotics.intelligences.common import find_cli_agent_execution_error
from guildbotics.utils.i18n_tool import t


class RunLedger(Protocol):
    """The record of the command's run, which a completion-managed turn reads
    and reports to.

    The implementation belongs to the host, which alone decides which run it
    is, what work the run does, and where its record lives: the turn names
    none of them.
    """

    @property
    def run_id(self) -> str:
        """The run the command records to."""
        ...

    def require_completion(self) -> None:
        """Raise unless the run has recorded a terminal completion."""

    def evidence(self) -> list[Evidence]:
        """Return the evidence the run has recorded so far."""

    def record_completed(self, attempt: int) -> None:
        """Record that the run's completion was found after an attempt."""

    def record_completion_missing(
        self, attempt: int, max_attempts: int, error: str
    ) -> None:
        """Record an attempt that ended without the run's completion."""


class CompletionRetryExhausted(Exception):
    """Raised when the agent never recorded a terminal completion in the budget."""

    def __init__(self, attempts: int, last_error: Exception) -> None:
        super().__init__(
            f"Agent did not complete after {attempts} attempt(s): {last_error}"
        )
        self.attempts = attempts
        self.last_error = last_error


class RunCompletion:
    """The run's completion as the attempts of one logical turn see it.

    An attempt is one turn of the provider, whether the adapter continues the
    session in the provider's process when a turn ends without the run's
    completion (:meth:`continuation`), or the turn is invoked again: both
    count against the same budget, and every attempt that ends is checked
    once against the run's record.
    """

    def __init__(
        self, ledger: RunLedger, max_attempts: int, continuation_input: str
    ) -> None:
        self._ledger = ledger
        self._continuation_input = continuation_input
        self.max_attempts = max_attempts
        #: The attempt running now, counted from 1 in this dispatch.
        self.attempt = 1
        self.completed = False
        self.last_error: Exception = RuntimeError("no attempts were made")
        #: What failed the check an adapter asked for, which fails the run as
        #: a failed check after the turn does: not the turn's own failure.
        self.error: Exception | None = None

    @property
    def exhausted(self) -> bool:
        return self.attempt > self.max_attempts

    def check(self) -> bool:
        """Whether the run recorded its completion in the running attempt;
        when it did not, the miss is recorded and the next attempt begins."""
        try:
            self._ledger.require_completion()
        except Exception as exc:
            _raise_terminal_failure(exc)
            self._ledger.record_completion_missing(
                self.attempt, self.max_attempts, str(exc)
            )
            self.fail(exc)
            return False
        self._ledger.record_completed(self.attempt)
        self.completed = True
        return True

    def fail(self, error: Exception) -> None:
        """End the running attempt with ``error``; the next one begins."""
        self.last_error = error
        self.attempt += 1

    async def continuation(self) -> str:
        """What an adapter sends its provider's session when a turn ends:
        the input continuing the run, or ``""`` when the run has recorded its
        completion or no attempt is left, and the provider is done."""
        try:
            if await asyncio.to_thread(self.check) or self.exhausted:
                return ""
        except Exception as exc:
            self.error = exc
            return ""
        return self._continuation_input


async def run_agent_turn(
    *,
    invoke: Callable[[dict[str, Any], dict[str, str]], Awaitable[Any]],
    execution_context: Mapping[str, Any],
    ledger: RunLedger,
) -> Any:
    """Drive one logical workflow turn until it records completion.

    Both ticket and chat turns share this boundary; each workflow chooses its
    attempt budget through ``max_completion_attempts``.

    ``invoke`` receives the attempt's execution context and the prompt
    parameters derived from the run record for that attempt: a turn answering
    a chat event gets ``previous_attempt_evidence``, the actions its run has already taken,
    re-read before every attempt so a session that had to be recreated does
    not repeat them. These parameters replace any the workflow passed under
    the same name. The context carries the run's :class:`RunCompletion` as
    ``completion``, through which the turn's adapter continues the session
    in the same process while the run is not complete.

    Returns:
        The response of the attempt after which the run was complete.

    Raises:
        CompletionRetryExhausted: When the attempt budget is exhausted. The
            caller is responsible for reporting the failure to the requester.
    """
    context = dict(execution_context)
    first_attempt = max(1, int(context.get("attempt") or 1))
    retry_invoke_exceptions = bool(context.get("retry_invoke_exceptions", True))
    continuation_input = _continuation_input(ledger, context)
    completion = RunCompletion(
        ledger, max(1, int(context["max_completion_attempts"])), continuation_input
    )

    while not completion.exhausted:
        # Agent attempts are logical; diagnostics count this dispatch's attempts.
        offset = completion.attempt - 1
        turn_context = {
            **context,
            "attempt": first_attempt + offset,
            "resume_policy": (
                context.get("resume_policy", "fresh") if offset == 0 else "auto"
            ),
            "continuation_input": continuation_input,
            "completion": completion,
        }
        try:
            response = await invoke(turn_context, _turn_parameters(ledger, context))
        except Exception as exc:
            if completion.error is not None:
                raise completion.error from exc
            # The run is complete whatever ended its turn after: another
            # attempt would take up work that is done.
            if completion.completed:
                return None
            _raise_terminal_failure(exc)
            if not retry_invoke_exceptions:
                raise
            completion.fail(exc)
            continue
        if completion.error is not None:
            raise completion.error
        # The adapter has checked the turns it continued; the last one is
        # checked here unless the budget ended with it.
        if completion.completed or (not completion.exhausted and completion.check()):
            return response

    raise CompletionRetryExhausted(completion.max_attempts, completion.last_error)


def _answers_chat_event(context: Mapping[str, Any]) -> bool:
    """Whether the turn answers a chat event, as a chat workflow's does; a run
    resumed in a chat thread's work answers none."""
    return bool(context.get("event_id"))


def _turn_parameters(ledger: RunLedger, context: Mapping[str, Any]) -> dict[str, str]:
    if not _answers_chat_event(context):
        return {}
    evidence = [item for item in ledger.evidence() if item["type"] != "chat_batch"]
    return {
        "previous_attempt_evidence": json.dumps(
            evidence, ensure_ascii=False, sort_keys=True
        )
    }


def _continuation_input(ledger: RunLedger, context: Mapping[str, Any]) -> str:
    if _answers_chat_event(context):
        return t(
            "commands.workflows.common.agent_chat_continuation",
            run_id=ledger.run_id,
            event_id=str(context.get("event_id") or ""),
        )
    return t("commands.workflows.common.agent_continuation", run_id=ledger.run_id)


def _raise_terminal_failure(exc: Exception) -> None:
    for category in ("rate_limited", "timeout"):
        if (
            found := find_cli_agent_execution_error(exc, category=category)
        ) is not None:
            raise found from exc
