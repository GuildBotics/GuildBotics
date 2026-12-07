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
