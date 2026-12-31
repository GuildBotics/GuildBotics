"""Claude Code stream-json adapter."""

from __future__ import annotations

import asyncio
import json
import os
import re
from contextlib import ExitStack, suppress
from dataclasses import replace
from datetime import UTC, datetime
from logging import getLogger
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import Any, NoReturn

from guildbotics.guest.claude_login import (
    CHECK_FAILED,
    OTHER_CONTRACT,
    READY,
    SIGNED_OUT,
    STATUS_COMMAND,
    STATUS_SECONDS,
    login_state,
)
from guildbotics.guest.provider_process import (
    StreamJsonAdapter,
    StreamJsonProcess,
    as_dict,
    continuation,
    publish,
    terminal_reply,
    turn_deadline,
)
from guildbotics.guest.turn import (
    MEMBER_TOOL_TIMEOUT_SECONDS,
    Turn,
    TurnBroker,
    TurnError,
    start_turn,
)
from guildbotics.intelligences.agent_runtime.models import (
    TURN_TIMEOUT_SECONDS,
    AgentEvent,
    AgentEventKind,
    AgentExecutionContext,
    AgentRuntimeError,
    AgentRuntimeErrorCategory,
    AgentTerminalResult,
    ConversationRecord,
    EventSink,
    background_work_event,
    context_compaction_event,
    model_and_effort,
)
from guildbotics.intelligences.agent_runtime.wire import (
    MEMBER_BROKER_TOKEN_ENV,
)
from guildbotics.utils.i18n_tool import t
from guildbotics.utils.process_limits import STREAM_READ_LIMIT

_LABEL = "Claude Code"
# Set by the host in the environment that is Claude Code's own. The turn is
# not root there, and the managed settings put every tool in the CLI's sandbox:
# what they do not allow is refused, and a repository's settings, which may
# name another login or run a helper outside the sandbox, are not read. The
# value names those settings, whose hook prints it when a session starts: a
# CLI is given its work only once it has printed it, and so applied them.
_POLICY_ENV = "GUILDBOTICS_CLAUDE_POLICY"
#: Which of the person's contracts pays for the turn.
_CONTRACT_ENV = "GUILDBOTICS_CLAUDE_CONTRACT"
# What starts a session without any work in it, as the Agent SDK does before
# it has a prompt.
_INITIALIZE = {
    "type": "control_request",
    "request_id": "initialize",
    "request": {"subtype": "initialize", "hooks": None},
}
# How long a CLI starting may print nothing: its hook only prints.
_START_SECONDS = 60.0
_PERMISSION_MODE = "dontAsk"
#: The effort-mapping keys Claude Code can act on: the model it runs and the
#: effort level it runs at.
_EFFORT_SETTING_KEYS = frozenset({"model", "effort"})
#: The levels `claude --help` advertises for `--effort`.
_EFFORT_VALUES = frozenset({"low", "medium", "high", "xhigh", "max"})
#: Claude Code's tools whose work goes on after their call returns.
_BACKGROUND_TOOLS = frozenset({"Monitor", "ScheduleWakeup"})
_LOGGER = getLogger(__name__)
_SESSION_LIMIT_PATTERN = re.compile(
    r"\AYou've hit your session limit"
    r"(?:\s*·\s*(?P<retry_after_text>resets\s+\d{1,2}:\d{2}\s*(?:am|pm)"
    r"\s+\((?P<retry_after_timezone>[^()\r\n]+)\)))?\s*\Z",
    re.IGNORECASE,
)


