# Run the installer with scheduler cmdlets scoped to this process. The CI
# container cannot launch a nested microVM.
if ($operation -eq 'preflight') { exit 0 }
$record = Join-Path $env:FAKE_ROOT "task-$role.xml"
function Get-ScheduledTask {
    if (Test-Path $record) { Import-Clixml $record }
}
function New-ScheduledTaskPrincipal($UserId, $LogonType, $RunLevel) {
    if ($UserId -ne $sid -or $LogonType -ne 'Interactive' -or $RunLevel -ne 'Limited') { throw 'principal' }
}
function New-ScheduledTaskTrigger([switch]$AtLogOn, $User) {
    if (!$AtLogOn -or $User -ne $sid) { throw 'trigger' }
    [pscustomobject]@{User=$User}
}
function New-ScheduledTaskAction($Execute, $Argument) {
    if (!(Test-Path -LiteralPath $Execute) -or $Argument -ne ($role + ' "' + $checkout + '"')) { throw 'action' }
    [pscustomobject]@{Execute=$Execute;Arguments=$Argument}
}
function New-ScheduledTaskSettingsSet($ExecutionTimeLimit, $MultipleInstances, [switch]$AllowStartIfOnBatteries,
    [switch]$DontStopIfGoingOnBatteries, $RestartCount, $RestartInterval) {
    if (!$AllowStartIfOnBatteries -or !$DontStopIfGoingOnBatteries -or $ExecutionTimeLimit -ne [TimeSpan]::Zero -or
        $MultipleInstances -ne 'IgnoreNew' -or !$RestartCount -or $RestartInterval.TotalMinutes -ne 1) { throw 'settings' }
}
function Register-ScheduledTask($TaskName, $Action, $Trigger) {
    if ($Trigger.Repetition) { throw 'unexpected periodic start' }
    [pscustomobject]@{TaskPath='\';TaskName=$TaskName;Actions=@($Action);State='Ready'} | Export-Clixml $record
}
function Start-ScheduledTask {
    $t = Import-Clixml $record
    $t.State = 'Running'
    $failure = Join-Path $env:FAKE_ROOT 'fail-start'
    if ($role -eq 'hub' -and (Test-Path $failure)) {
        Copy-Item -LiteralPath (Join-Path $root 'builds\current.exe') -Destination (Join-Path $env:FAKE_ROOT 'failed.exe')
        Remove-Item $failure
        [IO.File]::WriteAllText((Join-Path $root 'start-failed'), '')
    } elseif ($role -eq 'hub') {
        [IO.File]::WriteAllText((Join-Path $root 'hub.pid'), '42')
        [IO.File]::WriteAllText((Join-Path $env:FAKE_ROOT 'holder'), '42')
    }
    $t | Export-Clixml $record
}
function Disable-ScheduledTask {}
function Stop-ScheduledTask {
    $t = Import-Clixml $record
    $t.State = 'Ready'
    $t | Export-Clixml $record
}
function Unregister-ScheduledTask { Remove-Item $record }
