"""What the entry cannot produce on this machine: a download above the limit
the host already bounds, the attachment names table, and a case-insensitive
destination (``tests/guildbotics/entry/test_member_downloads.py`` drives the
rest as the host does)."""

from __future__ import annotations

import io
import re
import sys
from pathlib import Path
from zipfile import ZipFile

import pytest

from guildbotics.guest import artifact_archive
from guildbotics.utils.i18n_tool import t


def _archive(files: dict[str, bytes]) -> bytes:
    output = io.BytesIO()
    with ZipFile(output, "w") as bundle:
        for path, content in files.items():
            bundle.writestr(path, content)
    return output.getvalue()


def test_an_archive_above_the_limit_is_refused(monkeypatch, tmp_path) -> None:
    monkeypatch.setattr(artifact_archive, "MAX_ARTIFACT_BYTES", 16)
    monkeypatch.setattr(
        sys, "stdin", io.TextIOWrapper(io.BytesIO(_archive({"a": b"x" * 64})))
    )

    assert artifact_archive.main([str(tmp_path / "artifact")]) == 1
    assert not (tmp_path / "artifact").exists()


@pytest.mark.parametrize(
    "name", ["../up.png", "a/b.png", "a\b.png", "c:d.png", "..", " ", "a\nb"]
)
def test_an_attachment_not_named_by_one_plain_file_name_is_written_by_its_id(
    tmp_path, name
) -> None:
    written = artifact_archive.place_attachment(
        io.BytesIO(b"png"), tmp_path / "out", name, "atc_1"
    )

    assert written == (tmp_path / "out" / "atc_1").resolve()
    assert [path.name for path in tmp_path.rglob("*")] == ["out", "atc_1"]
    assert written.read_bytes() == b"png"


def test_case_alias_collision_is_translated_and_preserves_the_first_file(
    monkeypatch, tmp_path
) -> None:
    original = Path.open
    original_exists = Path.exists
    destination = tmp_path / "artifact"
    destination.mkdir()
    (destination / "A.txt").write_bytes(b"first")

    def absent_during_preflight(path):
        return False if path.name == "a.txt" else original_exists(path)

    def insensitive_open(path, mode="r", *args, **kwargs):
        if mode == "xb" and path.name == "a.txt":
            path = path.with_name("A.txt")
        return original(path, mode, *args, **kwargs)

    monkeypatch.setattr(Path, "open", insensitive_open)
    monkeypatch.setattr(Path, "exists", absent_during_preflight)
    target = destination / "a.txt"
    with pytest.raises(
        artifact_archive.ArtifactError,
        match=re.escape(t("cli.member.artifact_exists", path=str(target))),
    ):
        artifact_archive.extract_artifact(
            io.BytesIO(_archive({"a.txt": b"second"})), destination
        )
    assert (destination / "A.txt").read_bytes() == b"first"
    assert [entry.name for entry in destination.iterdir()] == ["A.txt"]


@pytest.mark.parametrize("second", ["a/", "a/child"])
def test_case_alias_parent_collision_is_translated(monkeypatch, tmp_path, second):
    original = Path.mkdir
    original_exists = Path.exists
    destination = tmp_path / "artifact"
    destination.mkdir()
    (destination / "A").write_bytes(b"first")

    def absent_during_preflight(path):
        return False if path.name == "a" else original_exists(path)

    def insensitive_mkdir(path, *args, **kwargs):
        if path.name == "a" and path.with_name("A").is_file():
            raise FileExistsError(str(path))
        return original(path, *args, **kwargs)

    monkeypatch.setattr(Path, "mkdir", insensitive_mkdir)
    monkeypatch.setattr(Path, "exists", absent_during_preflight)
    with pytest.raises(artifact_archive.ArtifactError):
        artifact_archive.extract_artifact(
            io.BytesIO(_archive({second: b"second"})), destination
        )
    assert [entry.name for entry in destination.iterdir()] == ["A"]
    assert (destination / "A").read_bytes() == b"first"
