"""The copy of a working directory a command works on, as the host has its
microVM make it and tell what changed: ``python -B -m
guildbotics.guest.worktree_copy <operation> <source> <copy> [<excluded>...]``
with the host's data on standard input, one JSON line per file on standard
output, and a refusal on standard error with a failing exit code.

``copy`` materializes the host's selection of a mounted directory; ``receive``
rebuilds a client's upload, history included, and mounts its ``.git``
read-only (``mount``, played by the test); ``changes`` reads what either
copied and tells what differs.
"""

from __future__ import annotations

import base64
import hashlib
import json
import os
import subprocess
import sys
import unicodedata
from pathlib import Path
from typing import Any

import pytest

_MODULE = (sys.executable, "-B", "-m", "guildbotics.guest.worktree_copy")
_MOUNT = """#!/bin/sh
printf '%s\\n' "$*" >> "$(dirname "$0")/mount.log"
"""


class Microvm:
    """The microVM's processes the host starts for one copy, in a controlled
    environment: no inherited Git settings, a home of its own, and the
    test's ``mount`` first on ``PATH``."""

    def __init__(self, root: Path) -> None:
        self.bin = root / "bin"
        self.bin.mkdir(parents=True)
        (self.bin / "mount").write_text(_MOUNT, encoding="utf-8")
        (self.bin / "mount").chmod(0o755)
        home = root / "home"
        home.mkdir()
        self.env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith(("GIT_", "GUILDBOTICS_"))
        }
        self.env.update(
            HOME=str(home),
            GIT_CONFIG_NOSYSTEM="1",
            PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}",
        )
        self.source = root / "source"
        self.copy = root / "copy"

    def run(
        self, operation: str, data: bytes, *excluded: str, source: Path | None = None
    ) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [
                *_MODULE,
                operation,
                str(source or self.source),
                str(self.copy),
                *excluded,
            ],
            input=data.decode(),
            capture_output=True,
            text=True,
            cwd="/",
            env=self.env,
            check=False,
            timeout=60,
        )

    def materialize(self, operation: str, data: Any, source: Path | None = None) -> str:
        """``copy`` or ``receive`` ``data``; what the host keeps to ask for
        the changes."""
        done = self.run(operation, json.dumps(data).encode(), source=source)
        assert done.returncode == 0, done.stderr
        return done.stdout

    def changes(
        self, copied: str, *excluded: str, source: Path | None = None
    ) -> list[dict[str, Any]]:
        done = self.run("changes", copied.encode(), *excluded, source=source)
        assert done.returncode == 0, done.stderr
        return [json.loads(line) for line in done.stdout.splitlines()]

    def mounts(self) -> list[str]:
        log = self.bin / "mount.log"
        return log.read_text(encoding="utf-8").splitlines() if log.exists() else []


@pytest.fixture
def vm(tmp_path: Path) -> Microvm:
    return Microvm(tmp_path / "vm")


def _tree(root: Path, files: dict[str, str]) -> Path:
    for name, content in files.items():
        (root / name).parent.mkdir(parents=True, exist_ok=True)
        (root / name).write_text(content, encoding="utf-8")
    return root


def _git(root: Path, *args: str, input: bytes | None = None) -> bytes:
    return subprocess.run(
        ["git", "-c", "user.name=Aiko", "-c", "user.email=aiko@example.test", *args],
        cwd=root,
        input=input,
        check=True,
        capture_output=True,
    ).stdout


def _repository(root: Path, tracked: dict[str, str]) -> Path:
    """A repository whose index holds ``tracked``; nothing needs committing."""
    _tree(root, tracked)
    _git(root, "init", "-q")
    _git(root, "add", "-f", "--", *tracked)
    return root


def _manifest(files: list[str], directories: list[str] = ()) -> dict[str, Any]:
    """The host's selection (``gb_base::worktree::list``)."""
    return {"directories": list(directories), "files": files, "repository": False}


