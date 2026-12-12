"""Tests for the Cargo workspace's settings that CI depends on."""

from __future__ import annotations

import re
import shlex
import subprocess
import tomllib
from pathlib import Path, PurePosixPath

import pytest

pytestmark = pytest.mark.repo_policy

ROOT = Path(__file__).parents[1]


def _load(path: str) -> dict:
    return tomllib.loads((ROOT / path).read_text(encoding="utf-8"))


def test_cli_tests_that_fill_tmp_share_two_nextest_slots() -> None:
    config = _load(".config/nextest.toml")
    group = "cli-tmp"
    assert config["test-groups"][group]["max-threads"] == 2
    [override] = [
        entry
        for entry in config["profile"]["default"]["overrides"]
        if entry.get("test-group") == group
    ]
    assert {
        "package(=guildbotics)",
        "binary(=main)",
        "test(/^install_(cli|isolation)::/)",
        "test(=client_only::relocated_client_installs_embedded_skills_and_has_only_client_commands)",
        "test(=image_cli::loads_and_reloads_real_archives_without_booting_a_vm)",
    } <= set(override["filter"].split())


@pytest.mark.parametrize("name", ["rust-cli-blackbox", "go-cli-blackbox"])
def test_the_blackbox_ci_selects_every_ordinary_journey(name: str) -> None:
    job = next(j for j in _load(".guildbotics-ci.toml")["jobs"] if j["name"] == name)
    selected = {word for command in job["commands"] for word in shlex.split(command)}
    # These journeys require an attending owner or an offline production copy.
    optional = {"test_run.py"}
    expected = {
        path.relative_to(ROOT).as_posix()
        for path in (ROOT / "tests/blackbox").glob("test_*.py")
        if path.name not in optional
    }
    expected.add("tests/integration/test_worktree_transfer.py")
    assert expected <= selected, (
        f"Blackbox journeys missing from CI: {expected - selected}"
    )


def test_the_toolchain_is_the_rust_of_the_ci_image() -> None:
    dockerfile = (ROOT / "docker/agent-environment/Dockerfile").read_text("utf-8")
    [image_rust] = re.findall(r"^ARG RUST_VERSION=(\S+)$", dockerfile, re.MULTILINE)

    assert _load("rust-toolchain.toml")["toolchain"]["channel"] == image_rust


def test_the_ci_builds_without_the_images_sccache() -> None:
    """The image runs rustc through sccache for the members' commands; every
    CI command that builds with Cargo (each points CARGO_HOME at its cache)
    empties RUSTC_WRAPPER, so the jobs build as they did without it."""
    dockerfile = (ROOT / "docker/agent-environment/Dockerfile").read_text("utf-8")
    assert re.search(r"^ENV RUSTC_WRAPPER=sccache\b", dockerfile, re.MULTILINE)
    building = 0
    for job in _load(".guildbotics-ci.toml")["jobs"]:
        for command in job["commands"]:
            words = shlex.split(command, comments=True)
            if "cargo" in words or any(w.startswith("CARGO_HOME=") for w in words):
                building += 1
                assert "RUSTC_WRAPPER=" in words, (job["name"], command)
    assert building >= 7


def test_the_sccache_cache_stays_within_its_bind_quota() -> None:
    """sccache bounds the cache by SCCACHE_CACHE_SIZE (binary units); the
    host gives its bound directory a write quota above that, so even a run
    that fills the whole cache cannot exhaust it."""
    dockerfile = (ROOT / "docker/agent-environment/Dockerfile").read_text("utf-8")
    [size, unit] = re.findall(
        r"\bSCCACHE_CACHE_SIZE=(\d+)([MGT])\b", dockerfile, re.MULTILINE
    )[0]
    cache_mib = int(size) * {"M": 1, "G": 1024, "T": 1024 * 1024}[unit]
    contract = (ROOT / "crates/gb-environment/src/contract.rs").read_text("utf-8")
    [quota] = re.findall(r"pub const SCCACHE_QUOTA_MIB: u32 = ([\d *]+);", contract)
    quota_mib = 1
    for factor in quota.split("*"):
        quota_mib *= int(factor)

    assert cache_mib < quota_mib


