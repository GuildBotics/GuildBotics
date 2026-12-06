"""Command metadata domain models and parsing.

This module owns the command-domain knowledge for interpreting command source
metadata: the ``inputs`` policy, the declared access, subcommand entries and
Python ``main`` signatures. It depends only on the command package and shared
utilities, never on the App API wire models.
"""

from __future__ import annotations

import ast
import shlex
from collections.abc import Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import Any, get_args

from guildbotics.commands.errors import CommandError
from guildbotics.commands.registry import get_command_extensions
from guildbotics.intelligences.agent_runtime.wire import CommandAccess, InspectionScope

DEFINED_ARGS_VALUES = ("auto", "hidden")
EXTRA_ARGS_VALUES = ("hidden", "optional")
MESSAGE_VALUES = ("hidden", "optional", "required")

PYTHON_COMMAND_METADATA_NAME = "COMMAND_METADATA"


@dataclass(frozen=True)
class CommandInputPolicy:
    """How a command accepts caller-supplied input.

    Mirrors the ``inputs`` frontmatter/metadata block. This is the domain model
    used by the runtime catalog and validation; the App API converts it to its
    wire ``CommandInputs`` model.
    """

    defined_args: str = "auto"
    extra_args: str = "hidden"
    message: str = "optional"


def parse_command_access(metadata: dict[str, Any]) -> CommandAccess:
    """Parse and validate the ``read_only`` / ``inspects`` metadata.

    Args:
        metadata: The command's metadata mapping.

    Returns:
        The declared access.

    Raises:
        CommandError: If either field is invalid.
    """
    read_only = metadata.get("read_only", False)
    if not isinstance(read_only, bool):
        raise CommandError("Command 'read_only' must be true or false.")
    inspects = metadata.get("inspects", [])
    if not isinstance(inspects, list) or not all(
        scope in get_args(InspectionScope) for scope in inspects
    ):
        allowed = ", ".join(get_args(InspectionScope))
        raise CommandError(f"Command 'inspects' must be a list of: {allowed}.")
    return CommandAccess(read_only=read_only, inspects=frozenset(inspects))


def parse_command_input_policy(value: Any) -> CommandInputPolicy:
    """Parse and validate an ``inputs`` metadata block.

    Args:
        value: The raw ``inputs`` value from command metadata.

    Returns:
        The validated input policy.

    Raises:
        CommandError: If the block or any field is invalid.
    """
    if value is None:
        return CommandInputPolicy()
    if not isinstance(value, dict):
        raise CommandError("Command 'inputs' must be a mapping.")

    allowed = {"defined_args", "extra_args", "message"}
    unknown = set(value) - allowed
    if unknown:
        names = ", ".join(sorted(str(key) for key in unknown))
        raise CommandError(f"Command 'inputs' has unsupported fields: {names}.")

    defined_args = _validate_choice(value, "defined_args", DEFINED_ARGS_VALUES, "auto")
    extra_args = _validate_choice(value, "extra_args", EXTRA_ARGS_VALUES, "hidden")
    message = _validate_choice(value, "message", MESSAGE_VALUES, "optional")
    return CommandInputPolicy(
        defined_args=defined_args,
        extra_args=extra_args,
        message=message,
    )


def _validate_choice(
    mapping: dict[str, Any], key: str, choices: tuple[str, ...], default: str
) -> str:
    if key not in mapping:
        return default
    value = mapping[key]
    if value not in choices:
        allowed = ", ".join(choices)
        raise CommandError(f"Command 'inputs.{key}' must be one of: {allowed}.")
    return str(value)


def normalize_command_entry(entry: Any) -> dict[str, Any]:
    """Normalize a declarative subcommand entry into its mapping form."""
    if isinstance(entry, str):
        words = shlex.split(entry)
        if not words:
            raise CommandError("Command entry string cannot be empty.")
        return {"path": words[0], "args": words[1:]}
    if isinstance(entry, dict):
        normalized = dict(entry)
        if "command" in normalized:
            command = normalize_command_entry(str(normalized.pop("command")))
            normalized = {**command, **normalized}
        return normalized
    raise CommandError("Command entry must be a mapping or string.")


def command_output_name(
    config: dict[str, Any], anchor_name: str, command_index: int
) -> str:
    """Return the runtime output name for a normalized subcommand entry."""
    name = config.get("name")
    if name:
        return str(name)

    path_value = config.get("path")
    if path_value:
        path = Path(str(path_value))
        if path.name.startswith(".") and path.stem:
            return path.stem
        return path.stem or path.name

    return f"{anchor_name}__{command_index}"


def command_source_name(reference: str, language_code: str = "") -> str:
    """Return the source basename used by unnamed inline outputs."""
    path = Path(reference)
    name = path.stem if path.suffix.lower() in get_command_extensions() else path.name
    for locale in (language_code, "en"):
        if locale and name.endswith(f".{locale}"):
            return name[: -len(locale) - 1]
    return name


def command_entries(metadata: dict[str, Any]) -> list[Any]:
    """Return the command's declared subcommand entries in run order."""
    raw_commands = metadata.get("commands")
    if raw_commands is None:
        return []
    if isinstance(raw_commands, Sequence) and not isinstance(
        raw_commands, (str, bytes)
    ):
        return list(raw_commands)
    return [raw_commands]


def find_main_function(
    module: ast.Module,
) -> ast.FunctionDef | ast.AsyncFunctionDef | None:
    """Return the top-level ``main`` function definition, if any."""
    for node in module.body:
        if (
            isinstance(node, ast.FunctionDef | ast.AsyncFunctionDef)
            and node.name == "main"
        ):
            return node
    return None


def parse_python_metadata_from_module(module: ast.Module) -> dict[str, Any]:
    """Read the static ``COMMAND_METADATA`` mapping from a Python module AST.

    Metadata discovery must never import a command module because its top-level
    code may have side effects. Only a literal mapping is accepted so catalog
    reads and editor validation remain deterministic.

    Args:
        module: Parsed Python module.

    Returns:
        The declared metadata, or an empty mapping when none is declared.

    Raises:
        CommandError: If the declaration is duplicated, dynamic, or not a
            string-keyed mapping.
    """
    declarations = [
        value
        for node in module.body
        if (value := _assigned_metadata_value(node)) is not None
    ]
    if not declarations:
        return {}
    if len(declarations) > 1:
        raise CommandError(
            f"Python command must declare {PYTHON_COMMAND_METADATA_NAME} at most once."
        )
    try:
        value = ast.literal_eval(declarations[0])
    except (ValueError, TypeError, MemoryError, RecursionError) as exc:
        raise CommandError(
            f"Python command {PYTHON_COMMAND_METADATA_NAME} must be a static literal mapping."
        ) from exc
    if not isinstance(value, dict) or any(not isinstance(key, str) for key in value):
        raise CommandError(
            f"Python command {PYTHON_COMMAND_METADATA_NAME} must be a string-keyed mapping."
        )
    return value


def _assigned_metadata_value(node: ast.stmt) -> ast.expr | None:
    if isinstance(node, ast.Assign) and len(node.targets) == 1:
        target = node.targets[0]
    elif isinstance(node, ast.AnnAssign):
        target = node.target
    else:
        return None
    if isinstance(target, ast.Name) and target.id == PYTHON_COMMAND_METADATA_NAME:
        return node.value
    return None
