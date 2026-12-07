from pathlib import Path

from guildbotics.utils.fileio import load_markdown_with_frontmatter


def command_config(path: str) -> dict:
    """The frontmatter and body of the markdown command the host resolved at
    ``path``."""
    return load_markdown_with_frontmatter(Path(path))
