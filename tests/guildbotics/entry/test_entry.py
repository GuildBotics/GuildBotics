"""The entry of a command's isolated environment, as the host starts it: the
file it resolved runs as the member its facts name, and the reply says how
the command ended, the way the host rebuilds a failure."""

from __future__ import annotations

import asyncio
import json
import os
import signal
import subprocess
import sys

import pytest

from guildbotics.guest import interruption
from guildbotics.intelligences.agent_runtime.wire import (
    CommandAccess,
    CommandReply,
    CommandRequest,
)
from guildbotics.utils.i18n_tool import t

_PROBE = """
from guildbotics.runtime.workflow_invocation import WORKFLOW_INVOCATION_KEY

def main(context, name):
    invocation = context.shared_state.get(WORKFLOW_INVOCATION_KEY)
    return {
        "person": context.person.person_id,
        "pipe": context.pipe,
        "name": name,
        "payload": invocation.payload if invocation else None,
    }
"""
_INVOCATION = {
    "command": "probe",
    "person_id": "aiko",
    "source": "manual",
    "trigger_type": "generic",
    "payload": {"k": "v"},
}


@pytest.mark.asyncio
async def test_the_entry_runs_the_file_the_host_resolved_as_its_member(guest):
    """The file the host read, for the member and with the input and workflow
    run the host names; a result nobody reads does not cross."""
    guest.command("probe", _PROBE)

    reply = await guest.run(
        "probe", "name=Aiko", pipe="the input", invocation=_INVOCATION
    )
    unread = await guest.run("probe", "name=Aiko", wants_result=False)

    assert reply.failure is None
    assert reply.result == {
        "person": "aiko",
        "pipe": "the input",
        "name": "Aiko",
        "payload": {"k": "v"},
    }
    assert unread.result is None
    assert unread.text_output


@pytest.mark.asyncio
async def test_a_resolved_member_other_than_the_commands_is_refused(guest):
    guest.command("probe", _PROBE)
    guest.member["person_id"] = "someone"

    reply = await guest.run("probe", "name=Aiko")

    assert reply.failure is not None
    assert reply.failure.command


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("body", "command", "error_type"),
    [
        (
            "from guildbotics.commands.errors import CommandError\n"
            "def main():\n    raise CommandError('refused')\n",
            True,
            "CommandError",
        ),
        ("def main():\n    raise ValueError('broken')\n", False, "ValueError"),
    ],
)
async def test_a_failure_is_said_the_way_the_host_rebuilds_it(
    guest, body, command, error_type
):
    guest.command("probe", body)

    reply = await guest.run("probe")

    assert reply.failure is not None
    assert (reply.failure.command, reply.failure.type) == (command, error_type)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("status", "error", "category"),
    [
        (429, {"type": "insufficient_quota"}, "credit"),
        (429, {"type": "rate_limit_exceeded"}, "rate_limit"),
        (500, {"type": "server_error"}, "other"),
    ],
)
async def test_a_refused_inference_is_said_by_its_category_alone(
    guest, gateway, status, error, category
):
    """What the provider said is the host's to mask and record; the reply
    carries why it refused, never its text."""
    gateway.answers = [
        (status, {"error": {**error, "message": "private-provider-response"}})
    ]
    guest.command("ask-model", "---\nbrain: default\n---\nHello\n", suffix=".md")

    reply = await guest.run("ask-model")

    assert reply.failure is not None
    assert reply.failure.inference_category == category
    assert reply.failure.inference_error_type
    assert "private-provider-response" not in reply.model_dump_json()
    (summary,) = guest.host.summaries()
    assert summary.status == "failed"


@pytest.mark.asyncio
async def test_a_subcommand_runs_by_its_name_where_it_was_started(guest):
    guest.command("probe", _PROBE)

    reply = await guest.run(
        "probe",
        "name=Aiko",
        child=True,
        access=CommandAccess(read_only=True),
    )

    assert reply.failure is None
    assert reply.result["person"] == "aiko"


@pytest.mark.asyncio
async def test_a_subcommand_outside_the_commands_mounts_is_refused(guest):
    guest.command("probe", _PROBE)
    outside = guest.root.parent / "outside"
    outside.mkdir()

    reply = await guest.run("probe", child=True, cwd=outside)

    assert reply.failure is not None
    assert reply.failure.command
    assert reply.failure.message == t(
        "intelligences.agent_environment.runtime.outside_mounts",
        path=outside.as_posix(),
    )


@pytest.mark.asyncio
@pytest.mark.usefixtures("symlinks")
async def test_a_subcommand_works_in_the_real_path_of_a_link_from_the_home(guest):
    guest.command("probe", "#!/bin/sh\npwd\n", suffix=".sh")
    (guest.command_dir / "probe.sh").chmod(0o755)
    home = guest.root.parent / "guest-home"
    home.mkdir()
    (home / "work").symlink_to(guest.workspace)

    reply = await guest.run("probe", child=True, cwd=home / "work")

    assert reply.failure is None
    assert reply.text_output.strip() == guest.workspace.resolve().as_posix()