class ClaudeStreamJsonAdapter(StreamJsonAdapter):
    name = "claude-stream-json"

    def __init__(
        self,
        *,
        executable: str = "claude",
        timeout: float = TURN_TIMEOUT_SECONDS,
    ) -> None:
        super().__init__(executable=executable, timeout=timeout)

    async def _run_active_turn(
        self,
        prompt: str,
        context: AgentExecutionContext,
        conversation: ConversationRecord,
        emit: EventSink,
    ) -> AgentTerminalResult:
        with ExitStack() as files:
            repository = (
                _repository_arguments(context.cwd, files)
                if context.prepared_checkout
                else []
            )
            return await self._run_session(
                prompt, context, conversation, emit, repository
            )

    async def _run_session(
        self,
        prompt: str,
        context: AgentExecutionContext,
        conversation: ConversationRecord,
        emit: EventSink,
        repository: list[str],
    ) -> AgentTerminalResult:
        policy = os.environ.get(_POLICY_ENV, "")
        self._environment = await start_turn(context, "claude", own_login=True)
        await self._confirm_contract(self._environment)
        broker = self._environment.broker
        args = [
            self._executable,
            "-p",
            "--input-format",
            "stream-json",
            "--output-format",
            "stream-json",
            "--verbose",
            "--include-partial-messages",
            "--replay-user-messages",
            "--setting-sources",
            "user",
            "--permission-mode",
            _PERMISSION_MODE,
            "--mcp-config",
            _claude_mcp_config(broker),
            "--strict-mcp-config",
            *repository,
        ]
        _warn_unusable_effort_settings(context)
        setting_args, effective_effort = _effort_arguments(context, conversation)
        args.extend(setting_args)
        if conversation.provider_session_id:
            args.extend(("--resume", conversation.provider_session_id))
        try:
            self._process = await self._environment.run(*args, limit=STREAM_READ_LIMIT)
        except TurnError as exc:
            await self._close_environment()
            raise AgentRuntimeError(
                AgentRuntimeErrorCategory.PROCESS,
                f"Could not start Claude Code: {exc}",
            ) from exc
        process = self._process
        output = StreamJsonProcess(process, _LABEL)
        events: list[AgentEvent] = []
        session_id = conversation.provider_session_id
        reported_model = ""
        terminal_output = ""
        usage: dict[str, int] = {}
        last_message: dict[str, Any] = {}
        terminal_seen = False
        retry_error: AgentRuntimeError | None = None
        active_items: dict[str, AgentEvent] = {}
        background = False

        def write(message: dict[str, Any]) -> None:
            process.stdin.write(
                (json.dumps(message, ensure_ascii=False) + "\n").encode()
            )

        def write_user(text: str) -> None:
            content = [{"type": "text", "text": text}]
            write({"type": "user", "message": {"role": "user", "content": content}})

        replay: asyncio.Future[bool] | None = None
        pending = ""

        async def deliver(text: str) -> bool:
            nonlocal replay, pending
            pending = text
            replay = asyncio.get_running_loop().create_future()
            try:
                write_user(text)
                await process.stdin.drain()
            except OSError:
                replay.set_result(False)
                raise
            return await replay

        policy_event = AgentEvent(
            AgentEventKind.APPROVAL,
            "policy",
            approval=_PERMISSION_MODE,
            details={"bash_sandbox": True},
        )

        async def flush() -> None:
            # A CLI that ended already says why in what it printed.
            with suppress(OSError):
                await process.stdin.drain()

        async def give_work(environment: Turn) -> None:
            events.append(policy_event)
            await publish(emit, policy_event)
            write_user(broker.prompt(prompt))
            await flush()
            environment.listen(deliver)

        protected = False
        write(_INITIALIZE)
        await flush()
        try:
            async with turn_deadline(_LABEL, self._timeout, self.interrupt) as restart:
                while (raw := await self._next_event(output, protected)) is not None:
                    if not protected:
                        if policy and _applied_policy(raw) == policy:
                            protected = True
                            await give_work(self._environment)
                        elif _past_start(raw):
                            await self._refuse_unprotected()
                    if (
                        raw.get("type") == "user"
                        and raw.get("isReplay")
                        and replay
                        and not replay.done()
                    ):
                        content = as_dict(raw.get("message")).get("content")
                        if content == [{"type": "text", "text": pending}]:
                            replay.set_result(True)
                            terminal_seen = False
                    session_id = str(raw.get("session_id", "") or session_id)
                    conversation.provider_session_id = session_id
                    reported_model = _reported_model(raw) or reported_model
                    error = _structured_error(raw) or _rate_limit_event_error(raw)
                    if error is not None:
                        if error.category is AgentRuntimeErrorCategory.RATE_LIMITED:
                            # An error naming the exact reset instant wins over
                            # one that only knows the CLI's next retry delay.
                            if retry_error is None or "retry_after_at" in error.details:
                                retry_error = error
                        else:
                            raise error
                    if raw.get("type") == "assistant" and not raw.get(
                        "parent_tool_use_id"
                    ):
                        message = as_dict(raw.get("message"))
                        if message.get("usage"):
                            last_message = message
                    if not background and (tool := _background_tool(raw)):
                        # Claude Code may not resume a session that ran work
                        # in the background, even work it saw end.
                        background = True
                        event = background_work_event(session_id, {"tool": tool})
                        events.append(event)
                        await publish(emit, event)
                    for decoded in _decode_events(raw, session_id):
                        event = decoded
                        if event.item_id and event.name == "started":
                            active_items[event.item_id] = event
                        elif event.item_id and event.name == "completed":
                            started = active_items.pop(event.item_id, None)
                            if started is not None:
                                event = replace(
                                    event,
                                    kind=started.kind,
                                    command=started.command,
                                    path=started.path,
                                    details={**started.details, **event.details},
                                )
                        events.append(event)
                        await publish(emit, event)
                    if raw.get("type") == "result":
                        terminal_seen = True
                        terminal_output = str(raw.get("result", "") or "").strip()
                        usage = _usage(raw.get("usage"))
                        usage.update(
                            _context(last_message, as_dict(raw.get("modelUsage")))
                        )
                        if bool(raw.get("is_error")):
                            if retry_error is not None:
                                raise retry_error
                            if session_limit := _session_limit_error(terminal_output):
                                raise session_limit
                            raise AgentRuntimeError(
                                AgentRuntimeErrorCategory.PROCESS,
                                terminal_output
                                or "Claude Code returned an error result.",
                                details={"subtype": raw.get("subtype")},
                                rotate_session=True,
                            )
                        if replay is None or replay.done():
                            text = await continuation(
                                context, emit, session_id, restart
                            )
                            if not text:
                                break
                            # The turn it starts ends with a result after its
                            # replay; until then the last result is not its.
                            pending, terminal_seen, retry_error = text, False, None
                            replay = asyncio.get_running_loop().create_future()
                            write_user(text)
                            await process.stdin.drain()
                            continue
                        # Claude can read a queued line after this result and
                        # start another turn in the same stream.
                        continue
        finally:
            if replay and not replay.done():
                replay.set_result(False)
            process.stdin.close()
            await self._environment.stop_listening()
            await output.finish()
            await self._close_environment()
            self._process = None
        returncode = output.returncode(terminal_seen=terminal_seen)
        if returncode != 0:
            raise AgentRuntimeError(
                AgentRuntimeErrorCategory.PROCESS,
                f"Claude Code exited with code {returncode}: {output.stderr or 'no output'}",
                details={"returncode": returncode},
                rotate_session=True,
            )
        if not terminal_seen:
            raise AgentRuntimeError(
                AgentRuntimeErrorCategory.PROTOCOL,
                "Claude Code stream ended without a terminal result event.",
                rotate_session=True,
            )
        if not session_id:
            raise AgentRuntimeError(
                AgentRuntimeErrorCategory.PROTOCOL,
                "Claude Code returned no session id.",
                rotate_session=True,
            )
        return AgentTerminalResult(
            output=terminal_reply(_LABEL, terminal_output),
            events=tuple(events),
            provider_session_id=session_id,
            finish_reason="completed",
            usage=usage,
            stderr=output.stderr,
            returncode=returncode,
            model=reported_model,
            # Claude does not report effort; use the value sent on this turn.
            effort=effective_effort,
        )

    async def _confirm_contract(self, environment: Turn) -> None:
        """Ask the CLI, as the turn is about to start it, whose login it has: a
        login that is not the chosen contract's, or that it cannot tell, could
        charge someone the person did not choose."""
        state = CHECK_FAILED
        with suppress(TurnError, TimeoutError):
            process = self._process = await environment.run(
                self._executable, *STATUS_COMMAND[1:], limit=STREAM_READ_LIMIT
            )
            try:
                output, _ = await asyncio.wait_for(
                    process.communicate(), STATUS_SECONDS
                )
            finally:
                await self._stop_provider()
                self._process = None
            contract = os.environ.get(_CONTRACT_ENV, "")
            state = login_state(process.returncode, output, contract)
        if state == READY:
            return
        await self._close_environment()
        if state == SIGNED_OUT:
            reason = t("intelligences.cli_agent.claude_login.signed_out")
        elif state == OTHER_CONTRACT:
            reason = t("intelligences.cli_agent.claude_login.other_contract")
        else:
            reason = t("intelligences.cli_agent.claude_login.check_failed")
        # The host gives this machine no more such work until the person has
        # looked at its login.
        raise AgentRuntimeError(AgentRuntimeErrorCategory.AUTHENTICATION, reason)

    async def _next_event(
        self, output: StreamJsonProcess, protected: bool
    ) -> dict[str, Any] | None:
        """The CLI's next event, which one not yet ``protected`` prints soon."""
        try:
            return await asyncio.wait_for(
                output.next_event(), None if protected else _START_SECONDS
            )
        except TimeoutError:
            return await self._refuse_unprotected()

    async def _refuse_unprotected(self) -> NoReturn:
        """Stop a CLI that did not show that it applied its settings."""
        await self._stop_provider()
        raise AgentRuntimeError(
            AgentRuntimeErrorCategory.CONFIGURATION,
            t("intelligences.cli_agent.claude_unprotected"),
        )