def _paths(changes: list[dict[str, Any]]) -> list[tuple[str, bool]]:
    return [(each["path"], "deleted" in each) for each in changes]


def _b64(data: bytes) -> str:
    return base64.b64encode(data).decode()


# -- copy: the host's selection of a mounted directory ------------------------


def test_the_copy_is_the_selection_and_its_changes_are_what_differs(
    vm: Microvm, symlinks: None
) -> None:
    source = _tree(
        vm.source,
        {
            "same.txt": "s",
            "edit.txt": "e",
            "gone.txt": "g",
            "run.sh": "#!/bin/sh\n",
            "tool": "t",
            "unselected.txt": "u",
            "docs/shared/s.md": "s",
        },
    )
    (source / "tool").chmod(0o755)
    (source / "empty").mkdir()
    (source / "link").symlink_to(source / "same.txt")

    copied = vm.materialize(
        "copy",
        _manifest(
            ["edit.txt", "gone.txt", "run.sh", "same.txt", "tool"],
            ["docs", "empty"],
        ),
    )

    assert [json.loads(line) for line in copied.splitlines()] == [
        {
            "path": name,
            "sha256": hashlib.sha256((source / name).read_bytes()).hexdigest(),
            "executable": name == "tool",
        }
        for name in ["edit.txt", "gone.txt", "run.sh", "same.txt", "tool"]
    ]
    assert sorted(
        each.relative_to(vm.copy).as_posix() for each in vm.copy.rglob("*")
    ) == ["docs", "edit.txt", "empty", "gone.txt", "run.sh", "same.txt", "tool"]
    assert not (vm.copy / ".git").exists()

    (vm.copy / "edit.txt").write_text("edited", encoding="utf-8")
    (vm.copy / "gone.txt").unlink()
    (vm.copy / "run.sh").chmod(0o755)
    _tree(vm.copy, {"new/n.bin": "n", "mnt/data": "mounted"})
    (vm.copy / "made").symlink_to(vm.source)

    assert vm.changes(copied, "mnt") == [
        # The bit is the host's to keep unless the command changed it.
        {"path": "edit.txt", "content": _b64(b"edited")},
        {"path": "run.sh", "executable": True, "content": _b64(b"#!/bin/sh\n")},
        {"path": "new/n.bin", "executable": False, "content": _b64(b"n")},
        {"path": "gone.txt", "deleted": True},
    ]


def test_a_copied_file_that_is_no_regular_file_anymore_is_refused(
    vm: Microvm, symlinks: None
) -> None:
    """A link the host's selection names, or one the command left where a
    copied file was, is no file to copy or write back."""
    _tree(vm.source, {"a.txt": "a"})
    (vm.source / "b.txt").symlink_to(vm.source / "a.txt")

    refused = vm.run("copy", json.dumps(_manifest(["a.txt", "b.txt"])).encode())

    assert refused.returncode == 1
    assert "'b.txt' is no longer a regular file." in refused.stderr

    copied = vm.materialize("copy", _manifest(["a.txt"]))
    (vm.copy / "a.txt").unlink()
    (vm.copy / "a.txt").symlink_to(vm.source)

    refused = vm.run("changes", copied.encode())

    assert (refused.returncode, refused.stdout) == (1, "")
    assert "'a.txt' is no longer a regular file." in refused.stderr


def test_unknown_arguments_are_refused(vm: Microvm) -> None:
    done = subprocess.run(
        [*_MODULE, "unknown"], capture_output=True, text=True, env=vm.env, check=False
    )

    assert done.returncode == 1
    assert "Unknown arguments: ['unknown']" in done.stderr


# -- changes in a repository ---------------------------------------------------


