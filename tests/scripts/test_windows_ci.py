"""Check the Windows and macOS jobs against Git's path matching on a disposable tree."""

import gzip
import hashlib
import io
import json
import os
import runpy
import subprocess
import tarfile
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def test_native_job_selection(tmp_path, monkeypatch):
    monkeypatch.setenv("GIT_CONFIG_NOSYSTEM", "1")
    monkeypatch.setenv("GIT_CONFIG_GLOBAL", os.devnull)
    subprocess.run(["git", "init", "-q"], cwd=tmp_path, check=True)
    shared = {
        ".guildbotics-ci.toml",
        "scripts/hub-forward.ps1",
        "scripts/windows-ci-image.py",
    }
    go = {
        "assets.go",
        "other/nested/source.go",
        "go/internal/client/runner-tests.ps1",
        "go.mod",
        "go.sum",
        "guildbotics/templates/locales/en.json",
        "skills/guildbotics/SKILL.md",
        "hub-update.json",
        "records/golden/data/input",
        "scripts/go-build.sh",
        "scripts/test-windows-client.sh",
    }
    forward = {"tests/scripts/test_hub_forward_windows.py"}
    macos = {".guildbotics-ci.toml", "scripts/hub-forward.ps1"} | go
    macos -= {"records/golden/data/input", "scripts/test-windows-client.sh"}
    macos |= {"scripts/build-client.sh"}
    for name in shared | go | forward | macos | {"README.md"}:
        path = tmp_path / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()

    pipeline = tomllib.loads(
        (ROOT / ".guildbotics-ci.toml").read_text(encoding="utf-8")
    )
    selected = {}
    for job in pipeline["jobs"]:
        if job.get("os") and job.get("required"):
            globs = [":(glob)" + path for path in job["paths"]]
            files = subprocess.check_output(
                ["git", "ls-files", "--others", "--", *globs], cwd=tmp_path, text=True
            )
            selected[job["name"]] = set(files.splitlines())
    assert selected == {
        "go-windows": shared | go,
        "hub-forward-windows": shared | forward,
        "go-macos": macos,
    }


def test_image_extends_server_core_update_without_an_extra_layer(tmp_path, monkeypatch):
    script = runpy.run_path(str(ROOT / "scripts/windows-ci-image.py"))
    layout = tmp_path / "oci"
    blobs = layout / "blobs/sha256"
    blobs.mkdir(parents=True)

    def put(data):
        sha = hashlib.sha256(data).hexdigest()
        (blobs / sha).write_bytes(data)
        return {"digest": "sha256:" + sha, "size": len(data)}

    def read(desc):
        data = (blobs / desc["digest"].removeprefix("sha256:")).read_bytes()
        assert len(data) == desc["size"]
        assert desc["digest"] == "sha256:" + hashlib.sha256(data).hexdigest()
        return data

    update = io.BytesIO()
    with tarfile.open(fileobj=update, mode="w") as archive:
        for name in ("Files", "Hives", "UtilityVM"):
            directory = tarfile.TarInfo(name)
            directory.type = tarfile.DIRTYPE
            directory.pax_headers["MSWINDOWS.rawsd"] = "original"
            archive.addfile(directory)
        hive = tarfile.TarInfo("Hives/System_Delta")
        hive.size = 4
        archive.addfile(hive, io.BytesIO(b"hive"))
        end = archive.offset

    base = put(gzip.compress(b"base"))
    config = {"rootfs": {"diff_ids": ["base", "update"]}, "history": [{}, {}]}
    manifest = {
        "schemaVersion": 2,
        "layers": [base, put(gzip.compress(update.getvalue()))],
        "config": put(json.dumps(config).encode()),
    }
    pinned = put(json.dumps(manifest).encode())

    def tools(root, cache):
        root.mkdir()
        (root / "example.exe").write_bytes(b"client")

    build = script["build"]
    monkeypatch.setitem(build.__globals__, "BASE", pinned["digest"][7:])
    monkeypatch.setitem(build.__globals__, "tools", tools)
    build(layout)
    result = json.loads(
        read(json.loads((layout / "index.json").read_bytes())["manifests"][0])
    )
    first, last = result["layers"]
    assert read(first) == read(base)
    assert gzip.decompress(read(manifest["layers"][1])) == update.getvalue()
    raw = gzip.decompress(read(last))
    assert raw[:end] == update.getvalue()[:end]
    config = json.loads(read(result["config"]))
    assert config["rootfs"]["diff_ids"] == [
        "base",
        "sha256:" + hashlib.sha256(raw).hexdigest(),
    ]
    assert len(config["history"]) == len(manifest["layers"])
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        assert archive.getnames() == [
            "Files",
            "Hives",
            "UtilityVM",
            "Hives/System_Delta",
            "Files/gb",
            "Files/gb/example.exe",
        ]
        assert archive.getmember("Files/gb").isdir()
        for member in archive.getmembers()[4:]:
            assert "(A;;FRFX;;;WD)" in member.pax_headers["MSWINDOWS.sd"]
        assert archive.extractfile("Files/gb/example.exe").read() == b"client"
