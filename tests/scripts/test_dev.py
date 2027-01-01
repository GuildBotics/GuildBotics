"""Tests for the development launcher, scripts/dev.sh.

The launcher runs in a copy of the repository's layout with fake tools:
``npm``, ``go``, a ``scripts/go-build.sh`` that builds a fake ``guildbotics``,
and that ``guildbotics``, which records its calls and the signals it gets, says
what ``guildbotics server start`` says once GuildBotics and its code host
listen, and serves until the test releases it or a signal stops it.
"""

from __future__ import annotations

import json
import os
import shlex
import shutil
import signal
import subprocess
import sys
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import pytest

ROOT = Path(__file__).parents[2]

HELPER = """\
import json, os, signal, sys, time

args = sys.argv[1:]
env = os.environ
CODE_HOST_LISTENED = env["DEV_TEST_EVENTS"] + ".branvil"


def record(**extra):
    event = {
        "args": args,
        "pid": os.getpid(),
        "binary": env.get("DEV_TEST_BINARY", ""),
        "env": {
            name: env.get(name)
            for name in (
                "GUILDBOTICS_HOME",
                "GUILDBOTICS_CODE_HOST_DATA_DIR",
                "GUILDBOTICS_SERVER_PORT",
                "GUILDBOTICS_IDENTITY_ROOT",
                "GUILDBOTICS_CONFIG_DIR",
                "GUILDBOTICS_WORKSPACE_ROOT",
                "GUILDBOTICS_LOG",
                "GUILDBOTICS_RUNNER_TOKEN",
                "GUILDBOTICS_RUNNER_URL",
            )
        },
        "branvil_listened": os.path.exists(CODE_HOST_LISTENED),
        **extra,
    }
    with open(env["DEV_TEST_EVENTS"], "a", encoding="utf-8") as out:
        out.write(json.dumps(event) + "\\n")


record()
if args[:2] == ["server", "start"]:
    if "DEV_TEST_SERVER_FAILS" in env:
        sys.exit(int(env["DEV_TEST_SERVER_FAILS"]))

    # Every signal delivered, one byte each: Python runs a handler once
    # for signals that arrive before it does.
    wakeup, woken = os.pipe()
    os.set_blocking(wakeup, False)
    os.set_blocking(woken, False)
    signal.set_wakeup_fd(woken)
    for stop in (signal.SIGINT, signal.SIGTERM):
        signal.signal(stop, lambda *_: None)
    port = env["GUILDBOTICS_SERVER_PORT"]
    print(f"\\nGUILDBOTICS_APP_API_PORT={port}", flush=True)
    if os.path.exists(CODE_HOST_LISTENED):
        os.unlink(CODE_HOST_LISTENED)
    branvil_at = time.monotonic() + float(env.get("DEV_TEST_BRANVIL_DELAY", "0"))
    release = env["DEV_TEST_RELEASE"]
    stopped = None
    while not os.path.exists(release):
        if not os.path.exists(CODE_HOST_LISTENED) and time.monotonic() >= branvil_at:
            open(CODE_HOST_LISTENED, "w").close()
            print("INFO gb_server: Code host ready on the shared listener", file=sys.stderr, flush=True)
        try:
            for signum in os.read(wakeup, 64):
                record(signal=signal.Signals(signum).name)
                print(f"stopping on {signal.Signals(signum).name}", file=sys.stderr, flush=True)
                stopped = stopped or time.monotonic()
        except BlockingIOError:
            pass
        # Long enough for a second signal, had the launcher sent one.
        if stopped and time.monotonic() - stopped > 0.5:
            break
        time.sleep(0.01)
    if "DEV_TEST_CHECK_CHILDREN" in env:
        try:
            pid, _ = os.waitpid(-1, os.WNOHANG)
        except ChildProcessError:
            pass
        else:
            assert pid == 0, f"unreaped child {pid}"
    sys.exit(int(env.get("DEV_TEST_SERVER_EXIT", "0")))
elif args == ["open"]:
    time.sleep(float(env.get("DEV_TEST_OPEN_SLEEP", "0")))
    sys.exit(int(env.get("DEV_TEST_BROWSER_EXIT", "0")))
"""