def test_the_images_linker_is_the_repositorys() -> None:
    """The image links aarch64 through its own copy of the repository's
    linker script, at a path that is the same in every clone."""
    image = ROOT / "docker/agent-environment/cc-lld.sh"
    dockerfile = (ROOT / "docker/agent-environment/Dockerfile").read_text("utf-8")

    assert image.read_bytes() == (ROOT / ".cargo/cc-lld.sh").read_bytes()
    assert "COPY --chmod=0755 cc-lld.sh /usr/local/bin/cc-lld\n" in dockerfile
    assert re.search(
        r"^\s+CARGO_TARGET_AARCH64_UNKNOWN_LINUX_GNU_LINKER=/usr/local/bin/cc-lld$",
        dockerfile,
        re.MULTILINE,
    )


def test_the_ci_caches_under_the_checkout_are_no_part_of_the_workspace() -> None:
    """uv builds Python sdists with Cargo inside its cache: a cache directory
    under the workspace's root would make their manifests look like members."""
    workspace = _load("Cargo.toml")["workspace"]
    cached = {
        PurePosixPath(path).parts[0]
        for job in _load(".guildbotics-ci.toml")["jobs"]
        for path in job.get("cache", {}).get("paths", [])
    }

    assert cached - {"target"} <= set(workspace["exclude"])


def _crates() -> dict[str, Path]:
    """The workspace's crates by package name, with their directories."""
    return {
        _load(manifest.relative_to(ROOT).as_posix())["package"]["name"]: manifest.parent
        for manifest in (ROOT / "crates").glob("*/Cargo.toml")
    }


def _uses(name: str, tables: tuple[str, ...]) -> set[str]:
    """The workspace crates that a crate names in the given dependency tables,
    directly or through the workspace's `[workspace.dependencies]`."""
    crates = _crates()
    names = {directory.resolve(): crate for crate, directory in crates.items()}
    inherited = _load("Cargo.toml")["workspace"].get("dependencies", {})
    manifest = _load(f"{crates[name].relative_to(ROOT).as_posix()}/Cargo.toml")
    used = set()
    for scope in [manifest, *manifest.get("target", {}).values()]:
        for table in tables:
            for dependency, spec in scope.get(table, {}).items():
                if not isinstance(spec, dict):
                    continue
                if spec.get("workspace") is True:
                    spec, base = inherited[dependency], ROOT
                else:
                    base = crates[name]
                if isinstance(spec, dict) and "path" in spec:
                    used.add(names[(base / spec["path"]).resolve()])
    return used


def _built_from(tested: set[str]) -> set[str]:
    """The tested crates and every workspace crate their tests build: the
    tested crates' dependencies of every kind, then what those need to build
    (their own dev-dependencies are no part of the tested crates' tests)."""
    built = set(tested)
    pending = set().union(
        *(
            _uses(name, ("dependencies", "dev-dependencies", "build-dependencies"))
            for name in tested
        )
    )
    while pending - built:
        name = (pending - built).pop()
        built.add(name)
        pending |= _uses(name, ("dependencies", "build-dependencies"))
    return built


def _build(name: str, default: bool) -> set[str]:
    """The workspace crates that building a crate needs, with its default
    features or none: its normal dependencies, and the optional ones the
    enabled features name, with the features enabled across the graph."""
    crates = _crates()
    names = {directory.resolve(): crate for crate, directory in crates.items()}
    features: dict[str, set[str]] = {name: {"default"} if default else set()}
    built: set[str] = set()
    pending = [name]
    while pending:
        crate = pending.pop()
        built.add(crate)
        manifest = _load(f"{crates[crate].relative_to(ROOT).as_posix()}/Cargo.toml")
        declared = manifest.get("features", {})
        enabled, named, implied = set(features[crate]), set(), {}
        expanding = list(enabled)
        while expanding:
            for item in declared.get(expanding.pop(), []):
                dependency, _, feature = item.removeprefix("dep:").partition("/")
                if feature:
                    implied.setdefault(dependency.rstrip("?"), set()).add(feature)
                    if not dependency.endswith("?"):
                        named.add(dependency)
                elif item in declared and item not in enabled:
                    enabled.add(item)
                    expanding.append(item)
                else:
                    named.add(dependency)
        for scope in [manifest, *manifest.get("target", {}).values()]:
            for dependency, spec in scope.get("dependencies", {}).items():
                if not isinstance(spec, dict) or "path" not in spec:
                    continue
                if spec.get("optional") and dependency not in named:
                    continue
                used = names[(crates[crate] / spec["path"]).resolve()]
                wanted = set(spec.get("features", [])) | implied.get(dependency, set())
                if spec.get("default-features", True):
                    wanted.add("default")
                if used not in built or not wanted <= features.get(used, set()):
                    features[used] = features.get(used, set()) | wanted
                    pending.append(used)
    return built


