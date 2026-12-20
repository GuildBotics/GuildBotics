# Windows PowerShell 5.1. Values are supplied by the managed installer.
param($supervisor, $root, $port, $mode)
$ErrorActionPreference = 'Stop'
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$prefix = 'guildbotics-runner-' + $sid + '-'
function Get-PreviousActionId($encoded) {
    $hash = [Security.Cryptography.SHA256]::Create()
    try { 'previous-' + [BitConverter]::ToString($hash.ComputeHash([Text.Encoding]::ASCII.GetBytes($encoded))) }
    finally { $hash.Dispose() }
}
function New-RunnerAction($number) {
    New-ScheduledTaskAction -Execute $supervisor -Argument ($number.ToString() + ' "' + $root + '"')
}
# Register disabled with an explicit descriptor in the same scheduler call.
# A later ACL change alone would leave the old owner a window to edit the task.
function Register-ProtectedRunner {
    $service = New-Object -ComObject 'Schedule.Service'
    $service.Connect()
    $folder = $service.GetFolder('\')
    $definition = $service.NewTask(0)
    $definition.Principal.UserId = $sid
    $definition.Principal.LogonType = 3 # Interactive token
    $definition.Principal.RunLevel = 1 # Highest
    $action = $definition.Actions.Create(0) # Exec
    $action.Path = $supervisor
    $action.Arguments = $port.ToString() + ' "' + $root + '"'
    $logon = $definition.Triggers.Create(9) # Logon
    $logon.UserId = $sid
    $logon.Delay = 'PT10S'
    $logon.Repetition.Interval = 'PT1M'
    $settings = $definition.Settings
    $settings.Enabled = $false
    $settings.ExecutionTimeLimit = 'PT0S'
    $settings.RestartInterval = 'PT1M'
    $settings.RestartCount = 999
    $settings.MultipleInstances = 2 # IgnoreNew
    $settings.DisallowStartIfOnBatteries = $false
    $settings.StopIfGoingOnBatteries = $false
    $settings.StartWhenAvailable = $true

    $sddl = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;$sid)"
    # Lock the disabled legacy task before updating it. An update can retain
    # the previous descriptor. Never let an update turn into a create or vice versa.
    $operation = 2 # Create
    if ($existing) {
        $old = $folder.GetTask($name)
        if ($old.Enabled) { throw [InvalidOperationException]::new() }
        $old.SetSecurityDescriptor($sddl, 16) # Do not add a principal ACE.
        if ($old.GetSecurityDescriptor(5) -cne $sddl) { throw [UnauthorizedAccessException]::new() }
        $operation = 4 # Update
    }
    $flags = $operation -bor 8 -bor 16 # Disable, do not add a principal ACE.
    $folder.RegisterTaskDefinition($name, $definition, $flags, $sid, $null, 3, $sddl) | Out-Null
    $task = $folder.GetTask($name)
    if ($task.Enabled) {
        $task.Enabled = $false
        throw [InvalidOperationException]::new()
    }
    if ($task.GetSecurityDescriptor(5) -cne $sddl) { # Owner and DACL
        throw [UnauthorizedAccessException]::new()
    }
    return $task
}
$protected = $mode -in @('protected', 'preflight')
if (-not $protected) {
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $sid
    $trigger.Delay = 'PT10S'
    $trigger.Repetition = (New-ScheduledTaskTrigger -Once -At (Get-Date) -RepetitionInterval (New-TimeSpan -Minutes 1)).Repetition
}
if ($mode -eq 'refresh') {
    # Keep the active instance, disabled state and principal. Never create a
    # role or point another installation's task at this copy of the client.
    foreach ($task in (Get-ScheduledTask -TaskPath '\' -TaskName ($prefix + '*'))) {
        $number = $task.TaskName.Substring($prefix.Length)
        if ($number -notmatch '^[1-9][0-9]{0,4}$' -or [int]$number -gt 65535) { continue }
        if ($task.Actions.Count -ne 1 -or $task.Principal.RunLevel -eq 'Highest') { continue }
        $old = $task.Actions[0]
        $action = New-RunnerAction $number
        if ($old.Arguments -match '-EncodedCommand ([A-Za-z0-9+/=]+)$') {
            $source = [Text.Encoding]::Unicode.GetString([Convert]::FromBase64String($Matches[1]))
            $expected = "`$env:GUILDBOTICS_SERVER_PORT='$number'; `$env:GUILDBOTICS_HOME='" + $root.Replace("'", "''") + "';"
            if (-not $source.StartsWith($expected, [StringComparison]::OrdinalIgnoreCase)) { continue }
            # A running legacy loop survives the in-place change. Retain only
            # its fingerprint so a subsequent leave can still drain its tree.
            $action.Id = Get-PreviousActionId $Matches[1]
        } else {
            if ($old.Execute -ne $supervisor -or $old.Arguments -ne $action.Arguments) { continue }
            if ($task.Triggers[0].Delay -eq 'PT10S' -and $task.Triggers[0].Repetition.Interval -eq 'PT1M') { continue }
            $action.Id = $old.Id
        }
        Set-ScheduledTask -TaskPath '\' -TaskName $task.TaskName -Action $action -Trigger $trigger | Out-Null
    }
    return
}
$name = $prefix + $port
# Keep process handles until the whole tree is drained: Windows cannot reuse
# their IDs while a handle is open, even after the process has exited.
$handles = @{}
$retry = Join-Path $env:LOCALAPPDATA ($name + '.pending')
function Get-RunnerProcess($process) {
    $key = "$($process.ProcessId):$($process.CreationDate.Ticks)"
    if ($handles.ContainsKey($key)) { return $handles[$key] }
    $target = Get-Process -Id $process.ProcessId -ErrorAction SilentlyContinue
    if (-not $target) { return }
    try {
        $handle = $target.Handle
        if (-not $handle -or $handle -eq [IntPtr]::Zero) { throw [UnauthorizedAccessException]::new() }
        $live = Get-CimInstance Win32_Process -Filter "ProcessId = $($process.ProcessId)"
        if ($live -and $live.CreationDate -eq $process.CreationDate -and
            (Invoke-CimMethod -InputObject $live -MethodName GetOwnerSid).Sid -eq $sid) {
            $handles[$key] = $target
            return $target
        }
    }
    catch { if (-not $target.HasExited) { throw } }
    finally { if (-not $handles.ContainsKey($key)) { $target.Dispose() } }
}
try {
if ($protected) {
    # A failed query must not be mistaken for first-time installation.
    $existing = Get-ScheduledTask -TaskPath '\' | Where-Object TaskName -eq $name
    # Never drain user-controlled PIDs or adopt the old task's arguments with elevation.
    if ($existing -and ($existing.State -ne 'Disabled' -or $existing.Actions.Count -ne 1 -or
        [IO.Path]::GetFileName($existing.Actions[0].Execute) -ne 'guildbotics-runner.exe')) {
        throw [InvalidOperationException]::new()
    }
    # Disabling a trigger does not terminate an already running instance.
    $pattern = '^("[^"]+"|\S+)\s+' + $port + '\s+'
    foreach ($process in (Get-CimInstance Win32_Process -Filter "Name = 'guildbotics-runner.exe'")) {
        if (($process.ExecutablePath -eq $supervisor -or ($existing -and $process.ExecutablePath -eq $existing.Actions[0].Execute)) -and
            $process.CommandLine -match $pattern) {
            throw [InvalidOperationException]::new()
        }
    }
    if ($mode -eq 'preflight') { return }
} else {
    $existing = Get-ScheduledTask -TaskPath '\' -TaskName $name -ErrorAction SilentlyContinue
}
$saved = @()
if (-not $protected -and (Test-Path -LiteralPath $retry)) { $saved = [IO.File]::ReadAllLines($retry) }
if (-not $protected -and ($existing -or $saved)) {
    if ($existing -and $mode -eq 'remove') { Disable-ScheduledTask -TaskName $name | Out-Null }
    $generation = @()
    $previous = if ($existing) {
        if ($existing.Actions[0].Arguments -match '-EncodedCommand ([A-Za-z0-9+/=]+)$') {
            Get-PreviousActionId $Matches[1]
        } else { $existing.Actions[0].Id }
    }
    if ($saved -or $previous -like 'previous-*') {
        # Snapshot before stopping: older tasks directly started PowerShell,
        # whose runner child loses its identifiable parent when the task stops.
        $observed = @(Get-CimInstance Win32_Process)
        $generation = @($observed | Where-Object {
            if ($saved -contains "$($_.ProcessId):$($_.CreationDate.Ticks)") {
                return (Invoke-CimMethod -InputObject $_ -MethodName GetOwnerSid).Sid -eq $sid
            }
            $previous -and $_.CommandLine -and $_.CommandLine -match '-EncodedCommand ([A-Za-z0-9+/=]+)$' -and
            (Get-PreviousActionId $Matches[1]) -eq $previous -and
                (Invoke-CimMethod -InputObject $_ -MethodName GetOwnerSid -ErrorAction SilentlyContinue).Sid -eq $sid
        })
    }
    $snapshot = Get-Date
    $initial = $observed
    # Open handles for the observed tree before task shutdown can erase its
    # intermediate processes. Descendants discovered later keep theirs too.
    $pending = $generation
    while ($pending) {
        foreach ($process in $pending) { $null = Get-RunnerProcess $process }
        $pending = @($initial | Where-Object {
            $child = $_
            if ($child.CreationDate -ge $snapshot) { return $false }
            $pending | Where-Object {
                $_.ProcessId -eq $child.ParentProcessId -and $_.CreationDate -le $child.CreationDate
            }
        })
    }
    # Save identities before losing the encoded parent. Append so a failed
    # retry cannot erase a previous snapshot. Only live matches are reused.
    if ($handles.Count) { [IO.File]::AppendAllLines($retry, [string[]]$handles.Keys) }
    if ($existing) { Stop-ScheduledTask -TaskName $name }
    $failure = $null
    while ($generation) {
        foreach ($process in $generation) {
            $target = $null
            try {
                $target = Get-RunnerProcess $process
                if ($target -and -not $target.HasExited) {
                    $target.Kill()
                    if (-not $target.WaitForExit(10000)) { throw [TimeoutException]::new() }
                }
            }
            catch {
                # Still scan for late children of siblings already stopped.
                if (-not $target -or -not $target.HasExited) { $failure = $_ }
            }
        }
        $ended = Get-Date
        $observed = @($observed + @(Get-CimInstance Win32_Process) | Sort-Object ProcessId, CreationDate -Unique)
        # Finish one generation before listing children, including children
        # started after the first snapshot. Retain intermediate nodes that
        # exited before the next snapshot. Creation times exclude reused IDs.
        $generation = @($observed | Where-Object {
            $child = $_
            # The newest observed holder of a parent ID at the child's birth
            # owns that child. An earlier holder must never inherit its tree.
            $parent = $observed | Where-Object {
                $_.ProcessId -eq $child.ParentProcessId -and $_.CreationDate -le $child.CreationDate
            } | Sort-Object CreationDate -Descending | Select-Object -First 1
            # Without a held parent, only the original snapshot proves this
            # lineage. Do not guess about children born after it disappeared.
            $known = $handles.ContainsKey("$($parent.ProcessId):$($parent.CreationDate.Ticks)") -or
                ($initial | Where-Object { $_.ProcessId -eq $child.ProcessId -and $_.CreationDate -eq $child.CreationDate })
            $parent -and $known -and $child.CreationDate -lt $ended -and
                ($generation | Where-Object {
                    $_.ProcessId -eq $parent.ProcessId -and $_.CreationDate -eq $parent.CreationDate
                })
        })
        $late = @($generation | ForEach-Object {
            $key = "$($_.ProcessId):$($_.CreationDate.Ticks)"
            if (-not $handles.ContainsKey($key)) { $key }
        })
        if ($late) { [IO.File]::AppendAllLines($retry, [string[]]$late) }
    }
    if ($failure) { throw $failure }
    if (Test-Path -LiteralPath $retry) { Remove-Item -LiteralPath $retry }
}
} finally { foreach ($target in $handles.Values) { $target.Dispose() } }
if ($mode -eq 'remove') {
    if ($existing) { Unregister-ScheduledTask -TaskName $name -Confirm:$false }
    return
}
if ($protected) {
    $task = Register-ProtectedRunner
} else {
    $action = New-RunnerAction $port
    $principal = New-ScheduledTaskPrincipal -UserId $sid -LogonType Interactive -RunLevel Limited
    $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable
    Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
}
$stop = Join-Path $root ('runner\stopped-' + $port)
if (Test-Path -LiteralPath $stop) { Remove-Item -LiteralPath $stop }
try {
    if ($protected) { $task.Enabled = $true }
    Start-ScheduledTask -TaskName $name
} catch {
    if ($protected) { $task.Enabled = $false }
    throw
}
