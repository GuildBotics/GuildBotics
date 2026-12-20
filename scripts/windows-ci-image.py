r"""Build the local Windows CI image on the runner without elevation.

From a trusted checkout with Go, Git for Windows, MSYS2 MinGW64 and uv:
uv run --no-project --managed-python --python 3.15 scripts/windows-ci-image.py D:\ci-oci

Register the printed reference, digest and directory with runner windows-image
from the protected installation. Keep the Windows layers on this machine.
"""

import gzip
import hashlib
import json
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import zipfile
from pathlib import Path

# Server Core LTSC 2022, windows/amd64 10.0.20348.6019 (PowerShell 5.1).
BASE = "0b20e2a69f6596cccca3921b52c6d7c3590fe462885b33c9b2e65f5205357764"
MCR = "https://mcr.microsoft.com/v2/windows/servercore"
PWSH = "https://github.com/PowerShell/PowerShell/releases/download/v7.7.1/PowerShell-7.7.1-win-x64.zip"
PWSH_HASH = "8f4c3878c8da9a5a599c23294fd585ab3c4269a4ec140cf18b7904cdca132a48"
IMAGE = "guildbotics/windows-ci:dev"
OCI = "application/vnd.oci.image."


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def fetch(url, path, expected):
    if not path.exists():
        with tempfile.TemporaryDirectory(dir=path.parent) as tmp:
            part = Path(tmp) / "download"
            with (
                urllib.request.urlopen(url, timeout=120) as response,
                part.open("xb") as out,
            ):
                shutil.copyfileobj(response, out)
            if digest(part) != expected:
                raise ValueError(f"SHA-256 mismatch: {url}")
            part.replace(path)
    elif digest(path) != expected:
        raise ValueError(f"SHA-256 mismatch: {path}")
    return path


def tools(root, cache):
    # Only take tool files, never the host's Git configuration or Python packages.
    go = Path(subprocess.check_output(["go", "env", "GOROOT"], text=True).strip())
    git = Path(
        subprocess.check_output(["git", "--exec-path"], text=True).strip()
    ).parents[1]
    mingw = Path(r"C:\msys64\mingw64")
    for src, dest, names in (
        (go, "go", "bin lib pkg src go.env VERSION LICENSE PATENTS"),
        (mingw, "mingw64", "bin include lib x86_64-w64-mingw32"),
        (git, "git", "bin libexec/git-core share/git-core"),
        (git.parent, "git", "usr/bin LICENSE.txt"),
        (
            Path(sys.base_prefix),
            "python",
            "python.exe python3.dll python315.dll vcruntime140.dll vcruntime140_1.dll DLLs Lib LICENSE.txt",
        ),
    ):
        for name in names.split():
            source = src / name
            target = root / dest / name
            target.parent.mkdir(parents=True, exist_ok=True)
            if source.is_dir():
                shutil.copytree(
                    source,
                    target,
                    ignore=shutil.ignore_patterns("__pycache__", "site-packages"),
                )
            else:
                shutil.copyfile(source, target)

    subprocess.run(
        [
            "uv",
            "pip",
            "install",
            "--no-config",
            "--only-binary",
            ":all:",
            "--python",
            Path(sys.executable).resolve(),
            "--target",
            root / "python/Lib/site-packages",
            "pytest==9.0.3",
            "pytest-timeout==2.4.0",
        ],
        check=True,
    )
    # The forwarding suite also checks a refresh initiated from PowerShell 7.
    with zipfile.ZipFile(
        fetch(PWSH, cache / PWSH.rsplit("/", maxsplit=1)[-1], PWSH_HASH)
    ) as archive:
        archive.extractall(root / "pwsh")


def windows_header(info):
    # hcsshim imports Windows security descriptors from PAX. ContainerUser
    # can read and execute the tools. Preserve no ACLs from the build machine.
    info.pax_headers["MSWINDOWS.sd"] = (
        "O:BAG:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFX;;;WD)"
    )
    info.mtime = 0
    return info


def write_layer(layer, tools_dir):
    with tarfile.open(layer, "w", dereference=True) as tar:
        # HCS needs both roots, even without registry changes. Tool ACLs
        # belong only to the added subtree, never to the container root.
        for name in ("Files", "Hives"):
            directory = tarfile.TarInfo(name)
            directory.type = tarfile.DIRTYPE
            tar.addfile(directory)
        tar.add(tools_dir, "Files/gb", filter=windows_header)


def build(layout):
    blobs = layout / "blobs/sha256"
    blobs.mkdir(parents=True, exist_ok=True)

    def put(data, kind):
        content = json.dumps(data, separators=(",", ":")).encode()
        sha = hashlib.sha256(content).hexdigest()
        (blobs / sha).write_bytes(content)
        return {
            "mediaType": OCI + kind,
            "digest": "sha256:" + sha,
            "size": len(content),
        }

    def blob(desc):
        sha = desc["digest"].removeprefix("sha256:")
        path = fetch(f"{MCR}/blobs/sha256:{sha}", blobs / sha, sha)
        if path.stat().st_size != desc["size"]:
            raise ValueError(f"Wrong blob size: {sha}")
        return path

    base = fetch(f"{MCR}/manifests/sha256:{BASE}", blobs / BASE, BASE)
    manifest = json.loads(base.read_bytes())
    for layer in manifest["layers"]:
        blob(layer)
        layer["mediaType"] = OCI + "layer.v1.tar+gzip"
    config = json.loads(blob(manifest["config"]).read_bytes())

    with tempfile.TemporaryDirectory(dir=layout) as tmp:
        work = Path(tmp)
        tools(work / "gb", layout.parent)
        layer = work / "tools.tar"
        write_layer(layer, work / "gb")
        config["rootfs"]["diff_ids"].append("sha256:" + digest(layer))
        config["history"].append({"created_by": "scripts/windows-ci-image.py"})
        compressed = work / "tools.gz"
        with (
            layer.open("rb") as src,
            gzip.GzipFile(compressed, "wb", compresslevel=1, mtime=0) as out,
        ):
            shutil.copyfileobj(src, out)
        sha = digest(compressed)
        manifest["layers"].append(
            {
                "mediaType": OCI + "layer.v1.tar+gzip",
                "digest": "sha256:" + sha,
                "size": compressed.stat().st_size,
            }
        )
        compressed.replace(blobs / sha)

    manifest["config"] = put(config, "config.v1+json")
    manifest["mediaType"] = OCI + "manifest.v1+json"
    image = put(manifest, "manifest.v1+json")
    image["annotations"] = {"org.opencontainers.image.ref.name": IMAGE}
    (layout / "oci-layout").write_text('{"imageLayoutVersion":"1.0"}', encoding="utf-8")
    (layout / "index.json").write_text(
        json.dumps({"schemaVersion": 2, "manifests": [image]}), encoding="utf-8"
    )
    print(IMAGE, image["digest"], layout)


if __name__ == "__main__":
    build(Path(sys.argv[1]).resolve())