def test_the_client_build_has_no_branvil() -> None:
    """The Windows client (`-p guildbotics --no-default-features`) runs the
    member CLI against the Hub: the Hub's code host is no part of its build."""
    client = _build("guildbotics", default=False)
    assert {"gb-server", "gb-member", "gb-base"} <= client
    assert "branvil" not in client
    assert "branvil" in _build("guildbotics", default=True)


#: Every crate of the workspace, by the workspace crates it may use. The shared
#: crates and Branvil depend only on lower layers.
#: GuildBotics' crates follow the layers of the Python version's zones (#81):
#: each uses only crates below it, and siblings of one layer (workspace and
#: observability) never each other. The wire, generated from the schemas,
#: stands on no other workspace crate. Integrations are chat and its providers.
#: Member capabilities use the workspace's identity and record stores, without
#: depending on a code host or the server, which the client also builds.
_ALLOWED = {
    "loopback-auth": set(),
    "branvil": {"loopback-auth", "gb-base", "gb-runner"},
    "gb-runner": {"gb-base", "gb-vm"},
    "gb-base": set(),
    "gb-vm": {"gb-base"},
    "gb-workspace": {"gb-base"},
    "gb-observability": {"gb-base"},
    "gb-wire": set(),
    "gb-integrations": {"gb-base", "gb-config"},
    "gb-member": {"gb-base", "gb-workspace", "gb-observability"},
    "gb-config": {"gb-base", "gb-wire"},
    "gb-setup": {"gb-base", "gb-config"},
    "gb-environment": {"gb-base", "gb-config", "gb-vm", "gb-wire"},
    "gb-server": {
        "gb-runner",
        "gb-base",
        "gb-config",
        "gb-setup",
        "gb-environment",
        "gb-workspace",
        "gb-observability",
        "gb-wire",
        "loopback-auth",
        "gb-member",
        "gb-integrations",
        "branvil",
    },
    "guildbotics": {
        "gb-runner",
        "gb-base",
        "gb-server",
        "gb-environment",
        "branvil",
        "loopback-auth",
    },
}


def test_each_crate_uses_only_the_crates_below_it() -> None:
    assert set(_crates()) == set(_ALLOWED)
    for name, allowed in _ALLOWED.items():
        for table in ("dependencies", "dev-dependencies", "build-dependencies"):
            assert _uses(name, (table,)) <= allowed, (name, table)


# gb-server's top-level modules in layers (AGENTS.md, design boundaries).
# Records know no operation or screen; operations do not depend on the
# screens' read side; the API and screens may use anything.
_SERVER_RECORDS = {
    "auth_protocol",
    "branvil_vault",
    "chat_state",
    "command_protocol",
    "diagnostic_logging",
    "endpoint",
    "events",
    "execution",
    "i18n",
    "member_protocol",
    "required_io",
    "schedule",
    "work_stops",
}
_SERVER_OPERATIONS = {
    "chat_dispatch",
    "chat_receiver",
    "commands",
    "dispatcher",
    "host_window",
    "keep_awake",
    "member",
    "native_scheduler",
    "runner_member",
    "scheduler",
    "service",
    "service_runtime",
    "ticket_selector",
    "tool_login",
    "workflow_runtime",
}
_SERVER_SCREEN_READS = {
    "diagnostics",
    "member_status",
    "screens",
    "ticket_timeline",
    "ui",
    "verify",
}
_SERVER_API = _SERVER_SCREEN_READS | {
    "activity",
    "api",
    "auth",
    "chat_reset",
    "client",
    "client_release",
    "command_authoring",
    "command_catalog",
    "command_files_api",
    "config_api",
    "environment",
    "git_credentials",
    "health",
    "hub_data",
    "hub_status",
    "input_files",
    "intelligences",
    "provider_api",
    "run_files",
    "server",
    "service_settings",
    "setup_providers",
    "workspace",
}
_SERVER_TEST_ONLY = {"runtime_tests", "test_branvil", "test_chat", "test_logs"}