def _repository_arguments(root: Path, files: ExitStack) -> list[str]:
    """Load CLAUDE.md and its imports while keeping project and local settings
    disabled. Never load .claude itself as a plugin: it may supply hooks,
    servers or settings. Expose only skills under a stable plugin name.
    """
    args = [
        "--add-dir",
        str(root),
        "--settings",
        json.dumps({"env": {"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD": "1"}}),
    ]
    skills = root / ".claude" / "skills"
    if skills.is_dir():
        plugin = Path(files.enter_context(TemporaryDirectory())) / "repo-skills"
        plugin.mkdir()
        (plugin / "skills").symlink_to(skills, target_is_directory=True)
        args.extend(("--plugin-dir", str(plugin)))
    return args


def _applied_policy(raw: dict[str, Any]) -> str:
    """The managed settings a session start's hook says are applied, if any."""
    if raw.get("subtype") != "hook_response" or raw.get("hook_event") != "SessionStart":
        return ""
    return str(raw.get("stdout", "")).strip()


def _past_start(raw: dict[str, Any]) -> bool:
    """Whether the CLI is past its start, which prints only system messages,
    the answer to the initialization and the error it ends with."""
    if raw.get("type") == "system":
        return raw.get("subtype") == "init"
    return raw.get("type") != "control_response" and not raw.get("is_error")


