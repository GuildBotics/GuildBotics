"""What a member command reads or writes inside a command's environment, as
the host starts it there: ``python -m guildbotics.guest.artifact_archive
<destination> [<name> <id>]`` writes the download on standard input (a CI
artifact unpacked, or a ticket's attachment as one file) and says where as
JSON; ``python -m guildbotics.guest.attachment_upload <path> <limit>`` writes
an image's bytes, exiting 2 when it is above the limit and 1 when it is no
readable file."""

from __future__ import annotations

import io
import json
import os
import stat
import subprocess
import sys
from pathlib import Path
from typing import Any
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

import pytest

from guildbotics.guest.artifact_archive import MAX_ARTIFACT_BYTES
from guildbotics.utils.i18n_tool import t

_ARCHIVE = (sys.executable, "-m", "guildbotics.guest.artifact_archive")


def _archive(files: dict[str, bytes]) -> bytes:
    output = io.BytesIO()
    with ZipFile(output, "w") as bundle:
        for path, content in files.items():
            bundle.writestr(path, content)
    return output.getvalue()


def _write(
    data: bytes, *arguments: str, cwd: Path | None = None
) -> subprocess.CompletedProcess[bytes]:
    return subprocess.run(
        [*_ARCHIVE, *arguments],
        input=data,
        cwd=cwd,
        capture_output=True,
        check=False,
        timeout=60,
    )


def test_the_environment_unpacks_the_archive_it_is_given(tmp_path: Path) -> None:
    destination = tmp_path / "artifact"
    output = io.BytesIO()
    with ZipFile(output, "w") as bundle:
        bundle.writestr("report/error.md", b"details")
        bundle.writestr("logs/", b"")

    done = _write(output.getvalue(), str(destination))

    assert done.returncode == 0, done.stderr
    written = destination.resolve() / "report" / "error.md"
    assert json.loads(done.stdout) == {
        "destination": str(destination.resolve()),
        "files": [str(written)],
    }
    assert written.read_bytes() == b"details"
    assert (destination / "logs").is_dir()


