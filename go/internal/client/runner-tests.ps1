# Execute the real installer and migration without registering tasks.
$ErrorActionPreference = 'Stop'
Import-Module Microsoft.PowerShell.Management, Microsoft.PowerShell.Utility
$PSModuleAutoLoadingPreference = 'None'
$env:LOCALAPPDATA = Split-Path -Parent $env:RUNNER_TEST_INSTALLER
$global:sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$global:registered = $null
$global:killed = @()
$global:processes = @()
$global:spawned = $false
$global:stops = 0
function Assert($condition) { if (-not $condition) { throw $MyInvocation.Line } }
function New-TestProcess($id, $parent, $command, $created, $owner) {
    [pscustomobject]@{ ProcessId=$id; ParentProcessId=$parent; CommandLine=$command; CreationDate=$created; Owner=$owner }
}
function Get-ScheduledTask {
    param($TaskName, $TaskPath, $ErrorAction)
    $global:existing
}
function Get-CimInstance {
    param($ClassName, $Filter)
    if ($Filter -eq "Name = 'guildbotics-runner.exe'") { return $global:processes }
    if ($Filter) {
        $id = [int]($Filter -replace 'ProcessId = ', '')
        $global:processes | Where-Object ProcessId -eq $id
    } else {
        $global:processes
        if (-not $global:spawned -and $global:processes) {
            # A child starts just after the snapshot, before the supervisor stops.
            $global:spawned = $true
            $global:processes += New-TestProcess 14 12 'new job' (Get-Date).AddSeconds(-1) $global:sid
        }
    }
}
function Invoke-CimMethod {
    param($InputObject, $MethodName, $ErrorAction)
    Assert ($MethodName -eq 'GetOwnerSid')
    Assert (@($global:processes | Where-Object {
        $_.ProcessId -eq $InputObject.ProcessId -and $_.CreationDate -eq $InputObject.CreationDate
    }).Count -eq 1)
    [pscustomobject]@{ Sid=$InputObject.Owner }
}
function Unregister-ScheduledTask {
    param($TaskName, [switch]$Confirm)
    Assert ($TaskName -eq $registration.TaskName -and -not $Confirm)
    $global:existing = $null
    Assert ($global:killed -contains 12)
}
function Disable-ScheduledTask { param($TaskName) $global:disabled=$TaskName }
function Stop-ScheduledTask {
    param($TaskName)
    Assert ($TaskName -eq $registration.TaskName)
    $global:stops++
    # A directly started legacy PowerShell disappears here. Its runner survives.
    $global:processes = @($global:processes | Where-Object { $_.ProcessId -ne 10 -and (-not $global:vanish -or $_.ProcessId -ne 12) })
    if ($global:reuse) {
        $global:processes = @($global:processes | Where-Object ProcessId -ne 12)
        $global:processes += New-TestProcess 12 1 'reused runner PID' (Get-Date).AddMilliseconds(-500) $global:sid
        $global:processes += New-TestProcess 99 12 'unrelated child of reused PID' (Get-Date).AddMilliseconds(-100) $global:sid
    }
}
function Get-Process {
    param($Id, $ErrorAction)
    if (@($global:processes | Where-Object ProcessId -eq $Id).Count -eq 0) { return }
    if ($global:unseen -and $Id -eq 12) {
        # The observed parent is gone before a handle can be opened. A new
        # holder of its PID creates a child and exits between snapshots.
        $global:processes = @($global:processes | Where-Object ProcessId -ne 12)
        $global:processes += New-TestProcess 99 12 'unobserved reused parent child' (Get-Date).AddMilliseconds(-100) $global:sid
        return
    }
    $created = ($global:processes | Where-Object ProcessId -eq $Id).CreationDate
    $handle = if ($global:denied -and $Id -eq 12) { 0 } else { 47 }
    $target = [pscustomobject]@{ Id=[int]$Id; Handle=[IntPtr]$handle; Created=$created }
    $target | Add-Member -MemberType ScriptProperty -Name HasExited -Value {
        @($global:processes | Where-Object { $_.ProcessId -eq $this.Id -and $_.CreationDate -eq $this.Created }).Count -eq 0
    }
    $target | Add-Member -MemberType ScriptMethod -Name Kill -Value {
        if ($global:killDenied -and $this.Id -in @(12, 15, 16)) { throw 'kill denied' }
        $global:processes = @($global:processes | Where-Object ProcessId -ne $this.Id)
        if ($global:race -and $this.Id -eq 12) { throw 'exited naturally before kill' }
        $global:killed += $this.Id
    }
    $target | Add-Member -MemberType ScriptMethod -Name WaitForExit -Value { param($timeout) $true }
    $target | Add-Member -MemberType ScriptMethod -Name Dispose -Value { }
    $target
}
function New-ScheduledTaskAction { param($Execute, $Argument) [pscustomobject]$PSBoundParameters | Add-Member -PassThru Arguments $Argument | Add-Member -PassThru Id $null }
function New-ScheduledTaskTrigger {
    param([switch]$AtLogOn, $User, [switch]$Once, $At, $RepetitionInterval)
    [pscustomobject]$PSBoundParameters | Add-Member -PassThru Delay $null | Add-Member -PassThru Repetition ([pscustomobject]@{ Interval=$RepetitionInterval })
}
function New-ScheduledTaskPrincipal { param($UserId, $LogonType, $RunLevel) [pscustomobject]$PSBoundParameters }
function New-ScheduledTaskSettingsSet {
    param($ExecutionTimeLimit, $RestartCount, $RestartInterval, $MultipleInstances,
        [switch]$AllowStartIfOnBatteries, [switch]$DontStopIfGoingOnBatteries, [switch]$StartWhenAvailable)
    [pscustomobject]$PSBoundParameters
}
function Register-ScheduledTask {
    param($TaskName, $Action, $Trigger, $Principal, $Settings, [switch]$Force)
    $global:registered = [pscustomobject]$PSBoundParameters
}
function Start-ScheduledTask { param($TaskName) Assert ($TaskName -eq $global:registered.TaskName) }