def _claude_mcp_config(broker: TurnBroker) -> str:
    """Build the only MCP configuration Claude may load for this process."""
    return json.dumps(
        {
            "mcpServers": {
                broker.name: {
                    "type": "http",
                    "url": os.environ.get("GUILDBOTICS_CLAUDE_MCP_URL", broker.url),
                    "timeout": MEMBER_TOOL_TIMEOUT_SECONDS * 1000,
                    "headers": {
                        "Authorization": f"Bearer ${{{MEMBER_BROKER_TOKEN_ENV}}}"
                    },
                    "alwaysLoad": True,
                }
            }
        },
        separators=(",", ":"),
    )


def _applied_effort_settings(context: AgentExecutionContext) -> dict[str, Any]:
    """The effort settings this adapter can really impose, normalized.

    Silent by design: warning about unusable settings happens in the run path.
    """
    return model_and_effort(context, _EFFORT_VALUES)


def _reported_model(raw: dict[str, Any]) -> str:
    """The model Claude Code names for the session, from its init event."""
    if raw.get("type") != "system" or raw.get("subtype") != "init":
        return ""
    return str(raw.get("model", "") or "")


def _effort_arguments(
    context: AgentExecutionContext, conversation: ConversationRecord
) -> tuple[list[str], str]:
    """Build model and effort flags and return the effort actually sent."""
    settings = _applied_effort_settings(context)
    args: list[str] = []
    model = str(settings.get("model", ""))
    if not model and conversation.provider_session_id:
        model = conversation.effective_model
    if model:
        args.extend(("--model", model))
    effort = str(settings.get("effort", ""))
    if not effort and conversation.provider_session_id:
        effort = conversation.effective_effort
    if effort:
        args.extend(("--effort", effort))
    return args, effort