def test_what_the_command_built_is_no_change(vm: Microvm) -> None:
    """A new file git ignores is not told, whatever the command did to the
    gitfile: the listing reads the original's ``.git``."""
    _repository(
        vm.source,
        {".gitignore": "target/\n__pycache__/\n", "a.txt": "a", "gone.txt": "g"},
    )
    copied = vm.materialize("copy", _manifest([".gitignore", "a.txt", "gone.txt"]))
    assert (vm.copy / ".git").read_text() == f"gitdir: {vm.source / '.git'}\n"
    (vm.copy / ".git").write_text("gitdir: /nonexistent\n", encoding="utf-8")
    (vm.copy / "a.txt").write_text("edited", encoding="utf-8")
    (vm.copy / "gone.txt").unlink()
    _tree(vm.copy, {"target/out": "o", "__pycache__/x.pyc": "c", "new.py": "n"})

    assert _paths(vm.changes(copied)) == [
        ("a.txt", False),
        ("new.py", False),
        ("gone.txt", True),
    ]


def test_a_root_gitfile_gets_no_gitfile_git_cannot_follow(vm: Microvm) -> None:
    """The host selects a linked worktree as a repository, but its gitdir is
    not in the microVM: a gitfile naming another gitfile would not open."""
    _tree(vm.source, {".git": "gitdir: /elsewhere\n", "a": "a"})

    vm.materialize("copy", {**_manifest(["a"]), "repository": True})

    assert not (vm.copy / ".git").exists()


def test_an_ignored_directory_is_looked_into_for_what_was_copied(
    vm: Microvm,
) -> None:
    """A copied file there is still told, and nothing new there is."""
    _repository(vm.source, {".gitignore": "*.o\n"})
    _tree(vm.source, {"foo/keep.txt": "k", "foo/gone.txt": "g"})
    copied = vm.materialize(
        "copy", _manifest([".gitignore", "foo/gone.txt", "foo/keep.txt"], ["foo"])
    )
    (vm.copy / ".gitignore").write_text("*.o\nfoo/\n", encoding="utf-8")
    (vm.copy / "foo" / "gone.txt").unlink()
    _tree(vm.copy, {"foo/built.o": "b", "foo/sub/deep.txt": "d"})

    assert _paths(vm.changes(copied)) == [(".gitignore", False), ("foo/gone.txt", True)]


def test_in_submodules_and_nested_repositories_only_copied_files_are_told(
    vm: Microvm,
) -> None:
    source = _repository(vm.source, {".gitignore": "*.log\ntarget/\n"})
    _repository(source / "nested", {"n.txt": "n", "old.log": "o"})
    _tree(source, {"sub/s.txt": "s", "sub/.git": "gitdir: ../.git/modules/sub\n"})
    blob = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
    _git(source, "update-index", "--add", "--cacheinfo", f"160000,{blob},sub")
    copied = vm.materialize(
        "copy",
        _manifest(
            [".gitignore", "nested/n.txt", "nested/old.log", "sub/s.txt"],
            ["nested", "sub"],
        ),
    )
    assert not os.path.lexists(vm.copy / "nested" / ".git")
    (vm.copy / "nested" / "old.log").write_text("edited", encoding="utf-8")
    (vm.copy / "sub" / "s.txt").write_text("edited", encoding="utf-8")
    _tree(
        vm.copy,
        dict.fromkeys(
            [
                "nested/new.log",
                "nested/new.txt",
                "sub/new.log",
                "sub/new.txt",
                "sub/target/large.bin",
            ],
            "x",
        ),
    )
    # A repository the command made is no repository of the original.
    _tree(vm.copy, {"vendor/lib/x.py": "x"})
    _git(vm.copy / "vendor", "init", "-q")

    assert sorted(_paths(vm.changes(copied))) == [
        ("nested/old.log", False),
        ("sub/s.txt", False),
        ("vendor/lib/x.py", False),
    ]


