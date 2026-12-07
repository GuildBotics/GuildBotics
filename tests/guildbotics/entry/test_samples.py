"""The sample commands a user copies into a workspace, run as the host runs
a workspace's own command: the translate sample asks the member's model in
the language the environment was started with."""

from __future__ import annotations

import pytest

from guildbotics.utils.fileio import get_template_path

SAMPLES = get_template_path() / "sample_commands"
_LANGUAGE_VARIABLES = ("LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG")


@pytest.fixture
def started_in(monkeypatch):
    """Start the environment with ``variable`` set to ``value`` alone."""

    def start(variable: str, value: str) -> None:
        for name in _LANGUAGE_VARIABLES:
            monkeypatch.delenv(name, raising=False)
        monkeypatch.setenv(variable, value)

    return start


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("sample", "variable", "value", "expected"),
    [
        (
            "ja",
            "LANGUAGE",
            "ja_JP:en_US",
            "`input`フィールドのテキストが日本語であれば英語に",
        ),
        (
            "ja",
            "LANG",
            "en_US.UTF-8",
            "`input`フィールドのテキストが日本語であれば英語に",
        ),
        ("ja", "LC_MESSAGES", "fr_FR@euro", "テキストがfrançaisであれば英語に"),
        ("en", "LC_ALL", "ja_JP.UTF-8", "text in the `input` field is in 日本語"),
        ("en", "LANG", "en_US.UTF-8", "text in the `input` field is in Japanese"),
    ],
)
async def test_the_translate_sample_asks_in_the_environments_language(
    guest, gateway, started_in, sample, variable, value, expected
):
    started_in(variable, value)
    gateway.answers = ["translated"]
    guest.command(
        "translate",
        (SAMPLES / sample / "translate.md").read_text(encoding="utf-8"),
        suffix=".md",
    )

    reply = await guest.run("translate", pipe="こんにちは")

    assert reply.failure is None
    assert reply.text_output == "translated"
    (request,) = gateway.requests
    assert expected in request.prompt()
    assert "こんにちは" in request.prompt()


@pytest.mark.asyncio
@pytest.mark.parametrize("value", ["", "C.UTF-8", "POSIX", "und", "!!"])
async def test_an_environment_without_a_language_cannot_say_which(
    guest, started_in, value
):
    started_in("LANG", value)

    reply = await guest.run("functions/get_os_ui_language", pipe="text")

    assert reply.failure is not None
    assert reply.failure.command
