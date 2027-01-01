"""Exercise the POSIX installer with OS commands replaced on PATH."""

from __future__ import annotations

import json
import os
import plistlib
import shlex
import shutil
import subprocess
import sys
import time
from pathlib import Path

import pytest

SCRIPT = Path(__file__).resolve().parents[2] / "scripts/hub-forward.sh"

STUB = """\
import json, os, sys
from pathlib import Path
name = Path(sys.argv[0]).name
args = sys.argv[1:]
root = Path(os.environ['HF_ROOT'])
with (root / 'calls').open('a', encoding='utf-8') as f:
    f.write(json.dumps([name, *args]) + '\\n')
if name == 'uname':
    print(('arm64' if os.environ['HF_OS']=='Darwin' else 'x86_64') if args==['-m'] else os.environ['HF_OS'])
elif name == 'id':
    print('1234')
elif name == 'launchctl':
    loaded = root / 'loaded'
    if args[0] == 'print':
        if not loaded.exists():
            sys.exit(1)
        print('state = ' + os.environ.get('HF_STATE', 'running'))
    if args[0] == 'bootout':
        loaded.unlink()
    if args[0] == 'bootstrap':
        loaded.touch()
elif name == 'systemctl' and args[1:2] == ['status']:
    state = os.environ.get('HF_STATE', 'running')
    print('Active: ' + ('active (running)' if state == 'running' else 'activating (auto-restart)'))
    sys.exit(0 if state == 'running' else 3)
elif name == 'ssh' and '-N' in args:
    print('Permission denied (publickey).', file=sys.stderr)
    sys.exit(255)
elif name == 'ssh' and os.environ.get('HF_DETACHED'):
    sys.exit(255)
elif name == 'ssh-keygen':
    Path(args[-1]).touch()
elif name == 'ssh' and args[-1].startswith('join '):
    path = next(v for v in args if v.startswith('UserKnownHostsFile='))
    Path(path.split('=',1)[1].strip('"')).touch()
    outcome = os.environ.get('HF_JOIN')
    errors = {
        'refused': 'Permission denied',
        'offline': 'Connection refused',
        'timeout': 'ssh_dispatch_run_fatal: Connection to 192.0.2.1 port 22: Broken pipe',
        'busy': 'kex_exchange_identification: Connection closed by remote host',
    }
    if outcome in errors:
        print(errors[outcome], file=sys.stderr)
        sys.exit(255)
    print('ABCD-EFGH')
    if outcome == 'pending':
        sys.exit(0)
    print('x'*43)
elif name == 'curl':
    assert 'x'*43 in sys.stdin.read()
    # As curl --retry does, report each failed attempt before the next one.
    print('curl: (7) Failed to connect to 127.0.0.1', file=sys.stderr)
    if os.environ.get('HF_DOWNLOAD') == 'failed':
        print('curl: (22) The requested URL returned error: 404', file=sys.stderr)
        sys.exit(22)
    Path(args[-1]).write_text('#!/bin/sh\\nread code && test "$1" = enroll && test "${#code}" = 43\\n')
if os.environ.get('HF_FAIL') == name + ' ' + ' '.join(args):
    sys.exit(7)
"""


