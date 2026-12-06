from __future__ import annotations

from pathlib import Path

from guildbotics.commands.errors import CommandError
from guildbotics.runtime.context import Context


def resolve_named_command(context: Context, identifier: str) -> Path:
    """Resolve a logical command name to an on-disk prompt or script."""
    path = context.resolved_commands.get(identifier)
    if path is None:
        raise CommandError(f"Command '{identifier}' was not resolved by the host.")
    return Path(path)


def resolve_command_reference(base_dir: Path, value: str, context: Context) -> Path:
    """Resolve a command reference relative to a base directory or by name."""
    if value in context.resolved_commands:
        return Path(context.resolved_commands[value])
    resolved_anchor = str((base_dir / value).resolve())
    if resolved_anchor in context.resolved_commands.values():
        return Path(resolved_anchor)
    raise CommandError(f"Command '{value}' was not resolved by the host.")
