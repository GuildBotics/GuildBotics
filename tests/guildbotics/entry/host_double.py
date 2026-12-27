"""The host on the far side of a command's window, for tests that run the
command execution machinery from its entry.

A test describes what the host resolved -- the member, the brain slots, the
commands (:class:`~guildbotics.intelligences.agent_runtime.wire.ResolvedGuest`)
-- and runs a :class:`~guildbotics.intelligences.agent_runtime.wire.CommandRequest`
through :func:`guildbotics.guest.entry.run`, as the host does. The command
reaches the host over HTTP, at :class:`HostDouble`, which checks every call
against the wire's arguments and answers it as the host does: the turns it
starts, their conversations, the records they write and the member commands
they run. An AI CLI tool a turn starts is the test's own executable, which the
host puts on the turn's ``PATH`` (:meth:`HostDouble.tool`).
"""

from __future__ import annotations

import json
import os
import sys
import threading
from collections.abc import Callable, Mapping
from dataclasses import asdict, dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

from pydantic import TypeAdapter

from guildbotics.commands.registry import get_command_extensions
from guildbotics.guest import entry, gateway_relays
from guildbotics.guest.host_client import HostClient
from guildbotics.intelligences.agent_runtime.models import (
    AgentEvent,
    ConversationKey,
    ConversationRecord,
    ResumePolicy,
)
from guildbotics.intelligences.agent_runtime.wire import (
    COMMAND_ENV,
    HOST_ARGUMENTS,
    HOST_TOKEN_ENV,
    HOST_URL_ENV,
    MEMBER_BROKER_TOKEN_ENV,
    RESOLVED_GUEST_ENV,
    CommandAccess,
    CommandFacts,
    CommandReply,
    CommandRequest,
    CredentialEntry,
    EventEntry,
    IoEntry,
    RecordArguments,
    ResolvedBrain,
    ResolvedGuest,
    SummaryEntry,
)
from guildbotics.intelligences.cli_agents import cli_agent_info
from guildbotics.utils.fileio import get_template_path

_RECORD = TypeAdapter(ConversationRecord)
TOKEN = "window-token"


class Refused(Exception):
    """What a handler raises for the host to refuse the call with
    ``category`` (``refused`` unless said) and ``message``."""

    def __init__(
        self,
        message: str,
        category: str = "refused",
        details: Mapping[str, Any] | None = None,
    ) -> None:
        super().__init__(message)
        self.category = category
        self.details = dict(details or {})


class Turned(Exception):
    """What a handler raises for the host to answer with ``status`` and the
    bare ``body``, as the host turns away a call it does not read (one larger
    than it takes: 413)."""

    def __init__(self, status: int, body: bytes = b"") -> None:
        super().__init__(status)
        self.status = status
        self.body = body


class Gone(Exception):
    """What a handler raises for the host to drop the call unanswered, as
    a host that went away does."""


@dataclass
class MemberRun:
    """A member command the command ran through the window."""

    arguments: list[str]
    stdin: str


Handler = Callable[[dict[str, Any]], Any]


