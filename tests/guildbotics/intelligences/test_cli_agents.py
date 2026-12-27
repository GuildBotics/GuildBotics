"""The AI CLI catalog's validators: what a turn may hold, persist and send
on with the real login. The host's snapshot and gateway read the catalog
exported from here, so these checks are the boundary, not an entry."""

import pytest
from pydantic import ValidationError

from guildbotics.intelligences.cli_agents import (
    CLI_AGENTS,
    CliAgentProvision,
    CredentialBroker,
)


def test_every_provisioned_tool_names_its_api_domains_and_login() -> None:
    """A turn with closed egress still reaches the provider; the tool is
    nothing without its API, and a login that cannot be run cannot persist."""
    for agent in CLI_AGENTS:
        provision = agent.provision
        assert provision.provisioned, agent.name
        # One way in: npm, or a script that pins its own version.
        assert bool(provision.package) != bool(provision.install), agent.name
        assert provision.api_domains, agent.name
        assert provision.state_root, agent.name
        # Claude Code's provider lets nobody keep a login of it: it signs in by
        # itself on every machine, and nothing of it is kept or lent here.
        kept = agent.name != "claude"
        assert bool(provision.login and provision.auth) is kept, agent.name
        assert bool(provision.persisted) is kept, agent.name
        # The login is sealed, never persisted, nor inside what is.
        assert not any(
            provision.auth == entry or provision.auth.startswith(entry)
            for entry in provision.persisted
        ), agent.name


#: Spellings that leave the directory they are relative to, on either OS.
#: The catalog is written in POSIX, but these strings are joined onto host
#: paths too, where Windows reads `\` as a separator and `C:` as a drive.
_WAYS_OUT = (
    "./",
    ".",
    "/etc",
    "sessions/../..",
    "../outside",
    "..\\outside",
    "C:\\outside",
    "C:outside",
    "\\\\host\\share",
    "sessions\\..\\..",
)


@pytest.mark.parametrize("way_out", _WAYS_OUT)
def test_a_provision_only_names_places_inside_the_directory_above(way_out: str) -> None:
    """`persisted` is the allowlist of what outlives a turn, so the root is
    never one of its entries -- not even for a tool whose root has to be
    writable, which is exactly where everything else the tool reads
    (instructions, hooks, MCP servers, plugins, permissions) sits. The state
    root and the credentials are joined onto the same host store, so they
    follow the rule too."""
    with pytest.raises(ValidationError):
        CliAgentProvision(state_root=".tool", persisted=(way_out,))
    with pytest.raises(ValidationError):
        CliAgentProvision(state_root=".tool", auth=way_out)
    with pytest.raises(ValidationError):
        CliAgentProvision(state_root=way_out)


def test_a_tool_that_is_not_provisioned_yet_names_nothing() -> None:
    """Naming nothing is how an unprovisioned tool is spelled; naming the
    empty entry in the allowlist is something else -- it is the root."""
    assert CliAgentProvision().persisted == ()

    with pytest.raises(ValidationError):
        CliAgentProvision(state_root=".tool", persisted=("",))


def _broker(*routes: str) -> CredentialBroker:
    return CredentialBroker(
        format="t",
        access_token=("a",),
        refresh_token=("r",),
        expires_at=("e",),
        upstream="https://api.example.test",
        routes=routes,
        base_url_env=("API_URL",),
        refresh=("tool", "refresh"),
    )


@pytest.mark.parametrize(
    "routes",
    [
        ("post /v1",),
        ("POST v1",),
        ("POST /v1?x=1",),
        ("GET http://profile.example.test/me",),
        ("GET https://profile.example.test",),
        # One path, two places to send it: which would get the token?
        ("GET /me", "GET https://profile.example.test/me"),
        ("GET /me/*", "GET https://profile.example.test/me/more"),
        ("GET /me/more", "GET /me/*"),
        ("GET /me/*", "GET /me/more/*"),
        ("GET /me/*", "GET /me/*"),
        ("GET /*",),
        ("GET /me/*/more",),
    ],
)
def test_a_route_that_does_not_name_one_place_is_refused(
    routes: tuple[str, ...],
) -> None:
    with pytest.raises(ValidationError):
        _broker(*routes)


def test_a_kept_login_that_is_not_brokered_is_refused() -> None:
    """A login a turn would hold is the one thing a turn must never hold."""
    with pytest.raises(ValidationError):
        CliAgentProvision(
            package="tool@1", state_root=".tool", auth="auth.json", login=("tool",)
        )


@pytest.mark.parametrize(
    "fields",
    [
        {"refresh": ()},
        {"expires_at": ()},
        {
            "refresh_token": (),
            "expires_at": (),
            "refresh": (),
            "empty_refresh_token": True,
        },
        {"stand_in_also_env": ("API_URL",)},
        {
            "stand_in_command_env": "TOKEN_COMMAND",
            "stand_in_also_env": ("TOKEN_COMMAND",),
        },
    ],
    ids=[
        "expires-unrefreshed",
        "refreshed-never-expiring",
        "no-place",
        "a-variable-for-two-things",
        "command-variable-twice",
    ],
)
def test_a_login_is_lent_and_refreshed_one_whole_way(fields: dict[str, object]) -> None:
    """A login that expires is refreshed and one that does not never is;
    anything between fails at a turn instead of here."""
    with pytest.raises(ValidationError):
        CredentialBroker(**{**_broker("GET /me").model_dump(), **fields})
    assert (
        CredentialBroker(
            **{
                **_broker("GET /me").model_dump(),
                "refresh_token": (),
                "expires_at": (),
                "refresh": (),
            }
        ).refresh
        == ()
    )
