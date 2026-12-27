"""Run PowerShell with ScheduledTask cmdlets replaced by doubles."""

from __future__ import annotations

import json
import os
import subprocess
from pathlib import Path

import pytest

SSH_FAILURE = 255
LISTENING_PORT = 12345
PROFILE = "profile space ' 東京"
LOCAL_APP_DATA = "local space 東京"
RESTART_SECONDS = 60
REPEAT_MINUTES = 1
ITERATIONS = 2
pytestmark = [
    pytest.mark.windows,
    pytest.mark.skipif(os.name != "nt", reason="Windows PowerShell 5.1"),
]
SCRIPT = Path(__file__).resolve().parents[2] / "scripts/hub-forward.ps1"
HARNESS = r"""
$ErrorActionPreference = 'Stop'
Import-Module Microsoft.PowerShell.Management, Microsoft.PowerShell.Utility
$PSModuleAutoLoadingPreference = 'None'
$global:HFexists = $false
$global:HFcalls = @()
function Get-ScheduledTask {
    param($TaskName, $TaskPath, $ErrorAction)
    if ($global:HFexists) {
        $action = [pscustomobject]@{ Arguments=$global:HFregistration.Action.Argument; Execute=$global:HFregistration.Action.Execute; Id=$global:HFregistration.Action.Id }
        [pscustomobject]@{ TaskName=$TaskName; State='Running'; Actions=@($action); Triggers=@($global:HFregistration.Trigger) }
    }
}
function New-HFProcess($id, $parent, $command, $created) {
    [pscustomobject]@{ ProcessId=$id; ParentProcessId=$parent; CommandLine=$command; CreationDate=$created }
}
# Each registration runs the task's console (101), its loop (102) and ssh
# (103), listed children first, beside another PowerShell with its ssh, and a
# process older than 103 still naming its long-gone parent by 103's ID (108).
function Reset-HFProcesses {
    $earlier = (Get-Date).AddMinutes(-1)
    $argument = $global:HFregistration.Action.Argument
    $loop = 'powershell.exe -NoProfile -NonInteractive ' + $argument.Substring($argument.IndexOf('-EncodedCommand'))
    $global:HFspawned = $false
    $global:HFprocesses = @(
        (New-HFProcess 103 102 'ssh.exe' $earlier),
        (New-HFProcess 102 101 $loop $earlier),
        (New-HFProcess 101 1 ('conhost.exe ' + $argument) $earlier),
        (New-HFProcess 104 1 $null $earlier),
        (New-HFProcess 105 104 'ssh.exe' $earlier),
        (New-HFProcess 108 103 'explorer.exe' $earlier.AddMinutes(-1)))
}
function Get-CimInstance {
    param($ClassName)
    $global:HFprocesses
    if (-not $global:HFspawned) {
        # The loop starts another ssh (106) right after the first listing; a
        # later process reuses the loop's ID as its parent (107).
        $global:HFspawned = $true
        $global:HFprocesses += New-HFProcess 106 102 'ssh.exe' (Get-Date).AddSeconds(-1)
        $global:HFprocesses += New-HFProcess 107 102 'reused' (Get-Date).AddMinutes(1)
    }
}
function Stop-Process {
    param($Id, [switch]$Force, $ErrorAction)
    $global:HFcalls += "kill $Id"
    $global:HFprocesses = @($global:HFprocesses | Where-Object ProcessId -ne $Id)
}
function Wait-Process { param($Id, $Timeout, $ErrorAction) $global:HFcalls += 'wait' }
function Stop-ScheduledTask {
    param($TaskName)
    $global:HFcalls += 'stop'
    # Ends the console it started (101), leaving the loop running.
    $global:HFprocesses = @($global:HFprocesses | Where-Object ProcessId -ne 101)
}
function Unregister-ScheduledTask {
    param($TaskName, [switch]$Confirm)
    $global:HFcalls += 'unregister'; $global:HFexists = $false
}
function New-ScheduledTaskAction {
    param($Execute, $Argument)
    [pscustomobject]$PSBoundParameters | Add-Member -PassThru Arguments $Argument | Add-Member -PassThru Id $null
}
function New-ScheduledTaskTrigger {
    param([switch]$AtLogOn, $User, [switch]$Once, $At, $RepetitionInterval)
    [pscustomobject]$PSBoundParameters | Add-Member -PassThru Delay $null | Add-Member -PassThru Repetition ([pscustomobject]@{Interval=$RepetitionInterval})
}
function New-ScheduledTaskPrincipal { param($UserId, $LogonType, $RunLevel) [pscustomobject]$PSBoundParameters }
function New-ScheduledTaskSettingsSet {
    param($ExecutionTimeLimit, $MultipleInstances, [switch]$AllowStartIfOnBatteries,
        [switch]$DontStopIfGoingOnBatteries, $RestartCount, $RestartInterval, [switch]$StartWhenAvailable)
    [pscustomobject]$PSBoundParameters
}
function Register-ScheduledTask {
    param($TaskName, $Action, $Trigger, $Principal, $Settings, [switch]$Force)
    $global:HFregistration = [pscustomobject]$PSBoundParameters
    $global:HFexists = $true; $global:HFcalls += 'register'
    Reset-HFProcesses
}
function Set-ScheduledTask {
    param($TaskName, $TaskPath, $Action, $Trigger)
    if ($TaskName -ne $global:HFregistration.TaskName) { throw 'wrong task' }
    $global:HFregistration.Action = $Action
    $Trigger.Repetition.Interval = "PT1M"
    $global:HFregistration.Trigger = $Trigger
    $global:HFcalls += 'refresh'
}
function Start-ScheduledTask { param($TaskName) $global:HFcalls += 'start' }
function Get-ScheduledTaskInfo { param($TaskName) $global:HFcalls += 'status'; [pscustomobject]@{LastTaskResult=0} }
function Get-NetTCPConnection {
    param($State, $ErrorAction)
    [pscustomobject]@{LocalAddress='127.0.0.1'; LocalPort=12345}
    [pscustomobject]@{LocalAddress='192.0.2.1'; LocalPort=23456}
}
function Get-Loop {
    $encoded = [regex]::Match($global:HFregistration.Action.Argument, '-EncodedCommand (\S+)$').Groups[1].Value
    [Text.Encoding]::Unicode.GetString([Convert]::FromBase64String($encoded))
}
function ssh-keygen.exe { throw 'Unexpected PATH lookup for ssh-keygen.exe' }
function New-HFKey {
    New-Item -ItemType File -Path $args[-1] | Out-Null
    $global:LASTEXITCODE = 0
}
function Invoke-WebRequest {
    param([switch]$UseBasicParsing, $Uri, $Headers, $OutFile, $MaximumRedirection, $TimeoutSec)
    if ($Headers['X-GuildBotics-Join'] -ne ('x' * 43)) { throw 'missing approval' }
    if (-not (Test-Path $env:HF_CLIENT)) {
        $source = @'
using System;
using System.IO;
public class Client {
    public static int Main(string[] args) {
        string root = Environment.GetEnvironmentVariable("GUILDBOTICS_HOME");
        if (args[0] == "leave") {
            File.AppendAllText(Path.Combine(root, "left.txt"),
                Environment.GetEnvironmentVariable("GUILDBOTICS_SERVER_PORT") + Environment.NewLine);
            return 0;
        }
        if (args[0] == "environment") {
            File.AppendAllText(Path.Combine(root, "offered.txt"), String.Join(" ", args));
            return 7;
        }
        if (args[0] != "enroll" || Console.ReadLine().Length != 43) return 1;
        string bin = Directory.CreateDirectory(Path.Combine(root, "bin")).FullName;
        File.Copy(Environment.GetEnvironmentVariable("HF_CLIENT"), Path.Combine(bin, "guildbotics.exe"), true);
        return 0;
    }
}
'@
        Add-Type -TypeDefinition $source -OutputAssembly $env:HF_CLIENT -OutputType ConsoleApplication
    }
    Copy-Item $env:HF_CLIENT $OutFile

}
function Get-Command {
    param($Name, $CommandType)
    $dir = Join-Path ([Environment]::SystemDirectory) 'OpenSSH'
    if ($Name -eq (Join-Path $dir 'ssh-keygen.exe')) {
        return [pscustomobject]@{Source='New-HFKey'}
    }
    # A bare lookup sees Git Bash first, then Windows OpenSSH.
    if ($Name -eq 'ssh.exe') { [pscustomobject]@{Source=$git} }
    elseif ($Name -ne (Join-Path $dir 'ssh.exe')) { throw $Name }
    [pscustomobject]@{Source=$env:HF_SSH}
}
function Start-Sleep {
    param($Milliseconds)
    $base = [Math]::Min(60000.0, 1000 * [Math]::Pow(2, $global:HFiterations))
    if ($Milliseconds -lt $base * 0.8 -or $Milliseconds -gt [Math]::Min(60000.0, $base * 1.2)) {
        throw "wrong restart interval: $Milliseconds"
    }
    $global:HFiterations++
    if ($global:HFiterations -eq 2) { throw 'end-loop' }
}
"""


