from pathlib import Path

from guildbotics.utils.fileio import (
    get_person_config_path,
    load_markdown_with_frontmatter,
)


def command_config(person_id: str, name: str, language_code: str) -> dict:
    """The frontmatter and body of the person's command ``name`` (a name, or
    the path of a ``.md`` file)."""
    if name.endswith(".md"):
        path = Path(name)
    else:
        path = get_person_config_path(person_id, f"commands/{name}.md", language_code)
    return load_markdown_with_frontmatter(path)