class HostDouble:
    """The host's window, served over HTTP on the loopback.

    ``calls`` is every call, in order, by name and arguments; ``entries``
    what the command had the host record; ``conversations`` the ledger of
    conversations by key; ``members`` the member commands it ran. A test
    replaces how a call is answered with :meth:`on`.
    """

    def __init__(self, root: Path) -> None:
        self.root = root
        self.home = root / "turn-home"
        self.home.mkdir(parents=True, exist_ok=True)
        self.bin = root / "turn-bin"
        self.bin.mkdir(parents=True, exist_ok=True)
        self.calls: list[tuple[str, dict[str, Any]]] = []
        self.entries: list[Any] = []
        self.conversations: dict[ConversationKey, ConversationRecord] = {}
        self.members: list[MemberRun] = []
        self.member_answers: list[tuple[tuple[str, ...], Any]] = []
        self.turn_env: dict[str, str] = {}
        self.turn_files: dict[str, str] = {}
        self.refusal = ""
        self.evidence: list[dict[str, Any]] = []
        self.completed = False
        self._grants = 0
        self._active: str | None = None
        self._handlers: dict[str, Handler] = {
            "begin_turn": self._begin_turn,
            "wait_instruction": lambda _: {"id": "", "text": ""},
            "instruction_ack": lambda _: None,
            "end_turn": self._end_turn,
            "record": self._record,
            "resolve": self._resolve,
            "save": self._save,
            "mark_unhealthy": self._mark_unhealthy,
            "member": self._member,
            "evidence": lambda _: self.evidence,
            "require_completion": self._require_completion,
            "record_completed": self._require_completion,
            "record_completion_missing": lambda _: None,
            "decision_evaluated": lambda _: None,
            "acquire_inference": lambda _: None,
            "required_io": lambda _: None,
        }
        self._lock = threading.Lock()
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._request_handler())
        # Shutting down waits for the loop's next poll.
        self._thread = threading.Thread(
            target=self._server.serve_forever, args=(0.02,), daemon=True
        )
        self._thread.start()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self._server.server_address[1]}/host"

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()

    def instruct(self, text: str) -> None:
        messages = [{"id": "offer", "text": text}]
        self.on(
            "wait_instruction",
            lambda _: messages.pop() if messages else {"id": "", "text": ""},
        )

    def complete_after(self, *checks: bool) -> None:
        """Answer the run's completion checks in turn: recorded for ``True``."""
        answers = iter(checks)
        self.completed = True

        def require_completion(_: dict[str, Any]) -> None:
            if not next(answers):
                raise Refused("Run completion has not been recorded.")

        self.on("require_completion", require_completion)

    def deliveries(self) -> list[tuple[str, bool]]:
        return [
            (args["id"], args["delivered"])
            for name, args in self.calls
            if name == "instruction_ack"
        ]

    def on(self, name: str, handler: Handler) -> None:
        """Answer the calls named ``name`` with ``handler`` from now on."""
        assert name in HOST_ARGUMENTS, name
        self._handlers[name] = handler

    def tool(self, name: str, source: str) -> Path:
        """Install the AI CLI tool ``name`` the turns start: a Python program
        of ``source``, on the ``PATH`` the host gives every turn."""
        path = self.bin / name
        path.write_text(f"#!{sys.executable}\n{source}", encoding="utf-8")
        path.chmod(0o755)
        return path

    def answer_member(self, prefix: tuple[str, ...], answer: Any) -> None:
        """Answer the member commands whose arguments start with ``prefix``
        with ``answer``: a JSON result, a ``MemberCommandResult``-shaped
        dict (with ``exit_code``), or a callable of the arguments and stdin."""
        self.member_answers.insert(0, (prefix, answer))

    def names(self) -> list[str]:
        """The calls, by name, in order."""
        return [name for name, _ in self.calls]

    def events(self) -> list[AgentEvent]:
        """The turn events recorded, in order."""
        return [entry.event for entry in self.entries if isinstance(entry, EventEntry)]

    def io(self, io_type: str) -> list[dict[str, Any]]:
        """The payloads of the requests or responses of ``io_type``."""
        return [
            entry.payload
            for entry in self.entries
            if isinstance(entry, IoEntry) and entry.io_type == io_type
        ]

    def summaries(self) -> list[SummaryEntry]:
        return [entry for entry in self.entries if isinstance(entry, SummaryEntry)]

    def credentials(self) -> list[CredentialEntry]:
        return [entry for entry in self.entries if isinstance(entry, CredentialEntry)]

    def conversation(self) -> ConversationRecord:
        """The one conversation the command's turns had."""
        (record,) = self.conversations.values()
        return record

    # -- the calls -------------------------------------------------------

    def _begin_turn(self, arguments: dict[str, Any]) -> dict[str, Any]:
        if self._active is not None:
            raise Refused("A turn of this command is running.")
        self._grants += 1
        self._active = f"turn-grant-{self._grants}"
        # The login the host lends the turn: its gateway, as the tool's
        # catalog entry names it.
        broker = cli_agent_info(arguments["tool"]).provision.credential_broker
        gateway = (
            dict.fromkeys(
                broker.base_url_env, f"http://gateway.test{broker.base_url_path}"
            )
            if broker is not None
            else {}
        )
        return {
            "turn_grant": self._active,
            "env": {
                "PATH": f"{self.bin}{os.pathsep}{os.environ.get('PATH', '')}",
                MEMBER_BROKER_TOKEN_ENV: "member-token",
                **gateway,
                **self.turn_env,
            },
            "cwd": arguments["cwd"],
            "home": str(self.home),
            "mounts": {arguments["cwd"]: True},
            "turn_files": dict(self.turn_files),
            "member": {
                "name": "guildbotics_member",
                "url": "http://127.0.0.1:1/mcp",
                "authorization": "Bearer member-token",
            },
        }

    def _end_turn(self, arguments: dict[str, Any]) -> dict[str, Any]:
        if arguments["turn_grant"] != self._active:
            raise Refused("The turn grant is invalid or expired.")
        self._active = None
        return {"refusal": self.refusal}

    def _record(self, arguments: dict[str, Any]) -> None:
        self.entries.extend(RecordArguments.model_validate(arguments).entries)

    def _resolve(self, arguments: dict[str, Any]) -> dict[str, Any]:
        key = ConversationKey(**arguments["key"])
        policy = ResumePolicy(arguments["policy"])
        record = self.conversations.get(key)
        usable = (
            record is not None and record.healthy and bool(record.provider_session_id)
        )
        if policy is ResumePolicy.RESUME and not usable:
            raise Refused("The conversation has no healthy provider session to resume.")
        if record is None:
            record = ConversationRecord(key=key, model=arguments.get("model", ""))
        elif policy is ResumePolicy.FRESH:
            record.rotate("fresh")
        elif policy is ResumePolicy.AUTO and not record.healthy:
            record.rotate(record.rotation_reason or "unhealthy_session")
        if arguments.get("model"):
            record.model = arguments["model"]
        self.conversations[key] = record
        return asdict(record)

    def _save(self, arguments: dict[str, Any]) -> dict[str, Any]:
        record = _RECORD.validate_python(arguments["record"])
        self.conversations[record.key] = record
        return asdict(record)

    def _mark_unhealthy(self, arguments: dict[str, Any]) -> dict[str, Any]:
        record = _RECORD.validate_python(arguments["record"])
        record.healthy = False
        record.rotation_reason = arguments["reason"]
        self.conversations[record.key] = record
        return asdict(record)

    def _member(self, arguments: dict[str, Any]) -> dict[str, Any]:
        run = MemberRun(list(arguments["arguments"]), arguments.get("stdin", ""))
        self.members.append(run)
        for prefix, scripted in self.member_answers:
            if tuple(run.arguments[: len(prefix)]) == prefix:
                answer = (
                    scripted(run.arguments, run.stdin)
                    if callable(scripted)
                    else scripted
                )
                if isinstance(answer, dict) and "exit_code" in answer:
                    return answer
                return {"exit_code": 0, "stdout": json.dumps(answer), "stderr": ""}
        raise AssertionError(f"Unexpected member command: {run.arguments}")

    def _require_completion(self, _: dict[str, Any]) -> None:
        if not self.completed:
            raise Refused("Run completion has not been recorded.")

    # -- the server ------------------------------------------------------

    def _request_handler(self) -> type[BaseHTTPRequestHandler]:
        host = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                name = self.path.rsplit("/", 1)[-1]
                body = self.rfile.read(int(self.headers["Content-Length"]))
                arguments = json.loads(body)
                if self.headers.get("Authorization") != f"Bearer {TOKEN}":
                    self._send(401, {"error": {"category": "refused"}})
                    return
                if name not in HOST_ARGUMENTS:
                    self._send(
                        404,
                        {"error": {"category": "refused", "message": "Unknown."}},
                    )
                    return
                # What the wire forbids, the host refuses.
                HOST_ARGUMENTS[name].model_validate(arguments)
                with host._lock:
                    host.calls.append((name, arguments))
                    try:
                        result = host._handlers[name](arguments)
                    except Gone:
                        self.close_connection = True
                        return
                    except Turned as exc:
                        self.send_response(exc.status)
                        self.send_header("Content-Length", str(len(exc.body)))
                        self.end_headers()
                        self.wfile.write(exc.body)
                        return
                    except Refused as exc:
                        self._send(
                            400,
                            {
                                "error": {
                                    "category": exc.category,
                                    "message": str(exc),
                                    "details": exc.details,
                                }
                            },
                        )
                        return
                self._send(200, {"result": result})

            def _send(self, status: int, payload: Any) -> None:
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, format: str, *args: Any) -> None:
                pass

        return Handler