$global:existing = $null
& $env:RUNNER_TEST_INSTALLER
$registration = $global:registered
Assert ($registration.TaskName -eq ('guildbotics-runner-' + $global:sid + '-7878'))
Assert ($registration.Action.Execute -eq $env:RUNNER_TEST_STUB)
Assert ($registration.Action.Argument -eq ('7878 "' + $env:RUNNER_TEST_ROOT + '"'))
Assert ($registration.Trigger.Delay -eq 'PT10S')
Assert ($registration.Principal.RunLevel -eq 'Limited')
Assert ($registration.Principal.LogonType -eq 'Interactive')
Assert ($registration.Trigger.User -eq $global:sid)
# A console that exits at sign-in leaves the task "completed", which
# RestartCount never retries; the repeat starts it again (IgnoreNew).
Assert ($registration.Trigger.AtLogOn -and $registration.Trigger.Repetition.Interval.TotalMinutes -eq 1)
Assert ($registration.Settings.StartWhenAvailable)
Assert ($registration.Settings.MultipleInstances -eq 'IgnoreNew')
Assert ($registration.Settings.ExecutionTimeLimit.TotalSeconds -eq 0)

# Elevation is a separate opt-in, only after an operator disabled the task.
$global:existing = [pscustomobject]@{ State='Running'; Actions=@($registration.Action) }
$refused = $false
try { & $env:RUNNER_TEST_PREFLIGHT } catch { $refused = $true }
Assert $refused
$global:existing.State = 'Disabled'
$global:processes = @([pscustomobject]@{ ExecutablePath=$registration.Action.Execute; CommandLine=('"'+$registration.Action.Execute+'" '+$registration.Action.Arguments) })
$refused = $false
try { & $env:RUNNER_TEST_PREFLIGHT } catch { $refused = $true }
Assert $refused
$global:processes = @()
$global:spawned = $false
& $env:RUNNER_TEST_PREFLIGHT
& $env:RUNNER_TEST_PROTECTED
Assert ($global:registered.Principal.RunLevel -eq 'Highest' -and $global:registered.Principal.LogonType -eq 'Interactive')
Assert ($global:registered.Action.Execute -eq $env:RUNNER_TEST_STUB -and $global:stops -eq 0)
$global:existing = $null
$global:registered = $registration