@pytest.mark.asyncio
async def test_a_subcommand_the_host_did_not_resolve_is_refused(guest):
    guest.command("probe", "async def main(context):\n    await context.invoke('x')\n")
    (guest.command_dir / "x.py").write_text("def main():\n    return 1\n")

    reply = await guest.run("probe")

    assert reply.failure is not None
    assert "not resolved by the host" in reply.failure.message


def test_a_command_starts_a_subcommand_by_its_name_in_its_environment(guest):
    """As a command's own process starts it: the entry with the
    subcommand's name and arguments, in the command's environment."""
    guest.command("probe", _PROBE)
    environ = guest.environ()

    finished = subprocess.run(
        [sys.executable, "-m", "guildbotics.guest.entry", "probe", "name=Aiko"],
        capture_output=True,
        text=True,
        env=environ,
        cwd=guest.workspace,
        check=False,
        timeout=60,
    )
    failed = subprocess.run(
        [sys.executable, "-m", "guildbotics.guest.entry", "missing"],
        capture_output=True,
        text=True,
        env=environ,
        cwd=guest.workspace,
        check=False,
        timeout=60,
    )

    assert finished.returncode == 0, finished.stderr
    assert "person: aiko" in finished.stdout.splitlines()
    assert failed.returncode == 1
    assert "not resolved by the host" in failed.stderr


def test_a_subcommand_outside_a_command_is_refused():
    finished = subprocess.run(
        [sys.executable, "-m", "guildbotics.guest.entry", "repository/issue_inspect"],
        capture_output=True,
        text=True,
        env={k: v for k, v in os.environ.items() if not k.startswith("GUILDBOTICS_")},
        check=False,
        timeout=60,
    )

    assert finished.returncode == 1
    assert finished.stderr.strip() == t("runtime.command_entry.environment_required")


def _request(guest, name: str) -> str:
    return CommandRequest(
        path=guest.table()[name],
        name=name,
        args=[],
        cwd=guest.workspace.as_posix(),
        pipe="the input",
    ).model_dump_json()


def test_the_entry_is_the_process_the_host_starts(guest):
    """The command's facts in its environment, what to run on standard
    input, how it ended as the one line of standard output, and its log --
    each line led by its level, and what the command prints -- on standard
    error."""
    guest.command(
        "probe",
        "import logging\n"
        "def main(context):\n"
        "    logging.getLogger('guildbotics').warning('careful')\n"
        "    print('printed')\n"
        "    return context.pipe.upper()\n",
    )

    finished = subprocess.run(
        [sys.executable, "-m", "guildbotics.guest.entry"],
        input=_request(guest, "probe"),
        capture_output=True,
        text=True,
        env=guest.environ(),
        cwd=guest.workspace,
        check=True,
        timeout=60,
    )

    (line,) = finished.stdout.splitlines()
    reply = CommandReply.model_validate(json.loads(line))
    assert reply.failure is None
    assert reply.text_output == "THE INPUT"
    assert {"WARNING careful", "printed"} <= set(finished.stderr.splitlines())


def test_the_host_interrupts_the_entry_with_sigterm(guest):
    """The command is cancelled, and the entry still says how it ended --
    interrupted, which the host leaves to the work's next run rather than
    counting a failure."""
    guest.command(
        "probe",
        "import asyncio\n"
        "import logging\n"
        "async def main(context):\n"
        "    logging.getLogger('guildbotics').warning('working')\n"
        "    await asyncio.Event().wait()\n",
    )
    with subprocess.Popen(
        [sys.executable, "-m", "guildbotics.guest.entry"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        env=guest.environ(),
        cwd=guest.workspace,
    ) as process:
        assert process.stdin and process.stderr
        process.stdin.write(_request(guest, "probe"))
        process.stdin.close()
        log = []
        while "WARNING working" not in log:
            line = process.stderr.readline()
            assert line, log
            log.append(line.rstrip("\n"))
        process.send_signal(signal.SIGTERM)
        stdout, stderr = process.communicate(timeout=60)

    assert process.returncode == 0
    (line,) = stdout.splitlines()
    reply = CommandReply.model_validate(json.loads(line))
    assert reply.failure is not None
    assert reply.failure.type == "InterruptedForStop"
    assert reply.failure.command is False
    assert "INFO The command was interrupted for the server to stop." in stderr


@pytest.mark.asyncio
async def test_a_command_cancelling_its_own_task_is_not_an_interruption(
    guest, monkeypatch
):
    """Only the host's SIGTERM is an interruption the work's next run takes
    over: a cancellation the command's own code lets through is not one."""
    monkeypatch.setattr(interruption, "_requested", False)
    guest.command(
        "probe",
        "import asyncio\n"
        "async def main():\n"
        "    child = asyncio.create_task(asyncio.Event().wait())\n"
        "    await asyncio.sleep(0)\n"
        "    child.cancel()\n"
        "    await child\n",
    )
    handler = signal.getsignal(signal.SIGTERM)
    try:
        with pytest.raises(asyncio.CancelledError):
            await guest.run("probe", serve=True)
    finally:
        signal.signal(signal.SIGTERM, handler)