def _bomb() -> bytes:
    """An archive of a few hundred KiB that expands beyond the limit."""
    output = io.BytesIO()
    chunk = bytes(1 << 20)
    with (
        ZipFile(output, "w", ZIP_DEFLATED) as bundle,
        bundle.open("zeros", "w", force_zip64=True) as member,
    ):
        for _ in range(MAX_ARTIFACT_BYTES // len(chunk) + 1):
            member.write(chunk)
    return output.getvalue()


def _link() -> bytes:
    output = io.BytesIO()
    with ZipFile(output, "w") as bundle:
        member = ZipInfo("link")
        member.external_attr = (stat.S_IFLNK | 0o777) << 16
        bundle.writestr(member, "/etc/passwd")
    return output.getvalue()


@pytest.mark.parametrize(
    ("archive", "reason"),
    [
        (lambda: _archive({"../outside.txt": b"escape"}), "artifact_path"),
        (lambda: _archive({"./": b""}), "artifact_path"),
        (lambda: _archive({".": b""}), "artifact_path"),
        (_link, "artifact_symlink"),
        (lambda: _archive({"a": b"file", "a/child": b"child"}), "artifact_duplicate"),
        (lambda: _archive({"a/child": b"child", "a": b"file"}), "artifact_duplicate"),
        (lambda: _archive({"a": b"file", "a/": b""}), "artifact_duplicate"),
        (lambda: _archive({"a/": b"", "a": b"file"}), "artifact_duplicate"),
        (lambda: b"no archive", "artifact_invalid"),
        (_bomb, "artifact_too_large"),
    ],
    ids=[
        "parent",
        "empty",
        "itself",
        "link",
        "file-then-child",
        "child-then-file",
        "file-then-directory",
        "directory-then-file",
        "no-zip",
        "too-large",
    ],
)
def test_an_archive_that_cannot_be_unpacked_safely_is_refused(
    tmp_path: Path, archive: Any, reason: str
) -> None:
    done = _write(archive(), str(tmp_path / "artifact"))

    assert (done.returncode, done.stdout) == (1, b"")
    # The message, up to what it names.
    message = t(f"cli.member.{reason}", path="\0", size="\0", limit="\0")
    assert message.split("\0")[0].strip().encode() in done.stderr
    assert not (tmp_path / "artifact").exists()
    assert not (tmp_path / "outside.txt").exists()


def test_what_is_already_in_the_destination_is_kept(
    tmp_path: Path, symlinks: None
) -> None:
    """A file already there, a file where a directory is to be, and a link
    out of the destination are refused before anything is written."""
    destination = tmp_path / "artifact"
    destination.mkdir()
    (destination / "kept").write_bytes(b"keep")
    (destination / "file").write_bytes(b"keep")
    elsewhere = tmp_path / "elsewhere"
    elsewhere.mkdir()
    (destination / "out").symlink_to(elsewhere)

    for files, message in [
        (
            {"good": b"g", "kept": b"second"},
            t("cli.member.artifact_exists", path=str(destination / "kept")),
        ),
        (
            {"good": b"g", "file/child": b"child"},
            t("cli.member.artifact_exists", path=str(destination / "file")),
        ),
        (
            {"good": b"g", "out/escape": b"escape"},
            t("cli.member.artifact_path", path="out/escape"),
        ),
    ]:
        done = _write(_archive(files), str(destination))

        assert done.returncode == 1
        assert message.encode() in done.stderr
    assert sorted(entry.name for entry in destination.iterdir()) == [
        "file",
        "kept",
        "out",
    ]
    assert (destination / "kept").read_bytes() == b"keep"
    assert list(elsewhere.iterdir()) == []


def test_the_environment_writes_an_attachment_as_one_file(tmp_path: Path) -> None:
    destination = tmp_path / "out"

    done = _write(b"png", str(destination), "screen.png", "atc_1")
    again = _write(b"other", str(destination), "screen.png", "atc_1")
    unnamed = _write(b"png", str(destination), "../a.png", "../b")

    assert done.returncode == 0, done.stderr
    written = destination.resolve() / "screen.png"
    assert json.loads(done.stdout) == {
        "destination": str(destination.resolve()),
        "files": [str(written)],
    }
    assert (again.returncode, written.read_bytes()) == (1, b"png")
    assert t("cli.member.attachment_exists", path=str(written)).encode() in again.stderr
    assert unnamed.returncode == 1
    assert t("cli.member.attachment_name").encode() in unnamed.stderr
    assert [path.name for path in destination.iterdir()] == ["screen.png"]


@pytest.mark.parametrize("attachment", [False, True])
@pytest.mark.parametrize("existing_file", [False, True])
def test_relative_download_destinations_are_resolved_in_the_command_directory(
    tmp_path: Path, attachment: bool, existing_file: bool
) -> None:
    directory = tmp_path / "command"
    directory.mkdir()
    destination = directory / "relative"
    if existing_file:
        destination.write_bytes(b"keep this file")
    arguments = ["relative"]
    data = b"contents"
    if attachment:
        arguments.extend(["download.txt", "atc_1"])
    else:
        data = _archive({"download.txt": data})

    result = _write(data, *arguments, cwd=directory)

    if existing_file:
        assert result.returncode == 1
        assert str(destination.resolve()).encode() in result.stderr
        assert destination.read_bytes() == b"keep this file"
    else:
        assert result.returncode == 0, result.stderr
        assert (destination / "download.txt").read_bytes() == b"contents"
    assert not (tmp_path / "relative").exists()


def test_an_image_is_read_whole_or_refused(tmp_path: Path) -> None:
    image = tmp_path / "画面 [1].png"
    content = b"\x89PNG\r\n\x1a\n\x00\xff"
    image.write_bytes(content)
    fifo = tmp_path / "pipe.png"
    os.mkfifo(fifo)

    def read(path: Path, limit: int) -> subprocess.CompletedProcess[bytes]:
        return subprocess.run(
            [
                sys.executable,
                "-m",
                "guildbotics.guest.attachment_upload",
                str(path),
                str(limit),
            ],
            capture_output=True,
            check=False,
            timeout=30,
        )

    result = read(image, len(content))
    assert (result.returncode, result.stdout) == (0, content)
    oversized = read(image, len(content) - 1)
    assert (oversized.returncode, oversized.stdout) == (2, b"")
    # A directory, a pipe that would block the reader, or nothing at all.
    for path in (tmp_path, fifo, tmp_path / "missing.png"):
        unreadable = read(path, len(content))
        assert (unreadable.returncode, unreadable.stdout) == (1, b"")