# Replace both previously published direct-PowerShell and headless actions.
foreach ($mode in @('direct', 'console', 'middle-exits', 'exits-before-kill', 'reused-parent', 'unseen-parent')) {
    $legacy = $mode -ne 'console'
    $global:vanish = $mode -eq 'middle-exits'
    $global:race = $mode -eq 'exits-before-kill'
    $global:reuse = $mode -eq 'reused-parent'
    $global:unseen = $mode -eq 'unseen-parent'
    $arguments = if ($legacy) { '-NoProfile -NonInteractive -EncodedCommand Zml4dHVyZQ==' } else { '--headless powershell.exe -EncodedCommand Zml4dHVyZQ==' }
    $global:existing = [pscustomobject]@{ Actions=@([pscustomobject]@{ Arguments=$arguments }) }
    $earlier = (Get-Date).AddMinutes(-1)
    $global:processes = @(
        (New-TestProcess 10 1 ('console ' + $arguments) $earlier $global:sid),
        (New-TestProcess 12 $(if ($legacy) { 10 } else { 11 }) 'runner' $earlier $global:sid),
        (New-TestProcess 13 12 'job' $earlier $global:sid),
        (New-TestProcess 20 1 ('other user ' + $arguments) $earlier 'other-sid'),
        (New-TestProcess 21 20 'other runner' $earlier 'other-sid'),
        (New-TestProcess 22 12 'old reused parent' $earlier.AddMinutes(-1) $global:sid),
        (New-TestProcess 23 12 'future reused parent' (Get-Date).AddMinutes(1) $global:sid))
    if (-not $legacy) { $global:processes += New-TestProcess 11 10 ('powershell ' + $arguments) $earlier $global:sid }
    $global:killed = @(); $global:spawned = $false
    & $env:RUNNER_TEST_INSTALLER
    Assert ($global:killed -contains 13)
    Assert (($global:killed -contains 14) -eq (-not $global:unseen))
    Assert (($global:killed -contains 12) -eq (-not ($global:vanish -or $global:race -or $global:reuse -or $global:unseen)))
    Assert (($global:killed -contains 11) -eq (-not $legacy))
    Assert (($global:killed | Where-Object { $_ -in @(20, 21, 22, 23, 99) }).Count -eq 0)
}
# Failure to pin an owned process must abort before stopping the working task.
$global:unseen = $false; $global:reuse = $false; $global:vanish = $false; $global:race = $false
$global:denied = $true
$global:existing = [pscustomobject]@{ Actions=@([pscustomobject]@{ Arguments=$arguments }) }
$earlier = (Get-Date).AddMinutes(-1)
$global:processes = @(
    (New-TestProcess 10 1 ('console ' + $arguments) $earlier $global:sid),
    (New-TestProcess 12 10 'runner' $earlier $global:sid),
    (New-TestProcess 16 10 'job' $earlier $global:sid),
    (New-TestProcess 15 10 'another child' $earlier $global:sid))
$before = $global:stops
$refused = $false
try { & $env:RUNNER_TEST_INSTALLER } catch { $refused = $true }
Assert $refused
Assert ($global:stops -eq $before)
Assert ($null -ne $global:existing)
# Leave must keep the task and its tree available for a retry.
$global:killed = @()
$global:registered = $null
$refused = $false
try { & $env:RUNNER_TEST_REMOVE } catch { $refused = $true }
Assert $refused
Assert ($global:stops -eq $before)
Assert ($null -ne $global:existing)
$global:denied = $false
$task = $global:existing
$tree = $global:processes
& $env:RUNNER_TEST_REMOVE
Assert ($global:stops -eq ($before + 1))
Assert ($global:killed -contains 12)
Assert ($null -eq $global:existing -and $null -eq $global:registered)