class Installer:
    def __init__(self, root: Path, os_name: str):
        self.root = root
        self.os_name = os_name
        self.home = root / "home space '&%$東京"
        self.home.mkdir()
        self.tools = root / "tools space '&%$"
        self.tools.mkdir()
        self.env = {
            **os.environ,
            "HOME": str(self.home),
            "XDG_CONFIG_HOME": str(self.home / "config"),
            "PATH": f"{self.tools}{os.pathsep}{os.environ['PATH']}",
            "HF_ROOT": str(root),
            "HF_OS": os_name,
            "SSH_AUTH_SOCK": "/must/not/inherit",
        }
        for name in (
            "launchctl",
            "systemctl",
            "ssh",
            "ssh-keygen",
            "curl",
            "uname",
            "id",
        ):
            path = self.tools / name
            path.write_text(f"#!{sys.executable}\n{STUB}", encoding="utf-8")
            path.chmod(0o755)

    def run(self, *args: str, ok: bool = True):
        (self.root / "calls").write_text("", encoding="utf-8")
        result = subprocess.run(
            ["sh", str(SCRIPT), *args],
            env=self.env,
            text=True,
            capture_output=True,
            timeout=20,
            check=False,
        )
        if ok:
            assert result.returncode == 0, result.stderr
        else:
            assert result.returncode != 0
        return result

    @property
    def calls(self):
        return [
            json.loads(line) for line in (self.root / "calls").read_text().splitlines()
        ]

    @property
    def service(self):
        if self.os_name == "Darwin":
            return self.home / "Library/LaunchAgents/local.hub-forward.plist"
        return self.home / "config/systemd/user/hub-forward.service"

    def definition(self):
        if self.os_name == "Darwin":
            return plistlib.loads(self.service.read_bytes())
        return dict(
            line.split("=", 1)
            for line in self.service.read_text().splitlines()
            if "=" in line
        )

    def ssh_args(self):
        definition = self.definition()
        if self.os_name == "Darwin":
            # Drop the shell that points stderr at the error file.
            return definition["ProgramArguments"][5:]
        # Decode the subset of systemd syntax emitted here. Actual ssh is a stub.
        return [
            word.replace("%%", "%").replace("$$", "$")
            for word in shlex.split(definition["ExecStart"])[1:]
        ]


@pytest.fixture(params=["Darwin", "Linux"])
def installer(tmp_path, request):
    return Installer(tmp_path, request.param)


def test_join_update_and_leave(installer):
    join = ("join", "--hub", "hub", "--port", "12345")
    # A retried attempt that the next one recovers is not a failure.
    assert "curl:" not in installer.run(*join).stderr
    service = installer.definition()
    if installer.os_name == "Darwin":
        assert service["KeepAlive"] is True
    else:
        assert service["Restart"] == "always"
        assert service["RestartSec"] == "15"
    args = installer.ssh_args()
    assert args[0] == str(installer.tools / "ssh")
    assert args[-4:] == ["-L", "127.0.0.1:12345:127.0.0.1:12345", "--", "gbf12345@hub"]
    for option in (
        "-N",
        "IdentitiesOnly=yes",
        "IdentityAgent=none",
        "BatchMode=yes",
        "StrictHostKeyChecking=yes",
        "ExitOnForwardFailure=yes",
    ):
        assert option in args
    assert args[args.index("-F") + 1] == "/dev/null"
    key = Path(args[args.index("-i") + 1])
    assert key.is_file()
    original = installer.service.read_bytes()
    installer.run(*join)
    assert installer.service.read_bytes() == original
    assert not any(c[0] == "ssh-keygen" for c in installer.calls)
    installer.run("status")
    # The installer stub leaves no CLI to perform local cleanup.
    signing = installer.home / ".guildbotics/bin/guildbotics.signing"
    signing.parent.mkdir(parents=True)
    signing.write_text("previous identity")
    installer.env["HF_DETACHED"] = "1"
    installer.run("leave")
    assert signing.exists() == (installer.os_name != "Darwin")
    assert not (installer.home / ".hub-forward").exists()
    assert not installer.service.exists()
    assert any(c[0] == "ssh" and c[-1] == "leave" for c in installer.calls)
    installer.run("leave")
    assert not (installer.home / ".ssh").exists()


@pytest.mark.parametrize(
    "args",
    [
        [],
        ["--port", "12345"],
        ["--hub", "-oProxyCommand=evil", "--port", "12345"],
        ["--hub", "hub; touch bad", "--port", "12345"],
        ["--hub", "hub", "--port", "0"],
        ["--hub", "hub", "--port", "65536"],
        ["--hub", "hub", "--port", "1e3"],
        ["--hub", "hub", "--port", "001"],
        ["--hub", "hub", "--port", "999999999999999999999999999"],
        ["--hub", "hub", "--port"],
        ["--hub", "hub", "--port", "1", "--unknown", "x"],
        ["--hub", "hub", "--port", "1", "--agent-socket", "relative"],
        ["--hub", "hub", "--port", "1", "--agent-socket", "/agent\nsocket"],
        ["--hub", "hub", "--port", "1", "--agent-socket", "/agent\tsocket"],
    ],
)
def test_rejects_invalid_input_without_changing_service(installer, args):
    installer.run("join", "--hub", "hub", "--port", "10000")
    before = installer.service.read_bytes()
    installer.run("join", *args, ok=False)
    assert installer.service.read_bytes() == before
    assert not any(
        call[0] in ("systemctl", "launchctl", "ssh") for call in installer.calls
    )