def bundled_commands(language: str) -> dict[str, str]:
    """The bundled commands, by name, as the host resolves them for a member
    of a team in ``language``: by extension, then the team's language, then
    English, then no language."""
    root = get_template_path() / "commands"
    extensions = get_command_extensions()
    names = {
        path.relative_to(root).with_name(path.name.split(".")[0]).as_posix()
        for path in root.rglob("*")
        if path.suffix in extensions and ".metadata" not in path.name
    }
    commands = {}
    for name in names:
        for extension in extensions:
            found = [
                root / f"{name}{variant}{extension}"
                for variant in (f".{language}", ".en", "")
                if (root / f"{name}{variant}{extension}").is_file()
            ]
            if found:
                commands[name] = str(found[0])
                break
    return commands


@dataclass
class Guest:
    """A command's isolated environment, as the host boots it: what the host
    resolved for the member ``person_id``, written where the environment
    reads it, and its window to ``host``."""

    root: Path
    host: HostDouble
    monkeypatch: Any
    person_id: str = "aiko"
    member: dict[str, Any] = field(default_factory=dict)
    project: dict[str, Any] = field(default_factory=lambda: {"name": "demo"})
    language: str = "en"
    brains: dict[str, dict[str, Any]] = field(default_factory=dict)
    commands: dict[str, str] = field(default_factory=dict)
    clone_paths: dict[str, str] = field(default_factory=dict)
    inference_urls: dict[str, str] = field(default_factory=dict)
    inference_keys: dict[str, str] = field(default_factory=dict)

    def __post_init__(self) -> None:
        self.member = {
            "person_id": self.person_id,
            "name": self.person_id.title(),
            "is_active": True,
            **self.member,
        }
        self.workspace = self.root / "work"
        self.workspace.mkdir(parents=True, exist_ok=True)
        self.command_dir = self.root / "commands"
        self.command_dir.mkdir(parents=True, exist_ok=True)
        self.clone = self.root / "clones" / self.person_id
        self.clone.mkdir(parents=True, exist_ok=True)
        self.clone_paths.setdefault(self.person_id, str(self.clone))
        # The image's own trust roots, whatever the machine running the test has.
        self.system_ca = self.root / "system-ca.crt"
        self.system_ca.write_text("system authority\n", encoding="utf-8")
        self.monkeypatch.setattr(gateway_relays, "SYSTEM_CA", self.system_ca)

    def ai_cli(self, slot: str, adapter: str, **definition: Any) -> None:
        """Resolve the brain slot ``slot`` to the AI CLI tool ``adapter``. Claude
        Code runs in the microVM that is its own, as the host sets it up."""
        if adapter == "claude":
            for name, value in {
                "PATH": f"{self.host.bin}{os.pathsep}{os.environ['PATH']}",
                "GUILDBOTICS_CLAUDE_POLICY": "policy-1",
                "GUILDBOTICS_CLAUDE_CONTRACT": "claude-ai",
            }.items():
                self.monkeypatch.setenv(name, value)
        self.brains[slot] = {
            "kind": "ai_cli",
            "slot": slot,
            "definition": {"adapter": adapter, **definition},
        }

    def model(self, slot: str, definition: dict[str, Any]) -> None:
        """Resolve the brain slot ``slot`` to the model ``definition``."""
        self.brains[slot] = {"kind": "model", "slot": slot, "definition": definition}

    def command(self, name: str, source: str, *, suffix: str = ".py") -> Path:
        """Write the command ``name`` the host resolved, of ``source``."""
        path = self.command_dir / f"{name}{suffix}"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(source, encoding="utf-8")
        self.commands[name] = str(path)
        return path

    def table(self) -> dict[str, str]:
        """The commands the host resolved: the test's own over the bundled."""
        return {**bundled_commands(self.language), **self.commands}

    def facts(self, **fields: Any) -> CommandFacts:
        return CommandFacts(
            **{
                "person_id": self.person_id,
                "run_id": "run-1",
                "work_kind": "manual",
                "work_identity": "run-1",
                "trace_id": "trace-1",
                "access": CommandAccess(),
                "mounts": {self.root.as_posix(): True},
                **fields,
            }
        )

    def environ(self, facts: CommandFacts | None = None) -> dict[str, str]:
        """The environment of a process the host starts for ``facts``."""
        self.boot(facts or self.facts())
        return dict(os.environ)

    def boot(self, facts: CommandFacts) -> HostClient:
        """Set up the environment as the host boots it for ``facts``."""
        resolved = ResolvedGuest(
            language=self.language,
            project=self.project,
            member=self.member,
            brains={
                slot: ResolvedBrain.model_validate(brain)
                for slot, brain in self.brains.items()
            },
            commands=self.table(),
            clone_paths=self.clone_paths,
            inference_urls=self.inference_urls,
            inference_keys=self.inference_keys,
        )
        path = self.root / "resolved.json"
        path.write_text(resolved.model_dump_json(), encoding="utf-8")
        self.monkeypatch.setenv(RESOLVED_GUEST_ENV, str(path))
        self.monkeypatch.setenv(HOST_URL_ENV, self.host.url)
        self.monkeypatch.setenv(HOST_TOKEN_ENV, TOKEN)
        self.monkeypatch.setenv(COMMAND_ENV, facts.dump())
        return HostClient(self.host.url, TOKEN)

    async def run(
        self,
        name: str,
        *args: str,
        pipe: str = "",
        cwd: Path | None = None,
        invocation: Any = None,
        wants_result: bool = True,
        child: bool = False,
        serve: bool = False,
        **facts: Any,
    ) -> CommandReply:
        """Run the command ``name`` the host resolved, as the host asks the
        environment to, and say how it ended; as a subcommand a command
        started by its name (``child``), when said; with ``serve``, as the
        entry's process does, interrupted when the host sends it
        ``SIGTERM``."""
        command_facts = self.facts(**facts)
        client = self.boot(command_facts)
        request = CommandRequest(
            path=self.table()[name],
            name=name,
            args=list(args),
            cwd=(cwd or self.workspace).as_posix(),
            pipe=pipe,
            invocation=invocation,
            wants_result=wants_result,
        )
        if serve:
            return await entry.serve(request, command_facts, client)
        return await entry.run(request, command_facts, client, child=child)