def _warn_unusable_effort_settings(context: AgentExecutionContext) -> None:
    """Report requested settings this adapter cannot act on."""
    unknown = sorted(set(context.provider_options) - _EFFORT_SETTING_KEYS)
    if unknown:
        _LOGGER.warning(
            "Ignoring unsupported Claude Code effort settings: %s", ", ".join(unknown)
        )
    effort = str(context.provider_options.get("effort", "") or "").strip()
    if effort and "effort" not in _applied_effort_settings(context):
        _LOGGER.warning("Ignoring unsupported Claude Code effort '%s'.", effort)


def _structured_error(raw: dict[str, Any]) -> AgentRuntimeError | None:
    # An error the CLI does not retry is on the assistant message alone.
    retried = raw.get("type") == "system" and raw.get("subtype") == "api_retry"
    category = str(raw.get("error", "") or "")
    if not retried and raw.get("type") != "assistant":
        return None
    details = {
        "attempt": raw.get("attempt"),
        "max_retries": raw.get("max_retries"),
        "retry_delay_ms": raw.get("retry_delay_ms"),
        "error_status": raw.get("error_status"),
    }
    if category in {
        "authentication_failed",
        "oauth_org_not_allowed",
        "account_on_hold",
    }:
        return AgentRuntimeError(
            AgentRuntimeErrorCategory.AUTHENTICATION,
            "Claude Code authentication failed.",
            details=details,
            rotate_session=True,
        )
    if retried and category == "rate_limit":
        try:
            delay = max(0, int(raw.get("retry_delay_ms", 0) or 0))
        except TypeError, ValueError:
            delay = 0
        details["retry_after_seconds"] = delay / 1000
        return AgentRuntimeError(
            AgentRuntimeErrorCategory.RATE_LIMITED,
            "Claude Code rate limit is active.",
            details=details,
            rotate_session=False,
        )
    return None


#: ``rate_limit_info`` fields worth carrying into details, snake_cased.
_RATE_LIMIT_INFO_KEYS = (
    ("rateLimitType", "rate_limit_type"),
    ("utilization", "utilization"),
    ("overageStatus", "overage_status"),
    ("isUsingOverage", "is_using_overage"),
)


def _rate_limit_info(raw: dict[str, Any]) -> dict[str, Any]:
    if raw.get("type") != "rate_limit_event":
        return {}
    return as_dict(raw.get("rate_limit_info"))


def _rate_limit_event_details(info: dict[str, Any]) -> dict[str, Any]:
    details: dict[str, Any] = {"status": str(info.get("status", "") or "")}
    for source, target in _RATE_LIMIT_INFO_KEYS:
        if source in info:
            details[target] = info[source]
    if resets_at := _epoch_to_iso(info.get("resetsAt")):
        details["retry_after_at"] = resets_at
    return details


