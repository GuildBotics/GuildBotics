"""Tests that run the command execution machinery from its entry, with the
host on the far side of the command's window (:mod:`.host_double`)."""

from __future__ import annotations

from collections.abc import Iterator

import pytest

from tests.guildbotics.entry.host_double import Guest, HostDouble
from tests.guildbotics.entry.model_gateway import ModelGateway


@pytest.fixture
def host(tmp_path) -> Iterator[HostDouble]:
    host = HostDouble(tmp_path / "host")
    yield host
    host.close()


@pytest.fixture
def guest(tmp_path, host, monkeypatch) -> Guest:
    return Guest(tmp_path / "guest", host, monkeypatch)


@pytest.fixture
def gateway(guest) -> Iterator[ModelGateway]:
    """The inference gateway, lent to the guest for its ``default`` model
    slot (OpenAI's chat completions)."""
    gateway = ModelGateway()
    guest.inference_urls["openai"] = gateway.url
    guest.inference_keys["openai"] = "placeholder"
    guest.model(
        "default",
        {
            "name": "default",
            "model_class": "agno.models.openai.OpenAIChat",
            "parameters": {"id": "gpt-test"},
        },
    )
    yield gateway
    gateway.close()