def run_powershell(tmp_path, body, *, shell="powershell.exe"):
    harness = tmp_path / "harness.ps1"
    harness.write_text(HARNESS + body, encoding="utf-8-sig")
    stub = tmp_path / "ssh space ' 東京.ps1"
    stub.write_text(
        """if ($args.Count -gt 0 -and $args[-1] -like 'join *') {
    $hostsPath = ($args | Where-Object { $_ -like 'UserKnownHostsFile=*' }) -replace '^UserKnownHostsFile=', ''
    New-Item -ItemType File -Path $hostsPath.Trim([char[]]@(92,34)) | Out-Null
    'ABCD-EFGH'
    if ($env:HF_NO_GRANT) { exit 0 }
    'x' * 43
    exit 0
}
if ($args.Count -gt 0 -and $args[-1] -eq 'leave') { exit 255 }
"""
        "ConvertTo-Json -InputObject @($args) -Compress | "
        "Add-Content -LiteralPath $env:HF_LOG -Encoding UTF8\n"
        '1..8 | ForEach-Object { Write-Error "Permission denied $_" -ErrorAction Continue }\n'
        "exit 255\n",
        encoding="utf-8-sig",
    )
    result = subprocess.run(
        [
            shell,
            "-NoProfile",
            "-NonInteractive",
            "-ExecutionPolicy",
            "Bypass",
            "-File",
            str(harness),
        ],
        env={
            **os.environ,
            "LOCALAPPDATA": str(tmp_path / LOCAL_APP_DATA),
            "USERPROFILE": str(tmp_path / PROFILE),
            "HF_SCRIPT": str(SCRIPT),
            "HF_CLIENT": str(tmp_path / "client.exe"),
            "GUILDBOTICS_HOME": str(tmp_path / "managed"),
            "HF_SSH": str(stub),
            "HF_LOG": str(tmp_path / "ssh.jsonl"),
        },
        capture_output=True,
        timeout=30,
        check=False,
    )
    assert result.returncode == 0, result.stderr.decode(errors="replace")
    return json.loads((tmp_path / "result.json").read_text(encoding="utf-8-sig"))