def _without_test_items(source: str) -> str:
    """Drops each item that only tests compile: `#[cfg(test)]` or
    `#[cfg(all(test, ...))]`. `any(test, ...)` also builds outside tests."""
    kept: list[str] = []
    lines = source.split("\n")
    k = 0
    while k < len(lines):
        if not re.match(r"\s*#\[cfg\((test\)|all\(test\b)", lines[k]):
            kept.append(lines[k])
            k += 1
            continue
        k += 1
        depth = 0
        opened = False
        while k < len(lines):
            line = lines[k]
            depth += line.count("{") - line.count("}")
            opened = opened or "{" in line
            k += 1
            if (opened and depth <= 0) or (not opened and line.rstrip().endswith(";")):
                break
    return "\n".join(kept)


def _use_paths(tree: str) -> list[list[str]]:
    """Each path of a `use` tree, its groups expanded and aliases dropped."""
    tokens = re.findall(r"\w+|[{},*]", tree)

    def paths(i: int, prefix: list[str]) -> tuple[list[list[str]], int]:
        path = list(prefix)
        while i < len(tokens) and tokens[i] not in ",}":
            if tokens[i] == "{":
                found: list[list[str]] = []
                i += 1
                while tokens[i] != "}":
                    more, i = paths(i, path)
                    found += more
                    i += tokens[i] == ","
                return found, i + 1
            if tokens[i] == "as":
                i += 1
            else:
                path.append(tokens[i])
            i += 1
        return [path], i

    return paths(0, [])[0]


def _root_names(source: str, depth: int) -> set[str]:
    """The crate-root items that the paths of a file name. A path starting
    with `crate`, `super` or `self` is followed from the module it is in:
    `depth` modules below the root, plus each inline `mod` block open there."""
    names: set[str] = set()
    braces = 0
    inline: list[int] = []
    for token in re.finditer(
        r"(?m:^[ \t]*(?:pub(?:\([^)]*\))?[ \t]+)?use\s+([^;]*);)|\bmod\s+\w+\s*\{|[{}]"
        r"|(?:\$crate|\bcrate|\bsuper|\bself)(?:::(?:super|self))*::\w+",
        source,
    ):
        text = token.group()
        if text.startswith("mod"):
            braces += 1
            inline.append(braces)
        elif text == "{":
            braces += 1
        elif text == "}":
            if inline and inline[-1] == braces:
                inline.pop()
            braces -= 1
        else:
            uses = _use_paths(token[1]) if token[1] else [text.split("::")]
            for path in uses:
                level = depth + len(inline)
                for segment in path:
                    if segment in ("crate", "$crate"):
                        level = 0
                    elif segment == "super":
                        level -= 1
                    elif segment != "self":
                        if level == 0:
                            names.add(segment)
                        break
    return names


def _server_module_uses() -> dict[str, set[str]]:
    """The top-level gb-server modules each one names, outside its tests."""
    src = ROOT / "crates/gb-server/src"
    modules = re.findall(
        r"^(?:pub(?:\([^)]*\))? )?mod (\w+);",
        (src / "lib.rs").read_text("utf-8"),
        re.MULTILINE,
    )
    uses: dict[str, set[str]] = {}
    for module in modules:
        files = [src / f"{module}.rs", *(src / module).rglob("*.rs")]
        named: set[str] = set()
        for path in files:
            relative = path.relative_to(src).as_posix()
            if not path.exists() or re.search(r"(^|_)tests?(\.rs|/)|/tests/", relative):
                continue
            named |= _root_names(
                _without_test_items(path.read_text("utf-8")),
                relative.count("/") + (path.name != "mod.rs"),
            )
        uses[module] = (named & set(modules)) - {module}
    return uses


def test_gb_server_modules_use_only_their_layer_and_below() -> None:
    uses = _server_module_uses()
    layers = (_SERVER_RECORDS, _SERVER_OPERATIONS, _SERVER_API, _SERVER_TEST_ONLY)
    # Each module, a new one included, sits in exactly one layer.
    assert sorted(m for layer in layers for m in layer) == sorted(uses)
    allowed = dict.fromkeys(_SERVER_RECORDS, _SERVER_RECORDS) | {
        m: set(uses) - _SERVER_SCREEN_READS for m in _SERVER_OPERATIONS
    }
    crossing = sorted(
        (module, used)
        for module, may_use in allowed.items()
        for used in uses[module] - may_use
    )
    assert crossing == []


