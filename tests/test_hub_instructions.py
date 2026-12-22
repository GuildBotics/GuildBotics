"""Validate the manual update instructions shipped with each build."""

import ipaddress
import json
import re
from pathlib import Path
from urllib.parse import urlsplit

import pytest

pytestmark = pytest.mark.repo_policy


def check_instructions(root):
    declaration = json.loads((root / "hub-update.json").read_text(encoding="utf-8"))
    path = f"hub-updates/{declaration['manual_update_version']}.md"
    assert declaration["instructions"] == (
        f"https://github.com/GuildBotics/GuildBotics/blob/main/{path}"
    )
    document = root / path
    assert document.is_file() and not document.is_symlink(), path
    body = document.read_text(encoding="utf-8")
    assert re.sub(r"^#.*$", "", body, flags=re.MULTILINE).strip(), path
    for url in re.findall(r"https?://[^\s)<>]+", body, re.IGNORECASE):
        host = (urlsplit(url).hostname or "").rstrip(".")
        try:
            address = ipaddress.ip_address(host)
        except ValueError:
            assert "." in host and not host.endswith(
                (".localhost", ".local", ".internal")
            ), path
        else:
            assert address.is_global, path


def test_repository_instructions():
    check_instructions(Path(__file__).resolve().parents[1])


def test_unavailable_instructions(tmp_path):
    (tmp_path / "hub-update.json").write_text(
        json.dumps(
            {
                "manual_update_version": 23,
                "instructions": "https://github.com/GuildBotics/GuildBotics/blob/main/hub-updates/23.md",
            }
        )
    )
    with pytest.raises(AssertionError):
        check_instructions(tmp_path)
    (tmp_path / "hub-updates").mkdir()
    document = tmp_path / "hub-updates/23.md"
    for host in ("127.0.0.1", "localhost", "[::1]", "192.168.1.2"):
        document.write_text(f"See http://{host}:7878/steps")
        with pytest.raises(AssertionError):
            check_instructions(tmp_path)