def test_command_failure_is_visible(installer):
    installer.run("join", "--hub", "hub", "--port", "12345")
    installer.env["HF_FAIL"] = (
        "launchctl bootout gui/1234/local.hub-forward"
        if installer.os_name == "Darwin"
        else "systemctl --user restart hub-forward.service"
    )
    installer.run("join", "--hub", "hub", "--port", "12345", ok=False)


def test_systemd_accepts_generated_definition(tmp_path):
    analyzer = shutil.which("systemd-analyze")
    if not analyzer:
        pytest.skip("systemd-analyze is not installed")
    installer = Installer(tmp_path, "Linux")
    installer.run("join", "--hub", "hub", "--port", "12345")
    result = subprocess.run(
        [analyzer, "verify", str(installer.service)],
        text=True,
        capture_output=True,
        timeout=20,
        check=False,
    )
    assert result.returncode == 0, result.stderr


@pytest.mark.parametrize("os_name", ["Darwin", "Linux"])
def test_hub_setup_and_copy(tmp_path, os_name):
    tools = tmp_path / "bin"
    tools.mkdir()
    env = {
        "HOME": str(tmp_path),
        "PATH": f"{tools}:/usr/bin:/bin",
        "OS_NAME": os_name,
        "ROOT": str(tmp_path),
    }
    # Relocate the privileged installation and replace its OS commands.
    script = tmp_path / "setup"
    source = SCRIPT.with_name("hub-accept.sh").read_text()
    script.write_text(
        source.replace("/etc/", str(tmp_path) + "/etc/")
        .replace("/var/empty", str(tmp_path) + "/var/empty")
        .replace("/usr/bin/curl", str(tools / "curl"))
    )
    # This process stands in for sshd's monitor. When /proc uses the work's
    # PID and ps uses the sandbox's, read this monitor's start tick directly.
    if sys.platform == "linux" and os.readlink("/proc/self") != str(os.getpid()):
        env["MONITOR"] = str(os.getpid())
        env["MONITOR_STAT"] = f"/proc/{os.readlink('/proc/self')}/stat"
        ps = tools / "ps"
        ps.write_text(r"""#!/bin/sh
[ "$*" = "-p $MONITOR -o lstart=" ] || exit 1
awk '{ sub(/^.*\) /, ""); print $20 }' "$MONITOR_STAT"
""")
        ps.chmod(0o755)
    for command in (
        "uname",
        "id",
        "dscl",
        "dseditgroup",
        "useradd",
        "sshd",
        "systemctl",
        "launchctl",
        "chown",
        "pkill",
        "curl",
    ):
        stub = tools / command
        stub.write_text("""#!/bin/sh
echo "${0##*/} $*" >> "$ROOT/calls"
case "${0##*/}" in
 uname) echo "$OS_NAME";;
 id)
    if [ "$1" != -u ]; then test -e "$ROOT/$1"
    elif [ -n "$2" ]; then test -e "$ROOT/$2" || exit 1; echo "${2#gbf}"
    else echo 0; fi;;
 useradd) touch "$ROOT/gbf$GUILDBOTICS_SERVER_PORT";;
 dscl) if [ "$2" = -create ]; then touch "$ROOT/gbf$GUILDBOTICS_SERVER_PORT"; fi;;
 sshd) if [ "$1" = -T ]; then sed 's/^ *//' "$ROOT/etc/ssh/sshd_config.d/00-guildbotics-$GUILDBOTICS_SERVER_PORT.conf"; fi;;
 systemctl)
    case "$1" in
        mask) touch "$ROOT/masked-$2";;
        is-enabled) if [ -e "$ROOT/masked-$2" ]; then echo masked; else echo enabled; exit 1; fi;;
    esac;;
 curl)
    input=$(cat)
    [ -n "$ANSWER" ] || exit 7
    case "$*" in
        */keys) echo "$ANSWER";;
        */watch) echo "$input" > "$ROOT/watch"; echo active; echo stop;;
    esac;;
 pkill)
    # Match the session's process name as each OS reports it.
    name=sshd-session
    [ "$OS_NAME" = Darwin ] && name="sshd-session: gbf$GUILDBOTICS_SERVER_PORT"
    for pattern; do :; done
    case " $* " in *" -x "*) pattern="^($pattern)"'$';; esac
    printf '%s\n' "$name" | grep -Eq -- "$pattern" || exit 1
    echo "$*" > "$ROOT/pending"; mv "$ROOT/pending" "$ROOT/stopped";;
esac
""")
        stub.chmod(0o755)
    for port in ("7878", "8787"):
        env["GUILDBOTICS_SERVER_PORT"] = port
        for action in ("forward-setup", "forward-setup", "forward-status"):
            subprocess.run(["sh", str(script), action], env=env, check=True, timeout=10)
        conf = (
            tmp_path / f"etc/ssh/sshd_config.d/00-guildbotics-{port}.conf"
        ).read_text()
        assert f"Match User gbf{port}\n" in conf
        assert f"PermitOpen 127.0.0.1:{port}\n" in conf
        keys = tmp_path / f"etc/guildbotics-forward/{port}/keys"
        response = subprocess.run(
            [str(keys), "a" * 68], env=env, capture_output=True, check=False, timeout=10
        )
        assert response.returncode and not response.stdout
        assert (
            f":{1024 + (int(port) + 32000) % 64512}/keys"
            in (tmp_path / "calls").read_text()
        )
        key = "a" * 68
        approval = "f" * 64
        allowed = (
            f'restrict,port-forwarding,permitopen="127.0.0.1:{port}",'
            f'command="{keys.parent}/apply {key}" ssh-ed25519 {key}'
        )
        result = subprocess.run(
            [str(keys), key],
            env={**env, "ANSWER": f"{allowed} {approval}"},
            capture_output=True,
            text=True,
            check=True,
            timeout=10,
        )
        assert result.stdout.strip() == allowed
        stopped = tmp_path / "stopped"
        deadline = time.monotonic() + 5
        while not stopped.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        assert stopped.read_text().startswith(f"-P {os.getpid()} -u gbf{port} ")
        assert (tmp_path / "watch").read_text().strip() == f"{key} {approval}"
        stopped.unlink()
        # A file restored from another version is reported and rewritten.
        conf_path = tmp_path / f"etc/ssh/sshd_config.d/00-guildbotics-{port}.conf"
        for path, stale in (
            (keys, "#!/bin/sh\nexit 1\n"),
            (keys.parent / "apply", "#!/bin/sh\nexit 1\n"),
            # Every effective setting that sshd -T reports still matches.
            (conf_path, conf.replace("    PermitTunnel no\n", "")),
        ):
            current = path.read_text()
            path.write_text(stale)
            status = subprocess.run(
                ["sh", str(script), "forward-status"],
                env=env,
                capture_output=True,
                text=True,
                check=False,
                timeout=10,
            )
            assert status.returncode == 1 and "Not ready" in status.stderr
            subprocess.run(
                ["sh", str(script), "forward-setup"], env=env, check=True, timeout=10
            )
            assert path.read_text() == current
        if os_name == "Linux":
            # A forwarding login has a home to enter and starts no service manager.
            assert (tmp_path / "var/empty").is_dir()
            masked = tmp_path / f"masked-user@{port}.service"
            for undo in (masked.unlink, (tmp_path / "var/empty").rmdir):
                undo()
                status = subprocess.run(
                    ["sh", str(script), "forward-status"],
                    env=env,
                    capture_output=True,
                    text=True,
                    check=False,
                    timeout=10,
                )
                assert status.returncode == 1 and "Not ready" in status.stderr
                subprocess.run(
                    ["sh", str(script), "forward-setup"],
                    env=env,
                    check=True,
                    timeout=10,
                )
                assert masked.exists() and (tmp_path / "var/empty").is_dir()
    calls = (tmp_path / "calls").read_text()
    assert calls.count(
        "launchctl kickstart" if os_name == "Darwin" else "systemctl reload"
    ) == (4 if os_name == "Darwin" else 6) * len(("7878", "8787"))
    assert ("PrimaryGroupID -2" if os_name == "Darwin" else "useradd --system") in calls


