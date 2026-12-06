import json
import os
from pathlib import Path

import yaml  # type: ignore

GUILDBOTICS_CONFIG_DIR = "GUILDBOTICS_CONFIG_DIR"
RESOLVED_GUEST_ENV = "GUILDBOTICS_RESOLVED_GUEST"

# Installed launchers may enter through a symlink/junction. Canonicalize the
# trusted package once, before any mount inspection, and share that spelling.
PACKAGE_ROOT = Path(__file__).resolve().parent.parent


def get_member_clone_path(person_id: str) -> Path:
    """Return the member's working clone, as the host resolved it."""
    data = json.loads(Path(os.environ[RESOLVED_GUEST_ENV]).read_text(encoding="utf-8"))
    if data["member"]["person_id"] != person_id:
        raise ValueError("A guest can only use its resolved member clone path.")
    return Path(data["clone_paths"][person_id])


def get_template_path() -> Path:
    """
    Get the path to the templates directory.
    Returns:
        Path: The path to the templates directory.
    """
    return PACKAGE_ROOT / "templates"


def get_primary_config_path(path: Path) -> Path:
    """The path of ``path`` in the workspace's configuration, which the host
    mounts at ``GUILDBOTICS_CONFIG_DIR``; it may not exist."""
    return Path(os.environ[GUILDBOTICS_CONFIG_DIR]) / path


def _get_config_path(path: Path) -> Path:
    """
    Resolve the configuration path by searching in priority order.

    Returns the first existing file from the following locations:
    1. Primary config path (GUILDBOTICS_CONFIG_DIR or CONFIG_PATH)
    2. Template path (returned even if not found)

    Args:
        path (Path): The relative path to the configuration file.

    Returns:
        Path: An absolute path to an existing file, or the template path fallback.
    """
    p = get_primary_config_path(path)
    if p.exists():
        return p

    return get_template_path() / path


def get_config_path(path_str: str, language_code: str | None = None) -> Path:
    """
    Get the configuration path, with optional language-specific localization.

    If language_code is provided, searches for files in this order:
    1. File with language code suffix (e.g., "config.ja.yaml")
    2. English file with ".en" suffix (e.g., "config.en.yaml")
    3. File without suffix (fallback)

    Each search uses _get_config_path() to check multiple locations.

    Args:
        path_str (str): The relative path to the configuration file.
        language_code (str | None): The language code for localization (optional).

    Returns:
        Path: The absolute path to the configuration file.
    """
    if language_code:
        p = Path(path_str)
        new_path = _get_config_path(p.with_stem(f"{p.stem}.{language_code}"))
        if new_path.exists():
            return new_path
        new_path = _get_config_path(p.with_stem(f"{p.stem}.en"))
        if new_path.exists():
            return new_path

    return _get_config_path(Path(path_str))


def get_person_config_path(
    person_id, path_str: str, language_code: str | None = None
) -> Path:
    """
    Get the configuration path for a specific person.
    Args:
        person_id (str): The ID of the person.
        path_str (str): The relative path to the configuration file.
        language_code (str | None): The language code for localization (optional).
    Returns:
        Path: The absolute path to the configuration file.
    """

    from guildbotics.utils.person_id import validate_person_id

    p = get_config_path(
        f"team/members/{validate_person_id(person_id)}/{path_str}", language_code
    )
    if p.exists():
        return p
    return get_config_path(path_str, language_code)


def load_markdown_with_frontmatter(file: Path) -> dict:
    """
    Load a Markdown file with YAML front matter and return as dict.
    Front matter keys are parsed as key-value pairs, and the body is stored under 'body'.

    Args:
        file (Path): Path to the Markdown file.

    Returns:
        dict: Parsed front matter with 'body' key for the markdown body.
    """
    with file.open("r", encoding="utf-8") as f:
        content = f.read()

    # Split front matter and body, tolerating different newline styles
    front_matter = ""
    body = content

    if content.startswith("---"):
        lines = content.splitlines(keepends=True)
        if lines and lines[0].strip("\r\n") == "---":
            front_lines = []
            closing_index = None

            for idx, line in enumerate(lines[1:], start=1):
                if line.strip("\r\n") == "---":
                    closing_index = idx
                    break
                front_lines.append(line)

            if closing_index is not None:
                front_matter = "".join(front_lines)
                body = "".join(lines[closing_index + 1 :])

    # Parse front matter as YAML
    metadata = yaml.safe_load(front_matter) if front_matter.strip() else {}

    # Ensure metadata is a dict
    if not isinstance(metadata, dict):
        metadata = {}

    # Add body
    metadata["body"] = body.strip()

    return metadata


def load_yaml_file(file: Path) -> dict | list[dict]:
    with file.open("r", encoding="utf-8") as f:
        return yaml.safe_load(f)
