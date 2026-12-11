"""Fresh server and embedded Branvil fixtures for blackbox journeys."""

import os
import subprocess
from dataclasses import dataclass
from pathlib import Path

import pytest

from tests.blackbox.harness import running_stack


@pytest.fixture
def server_stack(tmp_path: Path):
    if not os.environ.get("GUILDBOTICS_BLACKBOX_SERVER"):
        pytest.skip("Set a replaceable server command")
    with running_stack(tmp_path) as instance:
        yield instance


@pytest.fixture
def cli_available():
    if not os.environ.get("GUILDBOTICS_BLACKBOX_CLI"):
        pytest.skip("Set a replaceable CLI command (#92)")


@pytest.fixture
def stack(cli_available, server_stack):
    return server_stack


@dataclass
class Checkout:
    path: Path
    env: dict[str, str]

    def git(self, *arguments):
        return subprocess.run(
            [
                "git",
                "-c",
                "user.name=Blackbox",
                "-c",
                "user.email=blackbox@example.test",
                *arguments,
            ],
            cwd=self.path,
            env=self.env,
            capture_output=True,
            text=True,
            check=True,
            timeout=10,
        ).stdout.strip()

    def commit(self, name, content):
        (self.path / name).write_text(content, encoding="utf-8")
        self.git("add", name)
        self.git("commit", "-q", "-m", "blackbox change")
        return self.git("rev-parse", "HEAD")

    def push(self, stack):
        result = stack.member(
            "git",
            "push",
            "--repo-path",
            str(self.path),
            "--workspace-mode",
            "current",
            cwd=self.path,
        )
        stack.provider.finish_checks(
            self.git("rev-parse", "HEAD"),
            None,
            branch=self.git("branch", "--show-current"),
        )
        return result


@pytest.fixture
def checkout(stack, tmp_path: Path):
    """A throwaway checkout; provider setup alone populates the remote directly."""
    seed = tmp_path / "seed"
    seed.mkdir()
    setup = Checkout(seed, stack.env | stack.provider.git_env)
    setup.git("init", "-q", "-b", "main")
    setup.commit(
        ".guildbotics-ci.toml",
        '[[jobs]]\nname = "test"\nrequired = true\nimage = "docker.io/library/alpine:3.22"\ncommands = ["true"]\n',
    )
    setup.commit("README.md", "base\n")
    stack.provider.provision_repository(setup)
    work = tmp_path / "work"
    setup.git("clone", "-q", stack.provider.clone_url, str(work))
    result = Checkout(work, stack.env | stack.provider.git_env)
    result.git("switch", "-q", "-c", "feature")
    result.commit("README.md", "feature\n")
    return result


@pytest.fixture
def repository(stack, checkout):
    """A real feature commit, pushed through the public member interface."""
    if os.environ.get("GUILDBOTICS_BLACKBOX_GO_MEMBER"):
        checkout.git("push", "-q", "origin", "HEAD:feature")
    else:
        checkout.push(stack)
    return checkout.git("rev-parse", "HEAD")