def test_names_compare_exactly_on_the_microvms_disk(vm: Microvm) -> None:
    """On a disk that tells case apart, an ignored file the command built is
    no change though a tracked one differs only by case, and a case-only
    rename is a new name and a deletion: the host decides what one file
    changed twice is."""
    _repository(
        vm.source,
        {".gitignore": "build/\n", "Build/config.txt": "c", "README.md": "r"},
    )
    _git(vm.source, "config", "core.ignorecase", "false")
    copied = vm.materialize(
        "copy", _manifest([".gitignore", "Build/config.txt", "README.md"], ["Build"])
    )
    if (vm.copy / "build").exists():
        pytest.skip("the file system takes 'build' and 'Build' for one directory")
    _tree(vm.copy, {"build/config.txt": "built"})
    (vm.copy / "README.md").rename(vm.copy / "readme.md")

    assert _paths(vm.changes(copied)) == [("readme.md", False), ("README.md", True)]


@pytest.mark.parametrize(
    ("rules", "told"),
    [
        ("*.txt\n", ["new.rs"]),
        # A directory rule spelled as the disk spells it, as a shell writes it:
        # git here ignores everything in it but what it tracks.
        ("{directory}/\n*.txt\n", []),
    ],
    ids=["files", "directory"],
)
def test_a_tracked_file_in_another_unicode_form_stays_tracked(
    vm: Microvm, rules: str, told: list[str]
) -> None:
    """Git in the microVM takes a tracked file whose index spells it in
    another Unicode form (as git on macOS adds it) for an untracked one, and
    a directory holding it for an ignored one. Its changes are still told;
    what git ignores there is not."""
    decomposed = unicodedata.normalize("NFD", "ぶ")
    source = _tree(
        vm.source,
        {
            ".gitignore": rules.format(directory=decomposed),
            f"{decomposed}/c.txt": "c",
            f"{decomposed}/o.txt": "o",
        },
    )
    _git(source, "init", "-q")
    _git(source, "config", "core.precomposeunicode", "false")
    blob = _git(source, "hash-object", "-w", "--", f"{decomposed}/c.txt").decode()
    composed = unicodedata.normalize("NFC", f"{decomposed}/c.txt")
    _git(
        source,
        "update-index",
        "--add",
        "--cacheinfo",
        f"100644,{blob.strip()},{composed}",
    )
    copied = vm.materialize(
        "copy", _manifest([".gitignore", f"{decomposed}/c.txt"], [decomposed])
    )
    (vm.copy / decomposed / "c.txt").write_text("edited", encoding="utf-8")
    _tree(vm.copy, {f"{decomposed}/new.txt": "n", f"{decomposed}/new.rs": "n"})

    assert sorted(_paths(vm.changes(copied))) == [
        (f"{decomposed}/{name}", False) for name in sorted(["c.txt", *told])
    ]

    (vm.copy / decomposed / "c.txt").unlink()

    assert (f"{decomposed}/c.txt", True) in _paths(vm.changes(copied))


def test_a_repository_the_microvms_git_cannot_read_fails_the_changes(
    vm: Microvm,
) -> None:
    """Git newer on the host than in the microVM may keep a repository the
    microVM's git refuses: no change can be told then."""
    _repository(vm.source, {"a.txt": "a"})
    copied = vm.materialize("copy", _manifest(["a.txt"]))
    _git(vm.source, "config", "core.repositoryformatversion", "1")
    _git(vm.source, "config", "extensions.futureextension", "true")

    refused = vm.run("changes", copied.encode())

    assert (refused.returncode, refused.stdout) == (1, "")
    assert "futureextension" in refused.stderr


# -- receive: a client's upload ------------------------------------------------