def _rate_limit_event_error(raw: dict[str, Any]) -> AgentRuntimeError | None:
    """Normalize a non-allowed unified rate-limit signal to the shared error.

    Claude Code derives ``rate_limit_event`` from the API's unified rate-limit
    response headers at the start of every turn.  A non-allowed status names
    the binding window and its exact reset instant, which downstream retry
    scheduling prefers over the parsed human text of the terminal message.
    """
    info = _rate_limit_info(raw)
    status = str(info.get("status", "") or "")
    if not status or status == "allowed":
        return None
    return AgentRuntimeError(
        AgentRuntimeErrorCategory.RATE_LIMITED,
        "Claude Code rate limit is active.",
        details=_rate_limit_event_details(info),
        rotate_session=False,
    )


def _epoch_to_iso(raw: Any) -> str:
    """The instant ``raw`` names in epoch seconds, or ``""`` for none a clock has."""
    try:
        epoch = int(raw or 0)
        if epoch <= 0:
            return ""
        return datetime.fromtimestamp(epoch, UTC).isoformat()
    except TypeError, ValueError, OverflowError, OSError:
        return ""


def _session_limit_error(message: str) -> AgentRuntimeError | None:
    """Normalize Claude Code's terminal subscription-limit result."""
    match = _SESSION_LIMIT_PATTERN.fullmatch(message)
    if match is None:
        return None
    details = {
        key: value
        for key in ("retry_after_text", "retry_after_timezone")
        if (value := str(match.group(key) or "").strip())
    }
    return AgentRuntimeError(
        AgentRuntimeErrorCategory.RATE_LIMITED,
        "Claude Code session limit is active.",
        details=details,
        rotate_session=False,
    )


def _background_tool(raw: dict[str, Any]) -> str:
    """The tool of a call in ``raw`` that starts work in the background, if any.

    Claude Code runs a subagent in the background unless the call says not
    to, and a shell command when it says to.
    """
    if raw.get("type") != "assistant":
        return ""
    content = as_dict(raw.get("message")).get("content")
    for block in content if isinstance(content, list) else []:
        if not isinstance(block, dict) or block.get("type") != "tool_use":
            continue
        name = str(block.get("name", "") or "")
        background = as_dict(block.get("input")).get("run_in_background")
        if (
            name in _BACKGROUND_TOOLS
            or background is True
            or (name == "Agent" and background is not False)
        ):
            return name
    return ""