def test_only_gb_vm_depends_on_the_microvm_sdk() -> None:
    users = set()
    for path in (ROOT / "crates").glob("*/Cargo.toml"):
        manifest = _load(path.relative_to(ROOT).as_posix())
        for scope in [manifest, *manifest.get("target", {}).values()]:
            for table in ("dependencies", "dev-dependencies", "build-dependencies"):
                if "microsandbox" in scope.get(table, {}):
                    users.add(path.parent.name)

    assert users == {"gb-vm"}


def test_the_runtime_crates_and_version_check_are_pinned() -> None:
    manifest = _load("crates/gb-vm/Cargo.toml")
    crates = manifest["dependencies"]
    runtime = (ROOT / "crates/gb-vm/src/lib.rs").read_text("utf-8")
    [checked] = re.findall(r'RUNTIME_VERSION: &str = "([^"]+)"', runtime)
    for name in ("microsandbox", "microsandbox-image", "microsandbox-utils"):
        assert crates[name]["version"] == f"={checked}"
        assert crates[name]["optional"] is True
        assert f"dep:{name}" in manifest["features"]["host"]


def _tested_crates(job: dict) -> set[str]:
    """The packages that a CI job's `cargo nextest run` commands select."""
    tested: set[str] = set()
    for command in job["commands"]:
        for line in command.splitlines():
            words = shlex.split(line, comments=True)
            starts = [
                i
                for i in range(len(words))
                if words[i : i + 3] == ["cargo", "nextest", "run"]
            ]
            if not starts:
                continue
            arguments = words[starts[0] + 3 :]
            selected = set(_crates()) if "--workspace" in arguments else set()
            for option, value in zip(arguments, arguments[1:]):
                if option in ("-p", "--package"):
                    selected.add(value)
                elif option == "--exclude":
                    selected.discard(value)
            tested |= selected
    return tested


def _rust_test_jobs() -> dict[str, dict]:
    jobs = {job["name"]: job for job in _load(".guildbotics-ci.toml")["jobs"]}
    return {name: job for name, job in jobs.items() if _tested_crates(job)}


def test_each_crate_is_tested_by_one_rust_test_job() -> None:
    jobs = {name: _tested_crates(job) for name, job in _rust_test_jobs().items()}

    assert set(jobs) == {"rust-test", "rust-test-branvil"}
    assert jobs["rust-test-branvil"] == {"branvil", "loopback-auth"}
    for crate in _crates():
        assert [name for name, tested in jobs.items() if crate in tested] in (
            ["rust-test"],
            ["rust-test-branvil"],
        ), crate


def test_rust_test_jobs_run_on_changes_to_what_their_tests_build_from() -> None:
    """A PR head skips a job whose paths match none of its changes, so each
    job's paths cover the workspace's Cargo and nextest settings and the files
    of every crate its tests build: otherwise a change reaches the job's tests
    only at the landing gate."""
    crates = _crates()
    workspace = [
        ROOT / "Cargo.toml",
        ROOT / "Cargo.lock",
        *ROOT.glob("rust-toolchain*"),
        *(path for path in (ROOT / ".cargo").rglob("*") if path.is_file()),
        ROOT / ".config/nextest.toml",
    ]
    for name, job in _rust_test_jobs().items():
        inputs = list(workspace)
        for crate in _built_from(_tested_crates(job)):
            directory = crates[crate]
            inputs += [directory / "Cargo.toml", *directory.glob("build.rs")]
            inputs += [
                path
                for part in ("src", "tests", "examples", "benches")
                for path in (directory / part).rglob("*")
                if path.is_file()
            ]
        uncovered = {
            path.relative_to(ROOT).as_posix()
            for path in inputs
            if not any(
                PurePosixPath(path.relative_to(ROOT).as_posix()).full_match(pattern)
                for pattern in job["paths"]
            )
        }
        assert uncovered == set(), name


def test_branvil_contracts_only_run_in_the_workspace_rust_test_job() -> None:
    jobs = _load(".guildbotics-ci.toml")["jobs"]
    assert all(job["name"] != "branvil-integration" for job in jobs)
    assert not (ROOT / "scripts/branvil-integration.sh").exists()
    commands = next(job["commands"] for job in jobs if job["name"] == "rust-test")
    assert any(
        "--workspace" in command
        and "--exclude gb-integrations" not in command
        and "-E" not in command
        for command in commands
    )


