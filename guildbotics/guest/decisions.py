"""Durable judgment snapshots cross the command's authenticated host window."""

from datetime import datetime
from typing import Any

from guildbotics.guest.host_client import HostClient


class JudgmentIncomplete(RuntimeError):
    """A fast path could not prove it completed; keep the input pending."""


async def judge_chat(context: Any, turn: Any) -> bool:
    """Judge inside the turn's VM, then use the same member publication gate.

    Return true only when the workflow should invoke its response agent.
    Every fast path rechecks the queue and provider snapshot before acting.
    """
    from guildbotics.guest.host_client import command_window
    from guildbotics.guest.window import _member_result
    from guildbotics.intelligences.decisions.assessment import assess
    from guildbotics.intelligences.effort import promote_effort

    client = command_window()
    assert client is not None
    person = context.person.person_id
    state = {
        **turn.prompt,
        "member": {"person_id": person},
        "reaction_target": turn.message_id,
        "previous_outcomes": _outcomes(client.call("evidence")),
    }
    selection, _ = await assess(
        state,
        None,
        person_id=person,
        logger=context.logger,
        brain_factory=context.brain_factory,
        recorder=DecisionRecorder(client, adopt_effort=True),
    )
    if selection.route == "agent":
        turn.effort = promote_effort(turn.effort, selection.response_effort)
        return True

    async def member(*arguments: str, content: str = "") -> dict[str, Any]:
        return await _member_result(client, [*arguments, "--person", person], content)

    async def current() -> None:
        updates = await member("chat", "updates")
        if updates.get("status") != "up_to_date":
            raise JudgmentIncomplete("Chat input changed or reception is unavailable.")

    try:
        await current()
        from guildbotics.runtime.chat_service import message_position

        messages: list[dict[str, Any]] = []
        cursor = ""
        seen: set[str] = set()
        while True:
            snapshot = await member(
                "chat",
                "inspect",
                "thread",
                "--channel-id",
                turn.subject.channel_id,
                "--thread-id",
                turn.subject.thread_id,
                "--limit",
                "100",
                *(["--cursor", cursor] if cursor else []),
            )
            messages.extend(snapshot["messages"])
            indexed = {
                message_position(
                    datetime.fromisoformat(m["occurred_at"]), m["message_id"]
                ): m
                for m in messages
            }
            previous = sorted(
                key for key in indexed if key < turn.prompt["source_cursor"]
            )
            for key in previous[:-100]:
                del indexed[key]
            messages = [indexed[key] for key in sorted(indexed)]
            cursor = snapshot.get("next_cursor", "")
            if not cursor:
                break
            if cursor in seen:
                raise JudgmentIncomplete("The provider repeated a thread page.")
            seen.add(cursor)
        if messages != turn.prompt["source_snapshot"]:
            raise JudgmentIncomplete("The provider thread changed during judgment.")
        await current()
        if selection.route == "reaction-only":
            # A reaction-only route always names its reaction.
            assert selection.reaction is not None
            await member(
                "chat",
                "reaction",
                "add",
                "--channel-id",
                turn.subject.channel_id,
                "--message-id",
                turn.message_id,
                "--reaction",
                selection.reaction,
            )
        else:
            await member("chat", "noop", "--content-stdin", content=selection.reason)
        await current()
        await member(
            "chat",
            "complete",
            "--status",
            "done",
            "--content-stdin",
            content=selection.reason,
        )
        client.call("require_completion")
        client.call("record_completed", attempt=1)
    except JudgmentIncomplete:
        raise
    except Exception as error:
        raise JudgmentIncomplete("The chat judgment could not be confirmed.") from error
    return False


def _outcomes(evidence: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """The actions the run has already taken, as a judgment reads them."""
    from guildbotics.intelligences.decisions.chat_policy import OUTCOME_FIELDS

    outcomes = []
    for item in evidence:
        # These tell which input the run was given, which the judgment reads.
        if item["type"] in ("chat_batch", "chat_updates"):
            continue
        # Messages passed on to other work are a list, and quote the thread as
        # the service writes it: with accounts.
        payload = item["payload"]
        quoted = isinstance(payload, list)
        for action in payload if quoted else [payload]:
            fields = {key: action[key] for key in OUTCOME_FIELDS if key in action}
            if quoted:
                fields.pop("text", None)
            outcomes.append({"type": item["type"], **fields})
    return outcomes


class DecisionRecorder:
    def __init__(self, client: HostClient, *, adopt_effort: bool = False) -> None:
        self.client = client
        self.adopt_effort = adopt_effort

    def io(self, record_id: str, payload: dict[str, Any]) -> None:
        if self.adopt_effort and "selection" in payload:
            payload = {**payload, "adopt_response_effort": True}
        self.client.call("required_io", record_id=record_id, payload=payload)

    def evaluated(self, person_id: str, payload: dict[str, Any]) -> None:
        self.client.call("decision_evaluated", payload=payload)
