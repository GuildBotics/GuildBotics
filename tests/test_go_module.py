"""The Go module's toolchain is the one the CI and client build images hold."""

from __future__ import annotations

import re
from pathlib import Path

import pytest

pytestmark = pytest.mark.repo_policy

ROOT = Path(__file__).resolve().parents[1]


def test_the_go_version_is_the_go_of_the_images() -> None:
    dockerfile = (ROOT / "docker/agent-environment/Dockerfile").read_text("utf-8")
    [image_go] = re.findall(r"^ARG GO_VERSION=(\S+)$", dockerfile, re.MULTILINE)
    [module_go] = re.findall(
        r"^go (\S+)$", (ROOT / "go.mod").read_text("utf-8"), re.MULTILINE
    )

    clients = (ROOT / "go/internal/hubcli/clients.go").read_text("utf-8")
    [client_go] = re.findall(r'"golang:(\S+?)-bookworm@', clients)

    assert module_go == image_go == client_go