def test_refresh_from_pwsh_keeps_windows_powershell(tmp_path):
    run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$global:HFregistration | ConvertTo-Json -Depth 10 | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    result = run_powershell(
        tmp_path,
        r"""
$global:HFexists = $true
$global:HFregistration = Get-Content (Join-Path $PSScriptRoot 'result.json') -Raw | ConvertFrom-Json
$global:HFregistration.Trigger.Delay = $null
& $env:HF_SCRIPT -Action refresh
@{calls=$global:HFcalls; args=$global:HFregistration.Action.Argument} |
    ConvertTo-Json | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
        shell="pwsh.exe",
    )
    assert result["calls"] == ["refresh"]
    shell = Path(result["args"].split('"')[1])
    system = Path(os.environ["SYSTEMROOT"]) / "System32"
    assert shell == system / r"WindowsPowerShell\v1.0\powershell.exe"
    assert shell.is_file()


def test_join_and_refresh_with_two_ssh_clients(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
$git = Join-Path $PSScriptRoot 'Git Bash\ssh.exe'
New-Item -ItemType File -Path $git -Force | Out-Null
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$joined = Get-Loop
# Keep the trigger and connection intact so only the broken path causes an update.
$global:HFregistration.Trigger.Repetition.Interval = 'PT1M'
$broken = $joined.Replace($env:HF_SSH.Replace("'", "''"), "$git $env:HF_SSH".Replace("'", "''"))
$action = $global:HFregistration.Action
$action.Argument = $action.Argument -replace '\S+$', [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($broken))
$global:HFcalls = @()
& $env:HF_SCRIPT -Action refresh
& $env:HF_SCRIPT -Action refresh
$global:HFiterations = 0
try { . ([scriptblock]::Create((Get-Loop))) } catch { if ($_.Exception.Message -ne 'end-loop') { throw } }
@{calls=$global:HFcalls; restored=((Get-Loop) -ceq $joined)} | ConvertTo-Json |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert result == {"calls": ["refresh"], "restored": True}
    # The join offers the Claude Code login and stands though that failed.
    assert (
        tmp_path / "managed" / "offered.txt"
    ).read_text() == "environment login claude --local --offer"
    assert (
        len((tmp_path / "ssh.jsonl").read_text(encoding="utf-8-sig").splitlines())
        == ITERATIONS
    )


def test_leave_without_windows_openssh_removes_local_installation(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
function Get-Command { throw 'OpenSSH unavailable' }
& $env:HF_SCRIPT -Action leave
@{registered=$global:HFexists} | ConvertTo-Json |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert not result["registered"]
    assert not (tmp_path / PROFILE / ".hub-forward" / "identity").exists()
    assert (tmp_path / "managed" / "left.txt").read_text().splitlines() == ["12345"]


def test_refresh_only_replaces_an_existing_definition(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action refresh
if ($global:HFcalls) { throw 'unexpected role' }
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$expected = Get-Loop
$old = $expected.Replace('$delay = 1000', '$delay = 15000')
$global:HFregistration.Action.Argument = '-EncodedCommand ' + [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($old))
Reset-HFProcesses
$originalProfile = $env:USERPROFILE
$env:USERPROFILE = Join-Path $originalProfile 'unrelated'
New-Item -ItemType Directory (Join-Path $env:USERPROFILE '.hub-forward') -Force | Out-Null
Copy-Item (Join-Path $originalProfile '.hub-forward/connection.json') (Join-Path $env:USERPROFILE '.hub-forward')
try { & $env:HF_SCRIPT -Action refresh; throw 'accepted a different profile' }
catch [IO.InvalidDataException] { }
$env:USERPROFILE = $originalProfile
$global:HFregistration.Trigger.Delay = $null
$global:HFcalls = @()
& $env:HF_SCRIPT -Action refresh
& $env:HF_SCRIPT -Action refresh
$updated = @{calls=$global:HFcalls; same=((Get-Loop) -ceq $expected); trigger=$global:HFregistration.Trigger}
& $env:HF_SCRIPT -Action leave
if ($global:HFcalls -notcontains 'kill 103') { throw 'orphaned SSH' }
$updated |
    ConvertTo-Json -Depth 10 | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert result["calls"] == ["refresh"]
    assert result["same"]
    assert result["trigger"]["Delay"] == "PT10S"
    assert not (tmp_path / "ssh.jsonl").exists()


def test_install_update_status_remove_and_retry(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$initial = $global:HFregistration
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
if ($initial.Action.Argument -ne $global:HFregistration.Action.Argument) { throw 'not idempotent' }
$global:HFiterations = 0
try { . ([scriptblock]::Create((Get-Loop))) } catch { if ($_.Exception.Message -ne 'end-loop') { throw } }
$status = & $env:HF_SCRIPT -Action status
$statusText = $status | Out-String -Width 200
& $env:HF_SCRIPT -Action leave
& $env:HF_SCRIPT -Action join -Hub 'other-hub' -Port 34567 | Out-Null
$updated = Get-Loop
$freshStatus = & $env:HF_SCRIPT -Action status
& $env:HF_SCRIPT -Action leave
& $env:HF_SCRIPT -Action leave
@{initial=$initial; updated=$updated; calls=$global:HFcalls; status=$status; statusText=$statusText; freshStatus=$freshStatus} |
    ConvertTo-Json -Depth 10 | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    initial = result["initial"]
    managed = tmp_path / "managed"
    assert (managed / "left.txt").read_text().splitlines() == ["12345", "34567"]
    assert not (managed / "bin" / "guildbotics.exe").exists()
    assert initial["TaskName"].startswith("hub-forward-S-1-")
    # A headless console: -WindowStyle Hidden still shows one as it starts.
    assert initial["Action"]["Execute"].lower().endswith("\\system32\\conhost.exe")
    argument = initial["Action"]["Argument"]
    assert argument.startswith('--headless "')
    assert 'powershell.exe" -NoProfile -NonInteractive -EncodedCommand ' in argument
    assert "-File" not in argument
    assert initial["Trigger"]["Delay"] == "PT10S"
    assert initial["Trigger"]["AtLogOn"]["IsPresent"]
    # A console that exits at sign-in leaves the task "completed", which
    # RestartCount never retries; the repeat starts it again (IgnoreNew).
    assert (
        initial["Trigger"]["Repetition"]["Interval"]["TotalMinutes"] == REPEAT_MINUTES
    )
    assert initial["Principal"]["LogonType"] == "Interactive"
    assert initial["Principal"]["RunLevel"] == "Limited"
    assert initial["Settings"]["ExecutionTimeLimit"]["Ticks"] == 0
    assert initial["Settings"]["MultipleInstances"] == "IgnoreNew"
    assert initial["Settings"]["RestartInterval"]["TotalSeconds"] == RESTART_SECONDS
    # Replacing and removing end what the task left, found by its loop even
    # after its console ended, a generation at a time, each gone before its
    # children are listed: the ssh started after the first listing ends too,
    # while processes naming a reused ID and the other PowerShell's do not.
    # Once removed, there is nothing left to stop.
    kills = ["kill 102", "wait", "kill 103", "kill 106", "wait"]
    replace = ["stop", "unregister", *kills, "register", "start"]
    assert result["calls"] == [
        "register",
        "start",
        *replace,
        "status",
        *replace,
        "status",
        "stop",
        "unregister",
        *kills,
    ]
    # Packaged apps may hide files in AppData from the scheduled task.
    app_data = tmp_path / LOCAL_APP_DATA
    assert not app_data.exists() or not any(app_data.iterdir())
    status = result["status"]
    assert status["State"] == "Running"
    assert status["Ports"].splitlines() == [
        "12345: Listening=True",
    ]
    assert status["LastSshExitCode"] == SSH_FAILURE
    assert status["LastSshEndedAt"]
    assert status["LastSshStderr"].splitlines() == [
        f"Permission denied {i}" for i in range(4, 9)
    ]
    assert "Permission denied 8" in result["statusText"]
    assert "Key refused" in result["statusText"]
    assert status["DiagnosticPath"].endswith("last-exit.json")
    assert result["freshStatus"]["LastSshEndedAt"] is None
    assert "No SSH exit recorded yet" in result["freshStatus"]["DiagnosticStatus"]
    assert result["freshStatus"]["Ports"] == "34567: Listening=False"
    assert "23456" not in result["updated"]
    assert "34567" in result["updated"]
    lines = (tmp_path / "ssh.jsonl").read_text(encoding="utf-8-sig").splitlines()
    assert (
        len(lines) == ITERATIONS
    )  # A failed ssh restarts too, without relying on Task Scheduler.
    first, second = map(json.loads, lines)
    assert first == second
    assert first[-4:] == ["-L", "127.0.0.1:12345:127.0.0.1:12345", "--", "gbf12345@hub"]
    for option in (
        "-N",
        "-T",
        "IdentityAgent=none",
        "IdentitiesOnly=yes",
        "StrictHostKeyChecking=yes",
        "ExitOnForwardFailure=yes",
    ):
        assert option in first
    assert not (tmp_path / PROFILE / ".hub-forward" / "identity").exists()


@pytest.mark.parametrize("ports", [[12345], [12345, 23456, 12345]])
def test_status_reads_existing_task_without_state_files(tmp_path, ports):
    (tmp_path / PROFILE).mkdir()
    forwards = ", ".join(f"'-L', '127.0.0.1:{p}:127.0.0.1:{p}'" for p in ports)
    result = run_powershell(
        tmp_path,
        r"""
# Model an already registered task without invoking this version's install.
$source = @'
$ErrorActionPreference = 'Stop'
$sshArgs = @('-N', FORWARDS, '--', 'hub')
throw 'status must not execute the task source'
while ($true) { & 'ssh.exe' @sshArgs; Start-Sleep -Seconds 15 }
'@
$encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($source))
$global:HFregistration = [pscustomobject]@{
    Action=[pscustomobject]@{Argument="--headless powershell.exe -NoProfile -NonInteractive -EncodedCommand $encoded"}
}
$global:HFexists = $true
$status = & $env:HF_SCRIPT -Action status
@{status=$status; calls=$global:HFcalls} |
    ConvertTo-Json -Depth 10 | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""".replace("FORWARDS", forwards),
    )
    assert result["status"]["State"] == "Running"
    assert result["status"]["Ports"].splitlines() == [
        f"{p}: Listening={p == LISTENING_PORT}" for p in dict.fromkeys(ports)
    ]
    assert "No SSH exit recorded yet" in result["status"]["DiagnosticStatus"]
    assert "installed again" in result["status"]["DiagnosticStatus"]
    assert result["status"]["LastSshEndedAt"] is None
    assert not (tmp_path / PROFILE / ".hub-forward").exists()
    assert result["calls"] == ["status"]


def test_status_with_task_without_embedded_ports(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
$global:HFregistration = [pscustomobject]@{
    Action=[pscustomobject]@{Argument='-NoProfile -File "missing runner.ps1"'}
}
$global:HFexists = $true
$status = & $env:HF_SCRIPT -Action status
$status | ConvertTo-Json -Depth 10 |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert result["State"] == "Running"
    assert "Unknown ports" in result["Ports"]
    assert "Install the task again" in result["Ports"]
    assert "No SSH exit recorded yet" in result["DiagnosticStatus"]
    assert not (tmp_path / PROFILE / ".hub-forward").exists()


def test_native_stderr_is_retained_without_stopping_retries(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
$native = Join-Path $PSScriptRoot 'ssh native.cmd'
@('@echo off', 'for /L %%i in (1,1,8) do echo Permission denied %%i 1>&2', 'exit /b 255') |
    Set-Content -LiteralPath $native -Encoding ASCII
$stub = $env:HF_SSH
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$loopText = (Get-Loop).Replace($stub.Replace("'", "''"), $native.Replace("'", "''"))
$global:HFiterations = 0
try { . ([scriptblock]::Create($loopText)) } catch { if ($_.Exception.Message -ne 'end-loop') { throw } }
$status = & $env:HF_SCRIPT -Action status
@{status=$status; iterations=$global:HFiterations} | ConvertTo-Json -Depth 10 |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert result["iterations"] == ITERATIONS
    exit_record = result["status"]
    assert exit_record["LastSshExitCode"] == SSH_FAILURE
    assert exit_record["LastSshEndedAt"]
    assert [line.strip() for line in exit_record["LastSshStderr"].splitlines()] == [
        f"Permission denied {i}" for i in range(4, 9)
    ]


@pytest.mark.parametrize(
    "args",
    [[], ["-N"], ["-N", "a space", "'東京\\", "$literal%"]],
)
def test_ssh_double_records_an_argument_array(tmp_path, args):
    # Exercise the recorder independently of the generated retry loop. Neither
    # an empty nor a single-element argument vector may collapse to a scalar.
    literals = ", ".join("'" + arg.replace("'", "''") + "'" for arg in args)
    run_powershell(
        tmp_path,
        f"""