def executable(path: Path, script: str) -> None:
    path.write_text("#!/bin/sh\nset -eu\n" + script, encoding="utf-8")
    path.chmod(0o755)


class Launcher:
    """A copy of the repository with fake tools, and the launcher runs in it."""

    def __init__(self, root: Path) -> None:
        self.root = root
        self.repo = root / "checkout with spaces"
        (self.repo / "scripts").mkdir(parents=True)
        shutil.copy(ROOT / "scripts/dev.sh", self.repo / "scripts/dev.sh")
        lock = self.repo / "package-lock.json"
        lock.write_text("{}", encoding="utf-8")
        os.utime(lock, (1000, 1000))
        self.marker = self.repo / "node_modules/.package-lock.json"
        self.marker.parent.mkdir()
        self.marker.touch()
        self.script = self.repo / "scripts/dev.sh"
        self.binary = self.repo / "target/go/guildbotics"
        self.home = root / "home"
        self.data = root / "data with spaces"
        tools = root / "tools"
        tools.mkdir()
        # Only the server and browser need Python. Keep the build steps
        # cheap when many launchers start together on a cold CI worker.
        executable(tools / "go", "exit 0")
        executable(
            tools / "npm",
            """\
printf '%s\\t' "$@" >> "$DEV_TEST_NPM"
echo >> "$DEV_TEST_NPM"
echo "npm $1" >&2
if [ "$1" = ci ]; then : > node_modules/.package-lock.json; fi
""",
        )
        helper = root / "helper.py"
        helper.write_text(HELPER, encoding="utf-8")
        binary = root / "guildbotics"
        executable(
            binary,
            'echo "starting $1" >&2\nexport DEV_TEST_BINARY="$0"\nexec '
            + shlex.join([sys.executable, "-IS", str(helper)])
            + ' "$@"\n',
        )
        self.binary.parent.mkdir(parents=True)
        executable(
            self.repo / "scripts/go-build.sh",
            f"""\
printf '%s\\n' "$PWD" "$@" >> "$DEV_TEST_BUILD"
echo "go-build" >&2
[ "$2" = -o ]
ln -sf {shlex.quote(str(binary))} "$3"
exit "${{DEV_TEST_BUILD_EXIT:-0}}"
""",
        )
        self.npm = root / "npm.log"
        self.build = root / "build.log"
        self.log = root / "events.jsonl"
        env = {
            key: value
            for key, value in os.environ.items()
            if key not in ("GUILDBOTICS_SERVER_PORT", "GUILDBOTICS_LOG")
        }
        self.env = {
            **env,
            "HOME": str(self.home),
            "PATH": str(tools) + os.pathsep + os.environ["PATH"],
            "DEV_TEST_NPM": str(self.npm),
            "DEV_TEST_BUILD": str(self.build),
            "DEV_TEST_EVENTS": str(self.log),
            "GUILDBOTICS_RUNNER_TOKEN": "test-unrelated-credential",
            "GUILDBOTICS_RUNNER_URL": "http://example.invalid/unrelated",
            "GUILDBOTICS_IDENTITY_ROOT": str(root / "production identities"),
            "GUILDBOTICS_CONFIG_DIR": str(root / "production/.guildbotics/config"),
        }
        self.runs = 0
        self.procs: list[subprocess.Popen[bytes]] = []

    def events(self) -> list[dict[str, Any]]:
        if not self.log.exists():
            return []
        return [
            json.loads(line)
            for line in self.log.read_text(encoding="utf-8").splitlines(keepends=True)
            if line.endswith("\n")
        ]

    def calls(self, *prefix: str) -> list[dict[str, Any]]:
        return [
            e
            for e in self.events()
            if e["args"][: len(prefix)] == list(prefix) and "signal" not in e
        ]

    def signals(self) -> list[str]:
        return [e["signal"] for e in self.events() if "signal" in e]

    def server(self) -> dict[str, Any]:
        return self.calls("server", "start")[0]

    def run(self, *args: str, **extra_env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["bash", str(self.script), *args],
            cwd=self.root,
            env={**self.env, **extra_env},
            capture_output=True,
            text=True,
            check=False,
            # Its output ends once nothing it started is left.
            timeout=20,
        )

    def start(
        self, *args: str, **extra_env: str
    ) -> tuple[subprocess.Popen[bytes], Path, Path]:
        """Starts the launcher and waits until it serves."""
        run = self.spawn(*args, **extra_env)
        wait_until(
            lambda: "Press Ctrl-C to stop." in run[1].read_text("utf-8"),
            run[0],
            output=run[1],
        )
        return run

    def spawn(
        self, *args: str, **extra_env: str
    ) -> tuple[subprocess.Popen[bytes], Path, Path]:
        """Starts the launcher in a session of its own."""
        self.runs += 1
        output = self.root / f"output-{self.runs}.txt"
        release = self.root / f"release-{self.runs}"
        with output.open("w", encoding="utf-8") as out:
            proc = subprocess.Popen(
                ["bash", str(self.script), *args],
                cwd=self.root,
                env={**self.env, "DEV_TEST_RELEASE": str(release), **extra_env},
                stdout=out,
                stderr=subprocess.STDOUT,
                start_new_session=True,
            )
        self.procs.append(proc)
        return proc, output, release

    @staticmethod
    def finish(run: tuple[subprocess.Popen[bytes], Path, Path]) -> None:
        proc, _, release = run
        release.touch()
        assert proc.wait(timeout=5) == 0

    def stop(self) -> None:
        """Stops every process of each launcher's group: its server can outlive it."""
        for proc in self.procs:
            for sig in (signal.SIGTERM, signal.SIGKILL):
                deadline = time.monotonic() + 5
                try:
                    os.killpg(proc.pid, sig)
                    while time.monotonic() < deadline:
                        proc.poll()
                        os.killpg(proc.pid, 0)
                        time.sleep(0.02)
                except ProcessLookupError, PermissionError:
                    break  # only zombies left: EPERM on macOS
            proc.wait(timeout=5)