@pytest.mark.parametrize(
    ("outcome", "message"),
    [
        ("pending", "Approval expired or refused"),
        ("refused", "Key refused"),
        ("offline", "Hub unreachable"),
        ("timeout", "Run join again and answer the prompt promptly"),
        ("busy", "Hub unreachable"),
    ],
)
def test_join_failure_before_and_after_code(installer, outcome, message):
    installer.env["HF_JOIN"] = outcome
    result = installer.run("join", "--hub", "studio", ok=False)
    assert message in result.stderr
    assert ("Approval: ABCD-EFGH" in result.stderr) == (outcome == "pending")
    assert ("Hub unreachable" in result.stderr) == (outcome in ("offline", "busy"))
    assert not installer.service.exists()
    assert not any(call[0] == "curl" for call in installer.calls)


def test_a_joined_machine_is_offered_the_claude_login(installer):
    cli = installer.home / ".guildbotics/bin/guildbotics"
    cli.parent.mkdir(parents=True)
    # Ctrl+C reaches the script and what it runs.
    cli.write_text(
        '#!/bin/sh\necho "$*" >> "$HF_ROOT/offered"\nkill -INT $PPID $$\nexit 7\n'
    )
    cli.chmod(0o755)
    # Whatever comes of the offer, the machine has joined.
    installer.run("join", "--hub", "hub")
    offered = installer.root / "offered"
    assert offered.read_text() == "environment login claude --local --offer\n"
    offered.unlink()
    installer.env["HF_JOIN"] = "pending"
    installer.run("join", "--hub", "hub", ok=False)
    assert not offered.exists()