def test_python_ci_covers_its_inputs_and_skips_rust_and_desktop_sources() -> None:
    jobs = {job["name"]: job for job in _load(".guildbotics-ci.toml")["jobs"]}
    python = jobs["test"]
    policy = jobs["repo-policy"]
    assert python["required"] and not python.get("post_merge")
    assert policy["required"] and not policy.get("post_merge")
    assert not policy.get("paths")

    words = shlex.split("\n".join(python["commands"]))
    assert "cargo" not in words
    assert "not repo_policy" in words
    inputs = {
        "guildbotics",
        "tests",
        "scripts",
        ".cargo",
        "wire",
        "records/golden",
        "skills/guildbotics",
        ".agents/skills",
        ".claude/skills",
        "docker/agent-environment/cargo-wrapper.sh",
        "rust-toolchain.toml",
        "pyproject.toml",
        "uv.lock",
        ".python-version",
        "AGENTS.md",
        "README.md",
        "LICENSE",
        "third_party_licenses",
        ".gitattributes",
        ".gitignore",
        ".guildbotics-ci.toml",
    }
    inputs.update(
        word for word in words if not word.startswith("-") and (ROOT / word).exists()
    )

    def tracked(*pathspecs: str) -> set[str]:
        return set(
            subprocess.check_output(
                ["git", "ls-files", "-z", "--", *pathspecs], cwd=ROOT
            )
            .decode()
            .split("\0")
        ) - {""}

    # Use the same Git glob pathspecs as PR-head job selection.
    selected = tracked(*(f":(glob){pattern}" for pattern in python["paths"]))
    assert selected
    expected = tracked(*sorted(inputs))
    assert expected <= selected, sorted(expected - selected)
    assert not selected & tracked("crates", "desktop/src")


def test_repo_policy_runs_all_repository_wide_checks() -> None:
    job = next(
        job
        for job in _load(".guildbotics-ci.toml")["jobs"]
        if job["name"] == "repo-policy"
    )
    words = shlex.split("\n".join(job["commands"]))
    assert "repo_policy" in words
    assert {
        "tests/test_cargo_workspace.py",
        "tests/test_npm_workspace.py",
        "tests/test_retired_names.py",
        "tests/guildbotics/test_layer_boundaries.py",
        "tests/guildbotics/test_no_compat_code.py",
        "tests/scripts/test_check_schema_raise.py::test_repository_itself",
    } <= set(words)


@pytest.mark.parametrize(
    "name", ["client-windows", "client-linux", "go-client-windows", "go-client-linux"]
)
def test_client_release_jobs_fail_before_packaging_an_oversized_client(
    name: str, tmp_path: Path
) -> None:
    """An artifact above the limits is dropped without failing the job, so an
    oversized client would leave a verified commit that the Hub's update
    cannot distribute. Both the files and their zip must fit in 64 MiB."""
    [job] = [
        job
        for job in _load(".guildbotics-ci.toml")["jobs"]
        if any(artifact["name"] == name for artifact in job.get("artifacts", []))
    ]
    [commands] = job["commands"]
    options = commands.strip().splitlines()[0]
    [binary] = re.findall(r"^cp (\S+) client-release/", commands, re.MULTILINE)
    check = commands[
        commands.index("size=$(") : commands.index("mkdir -p client-release")
    ]
    client = tmp_path / binary
    client.parent.mkdir(parents=True)
    limit = 63 << 20
    for size, accepted in ((limit, True), (limit + 1, False)):
        with client.open("wb") as file:
            file.truncate(size)
        result = subprocess.run(
            ["sh", "-c", f"{options}\n{check}true"],
            cwd=tmp_path,
            capture_output=True,
            check=False,
        )
        assert (result.returncode == 0) is accepted, (size, result)


def test_every_client_release_artifact_has_the_size_check() -> None:
    """The size check's test covers every job that packages a client."""
    packaged = {
        artifact["name"]
        for job in _load(".guildbotics-ci.toml")["jobs"]
        for artifact in job.get("artifacts", [])
        if any(path.startswith("client-release/") for path in artifact["paths"])
    }
    assert packaged == {
        "client-windows",
        "client-linux",
        "go-client-windows",
        "go-client-linux",
    }