def wait_until(
    predicate: Callable[[], bool],
    proc: subprocess.Popen[bytes] | None = None,
    *,
    output: Path | None = None,
) -> None:
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        if predicate():
            return
        if proc is not None:
            assert proc.poll() is None, "The launcher exited before the expected event"
        time.sleep(0.02)
    detail = output.read_text("utf-8") if output else ""
    pytest.fail(f"The launcher did not reach the expected event\n{detail}")


@pytest.fixture
def launcher(tmp_path: Path) -> Iterator[Launcher]:
    launcher = Launcher(tmp_path)
    yield launcher
    launcher.stop()


def test_the_launcher_runs_the_hub_build_of_the_server_from_the_checkout(
    launcher: Launcher,
) -> None:
    launcher.finish(launcher.start("--no-open"))

    assert launcher.build.read_text("utf-8").splitlines() == [
        str(launcher.repo),
        "--embed-runtime",
        "-o",
        str(launcher.binary),
        "./go/cmd/guildbotics",
    ]
    assert launcher.server()["binary"] == str(launcher.binary)


def test_the_launcher_becomes_the_server_and_leaves_no_child_to_reap(
    launcher: Launcher,
) -> None:
    if sys.platform == "linux":
        # In a nested PID namespace ps can fail even to find itself.
        executable(launcher.root / "tools/ps", "exit 1")
    run = launcher.start("--no-open", DEV_TEST_CHECK_CHILDREN="1")
    proc = run[0]
    time.sleep(0.5)

    # Signals reach the server itself, with nothing in between.
    assert launcher.server()["pid"] == proc.pid
    launcher.finish(run)


def test_a_failed_build_ends_the_launcher_with_its_status(launcher: Launcher) -> None:
    result = launcher.run("--no-open", DEV_TEST_BUILD_EXIT="101")

    assert result.returncode == 101
    assert launcher.events() == []


@pytest.mark.parametrize(
    ("state", "installs"),
    [
        ("missing-marker", True),
        ("current", False),
        ("changed-lock", True),
    ],
)
def test_dependency_installation_tracks_the_workspace_lockfile(
    launcher: Launcher, state: str, installs: bool
) -> None:
    if state == "missing-marker":
        launcher.marker.unlink()
    else:
        os.utime(launcher.marker, (2000, 2000))
    if state == "changed-lock":
        lock = launcher.repo / "package-lock.json"
        lock.write_text('{"updated": true}', encoding="utf-8")
        os.utime(lock, (3000, 3000))

    launcher.finish(launcher.start("--no-open"))

    calls = launcher.npm.read_text("utf-8").splitlines()
    assert [line.removesuffix("\t").split("\t") for line in calls] == (
        [["ci"]] if installs else []
    ) + [["run", "build", "--workspace", "desktop"]]