def _decode_events(raw: dict[str, Any], session_id: str) -> list[AgentEvent]:
    events: list[AgentEvent] = []
    event_type = str(raw.get("type", ""))
    subtype = str(raw.get("subtype", ""))
    if event_type == "system" and subtype == "init":
        events.append(
            AgentEvent(
                AgentEventKind.PROCESS,
                "initialized",
                provider_session_id=session_id,
                details={"model": raw.get("model"), "tools": raw.get("tools", [])},
            )
        )
    if event_type == "system" and subtype == "compact_boundary":
        events.append(
            context_compaction_event(
                session_id,
                {
                    "provider_event": subtype,
                    "compact_metadata": raw.get("compact_metadata", {}),
                },
            )
        )
    # Every turn opens with an allowed rate_limit_event; only the ones that
    # carry information beyond "still fine" — a utilization reading or a
    # non-allowed status — earn a diagnostics record.
    if info := _rate_limit_info(raw):
        status = str(info.get("status", "") or "")
        if status != "allowed" or "utilization" in info:
            events.append(
                AgentEvent(
                    AgentEventKind.TURN,
                    "rate_limit_status",
                    provider_session_id=session_id,
                    details=_rate_limit_event_details(info),
                )
            )
    if event_type == "stream_event":
        delta = as_dict(as_dict(raw.get("event")).get("delta"))
        if delta.get("type") == "text_delta":
            events.append(
                AgentEvent(
                    AgentEventKind.ASSISTANT,
                    "delta",
                    message=str(delta.get("text", "") or ""),
                    provider_session_id=session_id,
                )
            )
    if event_type == "assistant":
        message = as_dict(raw.get("message"))
        content: list[Any] = (
            message["content"] if isinstance(message.get("content"), list) else []
        )
        for block in content:
            if not isinstance(block, dict):
                continue
            if block.get("type") == "tool_use":
                tool_name = str(block.get("name", "") or "")
                tool_input = as_dict(block.get("input"))
                path = _tool_path(tool_input)
                if tool_name in {"Edit", "MultiEdit", "NotebookEdit", "Write"}:
                    kind = AgentEventKind.FILE_CHANGE
                elif tool_name == "Bash":
                    kind = AgentEventKind.COMMAND
                else:
                    kind = AgentEventKind.TOOL
                events.append(
                    AgentEvent(
                        kind,
                        "started",
                        provider_session_id=session_id,
                        item_id=str(block.get("id", "") or ""),
                        command=str(tool_input.get("command", "") or tool_name),
                        path=path,
                        details={"tool": tool_name},
                    )
                )
            elif block.get("type") == "text":
                events.append(
                    AgentEvent(
                        AgentEventKind.ASSISTANT,
                        "completed",
                        message=str(block.get("text", "") or ""),
                        provider_session_id=session_id,
                    )
                )
    if event_type == "user":
        user_message = as_dict(raw.get("message"))
        user_content: list[Any] = (
            user_message["content"]
            if isinstance(user_message.get("content"), list)
            else []
        )
        for block in user_content:
            if isinstance(block, dict) and block.get("type") == "tool_result":
                events.append(
                    AgentEvent(
                        AgentEventKind.TOOL,
                        "completed",
                        message=_content_text(block.get("content")),
                        provider_session_id=session_id,
                        item_id=str(block.get("tool_use_id", "") or ""),
                        details={"is_error": bool(block.get("is_error"))},
                    )
                )
    if event_type == "result":
        events.append(
            AgentEvent(
                AgentEventKind.TURN,
                "completed",
                message=str(raw.get("result", "") or ""),
                provider_session_id=session_id,
                usage=_usage(raw.get("usage")),
                details={"subtype": subtype, "is_error": bool(raw.get("is_error"))},
            )
        )
    return events


def _content_text(value: Any) -> str:
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return "".join(
            str(item.get("text", "")) for item in value if isinstance(item, dict)
        )
    return ""


def _tool_path(tool_input: dict[str, Any]) -> str:
    for key in ("file_path", "notebook_path", "path"):
        value = tool_input.get(key)
        if isinstance(value, str) and value:
            return value
    return ""


def _context(message: dict[str, Any], models: dict[str, Any]) -> dict[str, int]:
    counts = _usage(message.get("usage"))
    if "input_tokens" not in counts:
        return {}
    # The modelUsage key may include [1m] even when the message model does not.
    name = message.get("model")
    window = next(
        (
            data.get("contextWindow")
            for key, data in models.items()
            if isinstance(data, dict)
            and name
            and (key == name or data.get("canonicalModel") == name)
        ),
        None,
    )
    used = (
        counts["input_tokens"]
        + counts.get("cached_input_tokens", 0)
        + counts.get("cache_creation_input_tokens", 0)
    )
    context = {"context_used_tokens": used}
    if isinstance(window, int) and window > 0:
        context["context_size_tokens"] = window
    return context


def _usage(value: Any) -> dict[str, int]:
    raw = as_dict(value)
    output: dict[str, int] = {}
    for key in (
        "input_tokens",
        "output_tokens",
        "cache_creation_input_tokens",
        "cache_read_input_tokens",
    ):
        if key not in raw:
            continue
        try:
            target = "cached_input_tokens" if key == "cache_read_input_tokens" else key
            output[target] = max(0, int(raw.get(key, 0) or 0))
        except TypeError, ValueError:
            continue
    return output
