"""Unit tests for command metadata parsing (inputs / outputs / access)."""

from __future__ import annotations


import pytest

from guildbotics.commands.errors import CommandError
from guildbotics.commands.metadata import (
    CommandInputPolicy,
    command_output_name,
    command_source_name,
    parse_command_access,
    parse_command_input_policy,
)
from guildbotics.intelligences.agent_runtime.wire import (
    CommandAccess,
)


def test_parse_input_policy_defaults() -> None:
    assert parse_command_input_policy(None) == CommandInputPolicy()


def test_parse_input_policy_reads_declared_values() -> None:
    policy = parse_command_input_policy(
        {"defined_args": "hidden", "extra_args": "optional", "message": "required"}
    )
    assert policy == CommandInputPolicy(
        defined_args="hidden", extra_args="optional", message="required"
    )


def test_parse_input_policy_rejects_unknown_field() -> None:
    with pytest.raises(CommandError):
        parse_command_input_policy({"unexpected": "auto"})


def test_parse_input_policy_rejects_invalid_value() -> None:
    with pytest.raises(CommandError):
        parse_command_input_policy({"message": "sometimes"})


def test_parse_input_policy_rejects_non_mapping() -> None:
    with pytest.raises(CommandError):
        parse_command_input_policy(["message"])


def test_a_command_declares_no_access_unless_it_says_so() -> None:
    assert parse_command_access({}) == CommandAccess()
    assert parse_command_access(
        {"read_only": True, "inspects": ["config", "diagnostics"]}
    ) == CommandAccess(read_only=True, inspects=frozenset({"config", "diagnostics"}))


@pytest.mark.parametrize(
    "metadata",
    [{"read_only": "true"}, {"inspects": ["secrets"]}, {"inspects": "config"}],
)
def test_an_invalid_access_declaration_is_an_error(metadata: dict) -> None:
    with pytest.raises(CommandError):
        parse_command_access(metadata)


def test_unnamed_output_names_are_local_to_the_command() -> None:
    source = command_source_name("child")

    assert command_output_name({"name": "first", "print": "earlier"}, source, 1) == (
        "first"
    )
    assert command_output_name({"print": "inner"}, source, 2) == "child__2"


def test_subdirectory_command_output_uses_source_basename() -> None:
    source = command_source_name("sub/child")

    assert command_output_name({"print": "inner"}, source, 1) == "child__1"
