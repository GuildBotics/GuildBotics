# Windows PowerShell 5.1. hub-server.sh owns the operation lock and rollback.
param($operation, $root, $role, $checkout)
$ErrorActionPreference = 'Stop'
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value

if ($operation -eq 'preflight') {
    # Test the API used by the runtime without requiring an elevated shell.
    Add-Type -TypeDefinition @'
using System.Runtime.InteropServices;
public static class Hypervisor {
    [DllImport("WinHvPlatform.dll")]
    public static extern int WHvGetCapability(uint code, out int present, uint size, out uint written);
}
'@
    $present = 0
    $written = 0
    if ([Hypervisor]::WHvGetCapability(0, [ref]$present, 4, [ref]$written) -ne 0 -or !$present) {
        exit 1
    }
    exit 0
}

if ($operation -eq 'secure') {
    # Create with a protected DACL from the outset. Refuse a pre-existing
    # untrusted tree rather than blessing files someone else could have put in it.
    $acl = New-Object System.Security.AccessControl.DirectorySecurity
    $acl.SetSecurityDescriptorSddlForm("D:P(A;OICI;FA;;;$sid)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
    $dir = [IO.Directory]::CreateDirectory($root, $acl)
    if ($dir.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "Unexpected link: $root" }
    $actual = $dir.GetAccessControl()
    $owner = $actual.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @($sid, 'S-1-5-32-544', 'S-1-5-18') -or
        $actual.GetSecurityDescriptorSddlForm('Access') -ne $acl.GetSecurityDescriptorSddlForm('Access')) {
        throw "Expected a private Hub directory: $root"
    }
    exit 0
}

if ($operation -eq 'released') {
    try {
        [IO.File]::Open($root, 'Open', 'Read', 'None').Dispose()
    } catch [IO.IOException] { exit 1 }
    exit 0
}

if ($operation -eq 'switch') {
    # File.Move can rename an image still mapped by the update task.
    $current = Join-Path $root 'builds\current.exe'
    $previous = "$current.old-$([guid]::NewGuid())"
    if ([IO.File]::Exists($current)) { [IO.File]::Move($current, $previous) }
    try { [IO.File]::Move((Join-Path $root 'operation\current.exe'), $current) }
    catch {
        if ([IO.File]::Exists($previous)) { [IO.File]::Move($previous, $current) }
        throw
    }
    exit 0
}

$name = "GuildBotics-$sid-$role-$(Split-Path -Leaf $root)"
$exe = Join-Path $root "$role-task.exe"
function Get-HubTask {
    Get-ScheduledTask | Where-Object { $_.TaskPath -eq '\' -and $_.TaskName -eq $name }
}
$task = Get-HubTask
if ($task -and ($task.Actions.Count -ne 1 -or $task.Actions[0].Execute -ne $exe)) {
    throw "Unexpected action for $name"
}
switch ($operation) {
    'status' {
        if (!$task) { exit 1 }
        $task | Format-List TaskName, State, @{Name='Command';Expression={$_.Actions[0].Arguments}}
        $task | Get-ScheduledTaskInfo | Format-List LastRunTime, LastTaskResult
    }
    'running' { if ($task.State -ne 'Running') { exit 1 } }
    'start' {
        $principal = New-ScheduledTaskPrincipal -UserId $sid -LogonType Interactive -RunLevel Limited
        $trigger = New-ScheduledTaskTrigger -AtLogOn -User $sid
        $action = New-ScheduledTaskAction -Execute $exe -Argument ($role + ' "' + $checkout + '"')
        # The supervisor handles worker exits. Only restart a crashed supervisor.
        $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
            -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)
        Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force | Out-Null
        Start-ScheduledTask -TaskName $name
    }
    { $_ -in 'stop','remove' } {
        if (!$task) { exit 0 }
        # Prevent another logon from starting the Hub in the middle of an exchange.
        $task | Disable-ScheduledTask | Out-Null
        $task | Stop-ScheduledTask
        $deadline = (Get-Date).AddSeconds(30)
        while ((Get-HubTask).State -eq 'Running') {
            if ((Get-Date) -gt $deadline) { throw "Task did not stop: $name" }
            Start-Sleep -Milliseconds 100
        }
        if ($operation -eq 'remove') { $task | Unregister-ScheduledTask -Confirm:$false }
    }
    default { exit 2 }
}