# A kill can also fail after the scheduler has stopped the parent.
$global:existing = $task
$global:processes = $tree
$global:killed = @()
$global:spawned = $false
$global:processes += New-TestProcess 17 10 'future' (Get-Date).AddMinutes(1) $global:sid
$global:killDenied = $true
$refused = $false
try { & $env:RUNNER_TEST_REMOVE } catch { $refused = $true }
Assert $refused
Assert ($global:stops -eq ($before + 2))
Assert ($null -ne $global:existing)
Assert ($global:killed -contains 14)
$global:killDenied = $false
# Retry without recreating the parent. Ignore a recycled PID and a new owner.
($global:processes | Where-Object ProcessId -eq 15).Owner = 'other-sid'
$global:processes = @($global:processes | Where-Object ProcessId -ne 16)
$global:processes += New-TestProcess 16 1 'reused' (Get-Date).AddSeconds(-1) $global:sid
& $env:RUNNER_TEST_REMOVE
Assert ($global:killed -contains 12)
Assert ($global:killed -notcontains 17)
Assert ($global:killed -notcontains 16 -and $global:killed -notcontains 15)
Assert ($null -eq $global:existing)
Assert (-not (Test-Path (Join-Path $env:LOCALAPPDATA ($registration.TaskName + '.pending'))))

# Malformed task arguments must never become an empty/broad process match.
$global:existing = [pscustomobject]@{ Actions=@([pscustomobject]@{ Arguments='-EncodedCommand ' }) }
$global:killed = @()
& $env:RUNNER_TEST_INSTALLER
Assert ($global:killed.Count -eq 0)

# In-place migration must not restart an active worker or enroll a missing role.
$global:changes = 0
function Set-ScheduledTask {
    param($TaskName, $Action, $Trigger, $TaskPath)
    Assert ($TaskName -eq $registration.TaskName)
    Assert ($Action.Execute -eq $env:RUNNER_TEST_STUB)
    Assert ($Action.Arguments -eq $registration.Action.Argument)
    Assert ($Trigger.Delay -eq 'PT10S')
    Assert ($Trigger.Repetition.Interval.TotalMinutes -eq 1)
    if ($global:failRefresh) { throw 'injected task failure' }
    $global:changes++
    $global:existing.Actions = @($Action)
    $global:existing.Triggers = @([pscustomobject]@{ Delay='PT10S'; Repetition=[pscustomobject]@{ Interval='PT1M' } })
}
$before = $global:stops
$global:existing = $null
& $env:RUNNER_TEST_REFRESH
Assert ($global:changes -eq 0)
$old = "`$env:GUILDBOTICS_SERVER_PORT='7878'; `$env:GUILDBOTICS_HOME='" + $env:RUNNER_TEST_ROOT.Replace("'", "''") + "';"
$oldAction = '--headless powershell.exe -EncodedCommand ' + [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($old))
$global:existing = [pscustomobject]@{ TaskName=$registration.TaskName; Actions=@([pscustomobject]@{ Arguments=$oldAction }); Triggers=@() }
$global:failRefresh=$true
try { & $env:RUNNER_TEST_REFRESH; throw 'lost failure' }
catch { Assert ($_.Exception.Message -eq 'injected task failure') }
Assert ($global:existing.Actions[0].Arguments -ceq $oldAction)
$global:failRefresh=$false
& $env:RUNNER_TEST_REFRESH
& $env:RUNNER_TEST_REFRESH
Assert ($global:changes -eq 1)
Assert ($global:stops -eq $before)

function Unregister-ScheduledTask { param($TaskName,[switch]$Confirm) Assert ($global:disabled -eq $TaskName); $global:existing=$null }
$global:processes = @(
    (New-TestProcess 10 1 ('console ' + $oldAction) $earlier $global:sid),
    (New-TestProcess 12 10 'runner' $earlier $global:sid))
$global:killed = @()
$global:spawned = $true
& $env:RUNNER_TEST_REMOVE
Assert ($global:killed -contains 12)
Assert ($global:stops -eq ($before + 1))
Assert ($null -eq $global:existing)

# Direct actions have no legacy process fingerprint. Rejoin and leave both
# stop the task, and only leave disables and unregisters it.
foreach ($operation in @($env:RUNNER_TEST_INSTALLER, $env:RUNNER_TEST_REMOVE)) {
    $global:existing = [pscustomobject]@{ TaskName=$registration.TaskName; Actions=@($registration.Action) }
    $global:disabled = $null
    $global:registered = $null
    $before = $global:stops
    & $operation
    Assert ($global:stops -eq ($before + 1))
    if ($operation -eq $env:RUNNER_TEST_REMOVE) {
        Assert ($null -eq $global:existing -and $null -eq $global:registered)
    } else {
        Assert ($null -eq $global:disabled -and $null -ne $global:registered)
    }
}