def _upload(original: Path, *, detached: bool) -> dict[str, Any]:
    """What the host sends for the client copy of ``original``
    (``gb_environment::worktree::transfer::Upload``): the history as a bundle,
    the index and the objects only it holds, and each file as bytes or as the
    blob it equals."""
    gitdir = original / ".git"
    bundle = original.parent / "history.bundle"
    _git(original, "bundle", "create", str(bundle), "--all")
    head = _git(original, "rev-parse", "HEAD").decode().strip()
    staged = _git(original, "rev-parse", ":staged.txt").decode().strip()

    def blob(path: str) -> dict[str, Any]:
        content = (original / path).read_bytes()
        return {
            "blob": {
                "oid": _git(original, "rev-parse", f"HEAD:{path}").decode().strip(),
                "sha256": hashlib.sha256(content).hexdigest(),
            }
        }

    def content(path: str) -> dict[str, Any]:
        return {"content": _b64((original / path).read_bytes())}

    return {
        "directories": ["docs"],
        "files": [
            {"path": ".gitignore", "source": blob(".gitignore"), "executable": False},
            {"path": "notes.txt", "source": content("notes.txt"), "executable": False},
            {"path": "same.txt", "source": blob("same.txt"), "executable": False},
            {
                "path": "staged.txt",
                "source": content("staged.txt"),
                "executable": False,
            },
            {"path": "tool.sh", "source": blob("tool.sh"), "executable": True},
            {"path": "twin.txt", "source": blob("twin.txt"), "executable": False},
        ],
        "nested": ["vendor"],
        "git": {
            "bundle": _b64(bundle.read_bytes()),
            "bases": [],
            "object_format": "sha1",
            "head": head if detached else "refs/heads/main",
            "refs": {"refs/heads/main": head, "refs/tags/v1": head},
            "index": _b64((gitdir / "index").read_bytes()),
            "exclude": _b64(b"excluded\n"),
            "remotes": {"origin": "https://example.test/repo.git"},
            "objects": {staged: _b64((original / "staged.txt").read_bytes())},
            "shared_indexes": {
                each.name: _b64(each.read_bytes())
                for each in gitdir.glob("sharedindex.*")
            },
        },
    }


@pytest.mark.parametrize("detached", [False, True], ids=["branch", "detached"])
def test_a_received_copy_is_rebuilt_from_the_data_and_its_changes_are_told(
    vm: Microvm, tmp_path: Path, detached: bool
) -> None:
    original = tmp_path / "client"
    original.mkdir()
    _git(original, "init", "-q", "-b", "main")
    _tree(
        original,
        {
            ".gitignore": "build/\n",
            "same.txt": "shared",
            "twin.txt": "shared",
            "tool.sh": "#!/bin/sh\n",
            "staged.txt": "committed",
        },
    )
    (original / "tool.sh").chmod(0o755)
    _git(original, "add", ".")
    _git(original, "commit", "-q", "-m", "fixture")
    (original / "staged.txt").write_text("staged", encoding="utf-8")
    _git(original, "add", "staged.txt")
    (original / "notes.txt").write_text("untracked", encoding="utf-8")
    if detached:
        # A detached head, and an index split into a shared one.
        _git(original, "checkout", "-q", "--detach")
        _git(original, "update-index", "--split-index")
    status = _git(original, "status", "--porcelain")
    upload = _upload(original, detached=detached)

    copied = vm.materialize("receive", upload)

    files = {each["path"]: each for each in map(json.loads, copied.splitlines())}
    assert sorted(files) == [f["path"] for f in upload["files"]]
    assert files["tool.sh"]["executable"] is True
    for path, each in files.items():
        content = (vm.copy / path).read_bytes()
        assert content == (original / path).read_bytes()
        assert each["sha256"] == hashlib.sha256(content).hexdigest()
    assert os.access(vm.copy / "tool.sh", os.X_OK)
    assert (vm.copy / "docs").is_dir()
    gitdir = vm.source / ".git"
    assert vm.mounts() == [
        f"--bind {gitdir} {gitdir}",
        f"-o remount,bind,ro {gitdir}",
    ]
    assert _git(vm.copy, "status", "--porcelain") == status
    assert b"https://example.test/repo.git" in _git(vm.copy, "remote", "-v")
    assert _git(vm.copy, "tag") == b"v1\n"

    (vm.copy / "same.txt").write_text("edited", encoding="utf-8")
    (vm.copy / "tool.sh").unlink()
    _tree(
        vm.copy,
        {
            "added.txt": "a",
            "build/out": "ignored",
            "excluded": "excluded by info/exclude",
            "vendor/new": "in a nested repository",
            ".guildbotics/private": "a mount of its own",
        },
    )

    assert _paths(vm.changes(copied, ".guildbotics")) == [
        ("added.txt", False),
        ("same.txt", False),
        ("tool.sh", True),
    ]