def test_the_server_runs_on_data_and_a_port_of_its_own(launcher: Launcher) -> None:
    launcher.finish(launcher.start("--no-open"))
    launcher.finish(
        launcher.start(
            "--no-open", "--data-dir", "relative data", GUILDBOTICS_SERVER_PORT="9911"
        )
    )

    default, chosen = (e["env"] for e in launcher.calls("server", "start"))
    assert default["GUILDBOTICS_HOME"] == str(launcher.home / ".gbb/dev/home")
    assert default["GUILDBOTICS_CODE_HOST_DATA_DIR"] == str(
        launcher.home / ".gbb/dev/code-host"
    )
    assert default["GUILDBOTICS_SERVER_PORT"] == "8866"
    assert chosen["GUILDBOTICS_HOME"] == str(launcher.root / "relative data/home")
    assert chosen["GUILDBOTICS_CODE_HOST_DATA_DIR"] == str(
        launcher.root / "relative data/code-host"
    )
    assert chosen["GUILDBOTICS_SERVER_PORT"] == "9911"


def test_the_server_isolates_identities_and_keeps_the_callers_log(
    launcher: Launcher,
) -> None:
    launcher.finish(launcher.start("--no-open", GUILDBOTICS_LOG="warn"))

    env = launcher.server()["env"]
    assert env["GUILDBOTICS_IDENTITY_ROOT"] is None
    assert env["GUILDBOTICS_CONFIG_DIR"] is None
    assert env["GUILDBOTICS_LOG"] == "warn"


@pytest.mark.parametrize("device_has_one", [True, False])
def test_the_devices_runtime_is_linked_under_the_datas_home(
    launcher: Launcher, device_has_one: bool
) -> None:
    runtime = launcher.home / ".guildbotics/data/msb"
    if device_has_one:
        runtime.mkdir(parents=True)

    launcher.finish(launcher.start("--no-open", "--data-dir", str(launcher.data)))

    linked = launcher.data / "home/data/msb"
    assert linked.is_symlink() == device_has_one
    if device_has_one:
        assert linked.readlink() == runtime


def test_a_link_left_dangling_is_kept(launcher: Launcher) -> None:
    (launcher.home / ".guildbotics/data/msb").mkdir(parents=True)
    linked = launcher.data / "home/data/msb"
    linked.parent.mkdir(parents=True)
    linked.symlink_to(launcher.root / "gone")

    launcher.finish(launcher.start("--no-open", "--data-dir", str(launcher.data)))

    assert linked.readlink() == launcher.root / "gone"


def test_a_relative_workspace_is_the_callers(launcher: Launcher) -> None:
    launcher.finish(launcher.start("--no-open", GUILDBOTICS_WORKSPACE_ROOT="ws"))
    launcher.finish(
        launcher.start("--no-open", GUILDBOTICS_WORKSPACE_ROOT="/elsewhere/ws")
    )

    relative, absolute = (e["env"] for e in launcher.calls("server", "start"))
    assert relative["GUILDBOTICS_WORKSPACE_ROOT"] == str(launcher.root / "ws")
    assert absolute["GUILDBOTICS_WORKSPACE_ROOT"] == "/elsewhere/ws"


def test_the_application_opens_once_with_this_data_directory(
    launcher: Launcher,
) -> None:
    # What the latest start said is not what this one says.
    launcher.data.mkdir()
    (launcher.data / "server.out").write_text(
        "\nGUILDBOTICS_APP_API_PORT=8866\n", "utf-8"
    )
    (launcher.data / "server.log").write_text("listening on http://old\n", "utf-8")
    run = launcher.start("--data-dir", str(launcher.data), DEV_TEST_BRANVIL_DELAY="1")
    wait_until(lambda: launcher.calls("open") != [], run[0])
    launcher.finish(run)

    [opening] = launcher.calls("open")
    assert opening["args"] == ["open"]
    assert opening["env"]["GUILDBOTICS_HOME"] == str(launcher.data / "home")
    # The application waits for the code host as well as GuildBotics.
    assert opening["branvil_listened"]