$values = @({literals})
& $env:HF_SSH @values
@{{}} | ConvertTo-Json | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    lines = (tmp_path / "ssh.jsonl").read_text(encoding="utf-8-sig").splitlines()
    assert len(lines) == 1
    assert json.loads(lines[0]) == args


@pytest.mark.parametrize(
    "options",
    [
        "-Hub '-oProxyCommand=bad' -Port 1",
        "-Hub 'hub;bad' -Port 1",
        "-Hub hub -Port 0",
        "-Hub hub -Port 65536",
        "-Hub hub",
        "-Port 1",
    ],
)
def test_invalid_input_preserves_task(tmp_path, options):
    result = run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$global:HFcalls = @()
$failed = $false
try { & $env:HF_SCRIPT -Action join OPTIONS | Out-Null } catch { $failed = $true }
@{failed=$failed; calls=@($global:HFcalls)} | ConvertTo-Json |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""".replace("OPTIONS", options),
    )
    assert result == {"failed": True, "calls": []}


def test_join_without_grant_stops_before_registration(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
$env:HF_NO_GRANT = '1'
try { & $env:HF_SCRIPT -Action join -Hub studio } catch { $message = $_.Exception.Message }
@{message=$message; registered=$global:HFexists} | ConvertTo-Json |
    Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert "Approval expired or refused" in result["message"]
    assert not result["registered"]


def test_retry_bounds_reset_and_failed_spawn(tmp_path):
    result = run_powershell(
        tmp_path,
        r"""
& $env:HF_SCRIPT -Action join -Hub hub -Port 12345 | Out-Null
$global:waits = @()
function Get-Random {
    param($Minimum, $Maximum)
    if ($global:waits.Count -eq 7) { return $Minimum }
    return $Maximum - 1
}
function Start-Sleep {
    param($Milliseconds)
    $global:waits += $Milliseconds
    if ($global:waits.Count -eq 10) { throw 'end-loop' }
}
# Trigger spawn failures without sleeping or touching a real SSH process.
Remove-Item -LiteralPath $env:HF_SSH
$source = (Get-Loop).Replace('[Diagnostics.Stopwatch]::StartNew()',
    '([pscustomobject]@{Elapsed=[TimeSpan]::FromSeconds(60 * [int]($global:waits.Count -eq 8))} | Add-Member -PassThru ScriptMethod Stop {})')
try { . ([scriptblock]::Create($source)) } catch { if ($_.Exception.Message -ne 'end-loop') { throw } }
$global:waits | ConvertTo-Json | Set-Content -Encoding UTF8 (Join-Path $PSScriptRoot 'result.json')
""",
    )
    assert result == [1200, 2400, 4800, 9600, 19200, 38400, 60000, 48000, 1200, 2400]