def test_failed_download_shows_only_the_last_attempt(installer):
    installer.env["HF_DOWNLOAD"] = "failed"
    result = installer.run("join", "--hub", "hub", ok=False)
    assert result.stderr.strip().splitlines()[-1].startswith("curl: (22)")
    assert "curl: (7)" not in result.stderr


def test_status_reports_the_current_ssh_run(installer):
    installer.run("join", "--hub", "hub", "--port", "12345")
    error = installer.home / ".hub-forward/error"
    if installer.os_name == "Darwin":
        error = installer.home / ".guildbotics/hub-forward.log"
    # Earlier runs left a refusal and harmless warnings behind.
    error.write_text(
        "Permission denied (publickey).\n"
        "Could not chdir to home directory /var/empty: No such file or directory\n"
    )
    result = installer.run("status")
    assert "Forwarding is running." in result.stdout
    assert "Key refused" not in result.stderr
    assert "Hub unreachable" not in result.stderr
    # The forwarding ssh is refused now and waits to restart.
    if installer.os_name == "Darwin":
        # launchd appends; the wrapper replaces the earlier runs' records.
        subprocess.run(
            installer.definition()["ProgramArguments"],
            env=installer.env,
            timeout=20,
            check=False,
        )
    else:
        # systemd truncates the file each time it starts ssh.
        unit = installer.definition()["StandardError"]
        assert unit.replace("%%", "%").replace("$$", "$") == f"truncate:{error}"
        error.write_text("Permission denied (publickey).\n")
    assert error.read_text() == "Permission denied (publickey).\n"
    installer.env["HF_STATE"] = "not running"
    result = installer.run("status", ok=installer.os_name == "Darwin")
    assert "Forwarding is running." not in result.stdout
    assert "Key refused" in result.stderr