def test_a_browser_failure_keeps_the_server_running_until_terminated(
    launcher: Launcher,
) -> None:
    proc, _, _ = launcher.start(DEV_TEST_BROWSER_EXIT="7", DEV_TEST_SERVER_EXIT="5")
    wait_until(lambda: launcher.calls("open") != [], proc)
    time.sleep(0.3)
    assert proc.poll() is None
    proc.terminate()

    assert proc.wait(timeout=5) == 5
    assert launcher.signals() == ["SIGTERM"]
    [opening] = launcher.calls("open")
    assert opening["args"] == ["open"]
    with pytest.raises(ProcessLookupError):
        os.kill(launcher.server()["pid"], 0)


def test_no_open_skips_the_browser(launcher: Launcher) -> None:
    launcher.finish(launcher.start("--no-open"))

    assert launcher.calls("open") == []


def test_a_ctrl_c_reaches_the_server_once_and_ends_with_it(
    launcher: Launcher,
) -> None:
    proc, output, _ = launcher.start(
        "--no-open", "--data-dir", str(launcher.data), DEV_TEST_SERVER_EXIT="3"
    )
    os.killpg(proc.pid, signal.SIGINT)

    assert proc.wait(timeout=5) == 3
    # A second one would tell the server to cancel the commands it runs.
    assert launcher.signals() == ["SIGINT"]
    # What the server says as it stops still reaches the terminal and the log.
    wait_until(lambda: "stopping on SIGINT" in output.read_text(encoding="utf-8"))
    assert "stopping on SIGINT" in (launcher.data / "server.log").read_text("utf-8")


def test_a_termination_after_a_ctrl_c_reaches_the_server_as_it_is(
    launcher: Launcher,
) -> None:
    proc, _, _ = launcher.start("--no-open")
    os.killpg(proc.pid, signal.SIGINT)
    wait_until(lambda: launcher.signals() == ["SIGINT"], proc)
    proc.terminate()

    proc.wait(timeout=5)
    assert launcher.signals() == ["SIGINT", "SIGTERM"]


@pytest.mark.parametrize(
    ("while_", "extra"),
    [
        ("waiting for branvil", {"DEV_TEST_BRANVIL_DELAY": "30"}),
        ("opening the browser", {"DEV_TEST_OPEN_SLEEP": "30"}),
    ],
)
def test_a_ctrl_c_during_startup_reaches_the_server_once_too(
    launcher: Launcher, while_: str, extra: dict[str, str]
) -> None:
    proc, _, _ = launcher.spawn(DEV_TEST_SERVER_EXIT="3", **extra)
    if while_ == "waiting for branvil":
        wait_until(lambda: launcher.calls("server", "start") != [], proc)
    else:
        wait_until(lambda: launcher.calls("open") != [], proc)
    time.sleep(0.3)
    os.killpg(proc.pid, signal.SIGINT)

    assert proc.wait(timeout=5) == 3
    assert launcher.signals() == ["SIGINT"]


def test_termination_stops_the_server_and_keeps_its_log(launcher: Launcher) -> None:
    proc, _, _ = launcher.start(
        "--no-open", "--data-dir", str(launcher.data), DEV_TEST_SERVER_EXIT="5"
    )
    os.killpg(proc.pid, signal.SIGTERM)

    assert proc.wait(timeout=5) == 5
    assert launcher.signals() == ["SIGTERM"]
    log = launcher.data / "server.log"
    wait_until(lambda: "stopping on SIGTERM" in log.read_text(encoding="utf-8"))
    with pytest.raises(ProcessLookupError):
        os.kill(launcher.server()["pid"], 0)


def test_a_server_that_cannot_start_ends_the_launcher_with_its_status(
    launcher: Launcher,
) -> None:
    result = launcher.run(DEV_TEST_SERVER_FAILS="4")

    assert result.returncode == 4
    assert "Press Ctrl-C" not in result.stdout
    assert launcher.calls("open") == []
