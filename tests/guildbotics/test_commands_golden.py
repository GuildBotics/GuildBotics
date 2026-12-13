"""What a command declares, as the guest parses it and the host too
(``records/golden/commands.json``).

The fixture's inputs are written by hand. Which file a name runs and the team
a command runs in are the host's alone (``go/internal/config/golden_test.go``)
and written by hand too; what a command declares is written by this module:
``uv run --no-sync python -m tests.guildbotics.test_commands_golden`` writes
it again, after a bundled command or the guest's parse changed.
"""

from __future__ import annotations

import ast
import json
import tempfile
from pathlib import Path

import pytest

from guildbotics.commands.errors import CommandError
from guildbotics.commands.metadata import parse_python_metadata_from_module
from guildbotics.commands.registry import get_command_extensions
from guildbotics.utils.fileio import get_template_path
from tests.guildbotics.command_metadata import declared_access

GOLDEN = Path(__file__).resolve().parents[2] / "records" / "golden" / "commands.json"
FIXTURE = json.loads(GOLDEN.read_text(encoding="utf-8"))


def is_command_source_path(path: Path) -> bool:
    """Whether ``path`` is a command's source rather than a metadata file."""
    stem = path.with_suffix("").name
    is_reserved_metadata = stem.endswith(".metadata") or ".metadata." in stem
    return path.suffix.lower() in get_command_extensions() and not is_reserved_metadata


def _relative(path: Path | None, roots: dict[str, Path]) -> str | None:
    if path is None:
        return None
    for name, root in roots.items():
        if path.is_relative_to(root):
            return f"{name}/{path.relative_to(root).as_posix()}"
    raise AssertionError(path)


def _access(path: Path) -> dict | None:
    """What the command declares, or None when the declaration is refused."""
    try:
        declared = declared_access(path)
    except CommandError:
        return None
    return {"read_only": declared.read_only, "inspects": sorted(declared.inspects)}


def _python_metadata(source: str) -> dict | None:
    """The module's declaration, or None when it is refused."""
    try:
        found = parse_python_metadata_from_module(ast.parse(source))
    except CommandError:
        return None
    return json.loads(json.dumps(found, default=str))


def bundled() -> dict:
    """What the bundled commands resolve to and declare."""
    commands = get_template_path() / "commands"
    files = sorted(
        p for p in commands.rglob("*") if p.is_file() and is_command_source_path(p)
    )
    roots = {"templates": get_template_path()}
    return {
        "access": {_relative(p, roots): _access(p) for p in files},
        "python_metadata": {
            _relative(p, roots): _python_metadata(p.read_text(encoding="utf-8"))
            for p in files
            if p.suffix == ".py"
        },
    }


def python_source(case: dict, root: Path) -> dict:
    """What a module declares, as the Python version reads it."""
    metadata = _python_metadata(case["source"])
    path = root / "command.py"
    path.write_text(case["source"], encoding="utf-8", newline="")
    return {
        "metadata": metadata,
        "access": _access(path) if metadata is not None else None,
    }


def _write(root: Path, files: dict[str, str]) -> None:
    for name, text in files.items():
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")


def workspace(case: dict, root: Path) -> dict:
    """What a workspace's own commands declare."""
    config = root / "config"
    _write(config, case["config"])
    return {
        name: _access(config / name)
        for name in sorted(case["config"])
        if name.startswith("commands/") and is_command_source_path(config / name)
    }


def test_the_bundled_commands_are_as_the_fixture_has_them():
    expected = FIXTURE["bundled"]
    assert bundled() == {key: expected[key] for key in ("access", "python_metadata")}


@pytest.mark.parametrize("case", FIXTURE["python_sources"], ids=lambda c: c["id"])
def test_a_module_declares_as_the_fixture_has_it(case, tmp_path):
    assert python_source(case, tmp_path) == case["expected"]


@pytest.mark.parametrize("case", FIXTURE["workspaces"], ids=lambda c: c["id"])
def test_a_workspace_is_read_as_the_fixture_has_it(case, tmp_path):
    assert workspace(case, tmp_path) == case["expected"]["access"]


def main() -> None:
    """Write what the fixture's commands declare again from its inputs."""
    fixture = dict(FIXTURE)
    fixture["bundled"] = {**fixture["bundled"], **bundled()}
    for case in fixture["python_sources"]:
        case["expected"] = python_source(case, Path(tempfile.mkdtemp()))
    for case in fixture["workspaces"]:
        case["expected"]["access"] = workspace(case, Path(tempfile.mkdtemp()))
    GOLDEN.write_text(
        json.dumps(fixture, ensure_ascii=False, indent=1) + "\n", encoding="utf-8"
    )


if __name__ == "__main__":
    main()
