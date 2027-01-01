import json
import os
from pathlib import Path
from typing import Any

from guildbotics.runtime import Context
from guildbotics.runtime.workflow_invocation import WORKFLOW_INVOCATION_KEY
from guildbotics.utils.fileio import get_member_clone_path
from guildbotics.utils.i18n_tool import t

COMMAND_METADATA = {
    "name": {
        "en": "Ticket-driven workflow",
        "ja": "チケット駆動ワークフロー",
    },
    "description": {
        "en": (
            "Poll the board for one actionable ticket or PR and "
            "delegate it to the AI CLI tool."
        ),
        "ja": ("対応可能なチケットまたは PR を1件取得し、AI CLIツールへ委譲します。"),
    },
    "routine": True,
    "requires": ["cli_agent"],
}


async def main(context: Context) -> Any:
    """Work on the ticket or PR the host selected, with an AI CLI turn.

    The host has already selected the ticket, moved it to the working lane,
    and settles how the run ends; this workflow asks for the turn, which the
    host drives until the member records a completion, and raises when it
    cannot.
    """
    invocation = context.shared_state[WORKFLOW_INVOCATION_KEY]
    turn = invocation.payload
    # The work the run does: the ticket's, or the one a run resumed for its
    # PR's checks continues.
    work = invocation.work
    channel_id, thread_id = work.chat_thread()
    person_id = context.person.person_id
    ticket_url = turn["ticket_url"]
    pull_request_url = turn["pull_request_url"]
    trigger_reason = turn["trigger_reason"]
    mention = work.kind == "ticket_mention"
    if mention:
        member_workspace = get_member_clone_path(person_id)
        branch = ""
    else:
        from guildbotics.guest.window import prepare_checkout

        checkout = await prepare_checkout(person_id, ticket_url, pull_request_url)
        member_workspace = Path(checkout["repo_path"])
        branch = checkout["branch"]
    return await context.invoke(
        "functions/handle_ticket",
        person_id=person_id,
        workflow_contract=t(
            "commands.workflows.common.workflow_contract",
            person_id=person_id,
        ),
        ticket_url=ticket_url,
        pull_request_url=pull_request_url,
        # ``ticket``, or the pull request role the host selected the ticket for.
        work_type=(
            (trigger_reason or "pull_request_feedback")
            if pull_request_url
            else "ticket_mention"
            if mention
            else "ticket"
        ),
        trigger_reason=trigger_reason,
        closed_dependencies=", ".join(
            turn.get("task", {}).get("closed_dependencies", [])
        ),
        work_kind=work.kind,
        work_identity=work.identity,
        # The awaiting run a resumed run continues, and what it said of the work.
        awaited_run_id=turn["awaited_run_id"],
        awaited_summary=turn["awaited_summary"],
        chat_instructions=json.dumps(
            turn.get("chat_instructions", []), ensure_ascii=False
        ),
        chat_channel_id=channel_id,
        chat_thread_id=thread_id,
        language=context.language_name,
        member_workspace=str(member_workspace),
        artifact_directory=os.getcwd(),
        branch=branch,
        agent_execution_context={
            # A new run feeds its instructions into the work's existing session.
            "resume_policy": "auto",
            "prepared_checkout": not mention,
            "attempt": 1,
            "max_completion_attempts": turn["max_completion_attempts"],
        },
        cwd=member_workspace,
    )
