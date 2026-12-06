"""What a command file declares, read with the parsers the guest validates
command sources with."""

from __future__ import annotations

import ast
from pathlib import Path

from guildbotics.commands.metadata import (
    parse_command_access,
    parse_python_metadata_from_module,
)
from guildbotics.intelligences.agent_runtime.wire import CommandAccess
from guildbotics.utils.fileio import load_markdown_with_frontmatter, load_yaml_file


def declared_access(path: Path) -> CommandAccess:
    """The access the command at ``path`` declares for its turns.

    Raises:
        CommandError: If the declaration is invalid.
    """
    if path.suffix == ".py":
        source = path.read_text(encoding="utf-8")
        metadata = parse_python_metadata_from_module(ast.parse(source))
    elif path.suffix == ".md":
        metadata = load_markdown_with_frontmatter(path)
    else:
        loaded = load_yaml_file(path)
        metadata = loaded if isinstance(loaded, dict) else {}
    # A key without a value declares nothing, as the host reads it.
    return parse_command_access(
        {key: value for key, value in metadata.items() if value is not None}
    )