def test_a_received_copy_without_a_repository_mounts_nothing(vm: Microvm) -> None:
    upload = {
        "directories": ["docs"],
        "files": [
            {"path": "a.txt", "source": {"content": _b64(b"a")}, "executable": False},
            {"path": "bin/run", "source": {"content": _b64(b"r")}, "executable": True},
        ],
        "nested": [],
        "git": None,
    }

    copied = vm.materialize("receive", upload)

    assert [json.loads(line)["path"] for line in copied.splitlines()] == [
        "a.txt",
        "bin/run",
    ]
    assert (vm.copy / "docs").is_dir() and os.access(vm.copy / "bin/run", os.X_OK)
    assert vm.mounts() == []
    (vm.copy / "a.txt").write_text("edited", encoding="utf-8")

    assert vm.changes(copied, ".guildbotics") == [
        {"path": "a.txt", "content": _b64(b"edited")}
    ]


def _bare(**git: Any) -> dict[str, Any]:
    """An upload of an empty client repository, with ``git`` overriding."""
    return {
        "directories": [],
        "files": [],
        "nested": [],
        "git": {
            "bundle": "",
            "bases": [],
            "object_format": "sha1",
            "head": "refs/heads/main",
            "refs": {},
            "index": None,
            "exclude": None,
            "remotes": {},
            "objects": {},
            "shared_indexes": {},
            **git,
        },
    }


_ABSENT_BLOB = {
    "path": "a.txt",
    "source": {
        "blob": {
            # ``a.txt`` holding "a", which the empty history lacks.
            "oid": "2e65efe2a145dda7ee51d1741299f848e5bf752e",
            "sha256": hashlib.sha256(b"a").hexdigest(),
        }
    },
    "executable": False,
}


@pytest.mark.parametrize(
    ("upload", "reason"),
    [
        (
            {"directories": [], "files": [], "nested": ["../outside"], "git": None},
            "Unsafe received worktree path",
        ),
        (
            {"directories": [], "files": [], "nested": ["a/.GIT"], "git": None},
            "Unsafe received worktree path",
        ),
        (
            {"directories": [], "files": [], "nested": [".guildbotics"], "git": None},
            "Unsafe received worktree path",
        ),
        (_bare(object_format="md5"), "Invalid Git object format"),
        (
            _bare(objects={"0" * 40: _b64(b"forged")}),
            "Received index object hash mismatch",
        ),
        (_bare(refs={"refs/notes/x": "0" * 40}), "Invalid received Git ref"),
        (
            _bare(shared_indexes={"sharedindex.../../hooks": ""}),
            "Invalid shared index name",
        ),
        (
            {**_bare(), "files": [_ABSENT_BLOB]},
            "Received history lacks a worktree blob",
        ),
        (_bare(bundle=_b64(b"no bundle")), "bundle"),
    ],
    ids=[
        "parent",
        "git",
        "guildbotics",
        "format",
        "object",
        "ref",
        "shared-index",
        "blob",
        "bundle",
    ],
)
def test_an_upload_that_cannot_be_rebuilt_safely_is_refused(
    vm: Microvm, tmp_path: Path, upload: dict[str, Any], reason: str
) -> None:
    refused = vm.run("receive", json.dumps(upload).encode())

    assert (refused.returncode, refused.stdout) == (1, "")
    assert reason in refused.stderr
    assert not (tmp_path / "vm" / "outside").exists()
    assert vm.mounts() == []
