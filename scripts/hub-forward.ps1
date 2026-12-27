# Windows PowerShell 5.1. No application runtime is needed.
[CmdletBinding()]
param(
    [ValidateSet('join', 'leave', 'status', 'refresh')]
    [string]$Action = 'status',
    [string]$Hub,
    [string]$BackupDir,
    [int]$KeepLight = 24,
    [int]$KeepFull = 7,
    # -File in Windows PowerShell 5.1 cannot pass array-valued parameters.
    [string]$Port = '7878'
)
$ErrorActionPreference = 'Stop'
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$taskName = 'hub-forward-' + $identity.User.Value
# Keep diagnostics outside AppData, which packaged apps may virtualize.
$stateDir = Join-Path $env:USERPROFILE '.hub-forward'
$exitPath = Join-Path $stateDir 'last-exit.json'

if ($Action -eq 'status') {
    $task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
    if (-not $task) { Write-Output 'Not installed'; return }
    $info = Get-ScheduledTaskInfo -TaskName $taskName
    # Read the registered task, the authority for both old and new installs.
    # Parse literals only; never execute the stored command during status.
    $ports = @()
    if ($task.Actions[0].Arguments -match '-EncodedCommand ([A-Za-z0-9+/=]+)$') {
        $source = [Text.Encoding]::Unicode.GetString([Convert]::FromBase64String($Matches[1]))
        $tokens = $null; $parseErrors = $null
        $ast = [System.Management.Automation.Language.Parser]::ParseInput($source, [ref]$tokens, [ref]$parseErrors)
        $ports = @($ast.FindAll({ param($node)
            $node -is [System.Management.Automation.Language.StringConstantExpressionAst] -and
                $node.Value -match '^127\.0\.0\.1:([1-9][0-9]{0,4}):127\.0\.0\.1:\1$'
        }, $true) | ForEach-Object { [int]($_.Value.Split(':')[1]) } | Select-Object -Unique)
    }
    $listeners = @(Get-NetTCPConnection -State Listen -ErrorAction Stop)
    $lastExit = if (Test-Path -LiteralPath $exitPath) {
        Get-Content -LiteralPath $exitPath -Raw | ConvertFrom-Json
    } else { $null }
    [pscustomobject]@{
        TaskName = $task.TaskName; State = $task.State
        LastRunTime = $info.LastRunTime; LastTaskResult = $info.LastTaskResult
        Ports = if ($ports) { ($ports | ForEach-Object {
            $p = $_
            $listening = [bool]($listeners | Where-Object {
                $_.LocalPort -eq $p -and $_.LocalAddress -in @('127.0.0.1', '0.0.0.0', '::')
            })
            "${p}: Listening=$listening"
        }) -join [Environment]::NewLine } else { 'Unknown ports. Install the task again to inspect forwarding ports.' }
        LastSshEndedAt = $lastExit.EndedAt; LastSshExitCode = $lastExit.ExitCode
        LastSshStderr = $lastExit.Stderr -join [Environment]::NewLine
        DiagnosticStatus = if ($lastExit.Stderr -match 'Permission denied') { 'Key refused. Check the Hub. If disconnected, run leave before join.' } elseif ($lastExit) { 'Hub unreachable. Check the connection and host fingerprint.' } else {
            'No SSH exit recorded yet. Tasks installed with an earlier version must be installed again to record SSH exits.'
        }
        DiagnosticPath = $exitPath
    }
    return
}
$key = Join-Path $stateDir 'identity'
$known = Join-Path $stateDir 'hosts'
$config = Join-Path $stateDir 'connection.json'
$root = if ($env:GUILDBOTICS_HOME) { $env:GUILDBOTICS_HOME } else { Join-Path $env:USERPROFILE '.guildbotics' }
$client = Join-Path $root 'bin\guildbotics.exe'
$saved = if (Test-Path -LiteralPath $config) { Get-Content -LiteralPath $config -Raw | ConvertFrom-Json }
if ($Action -eq 'refresh') {
    # Refresh the embedded action in place, without reconnecting or enrolling.
    if (-not $saved) { return }
    $existing = Get-ScheduledTask -TaskPath '\' -TaskName $taskName -ErrorAction SilentlyContinue
    if (-not $existing -or $existing.Principal.RunLevel -eq 'Highest') { return }
    if (-not $saved.Hub -or -not $saved.Port) { throw [IO.InvalidDataException]::new($config) }
}
if ($Action -in 'leave', 'refresh') {
    $Hub = $saved.Hub
    $Port = $saved.Port
} elseif ($saved -and ($Hub -ne $saved.Hub -or $Port -ne $saved.Port)) {
    throw 'Run leave before switching Hubs.'
}
function Get-OpenSSHApplication($name) {
    # Git Bash can put a second OpenSSH installation on PATH.
    $path = Join-Path ([Environment]::SystemDirectory) "OpenSSH\$name"
    return (Get-Command $path -CommandType Application).Source
}
if ($Action -ne 'leave') {
    # The installer may run under pwsh, whose PSHOME has no powershell.exe.
    $shell = Join-Path ([Environment]::SystemDirectory) 'WindowsPowerShell\v1.0\powershell.exe'
    if (-not (Test-Path -LiteralPath $shell -PathType Leaf)) { throw [IO.FileNotFoundException]::new($shell) }
}
if ($Hub -or $Action -eq 'join') {
    if ($Hub -notmatch '^[a-zA-Z0-9_.:][a-zA-Z0-9_.:-]*$' -or $Port -notmatch '^[1-9][0-9]{0,4}$' -or [int]$Port -gt 65535) {
        throw 'Provide a hostname and a valid Hub port.'
    }
    $env:GUILDBOTICS_SERVER_PORT = $Port
    $dest = "gbf$Port@$Hub"
    if ($Action -ne 'leave') { $ssh = Get-OpenSSHApplication 'ssh.exe' }
    $common = @('-F', 'none', '-T', '-i', $key, '-o', 'IdentitiesOnly=yes', '-o', 'IdentityAgent=none',
        '-o', 'GlobalKnownHostsFile=none', '-o', 'HostKeyAlgorithms=ssh-ed25519', '-o', 'ConnectTimeout=10')
    $pinned = $common + @('-o', ('UserKnownHostsFile=\"' + $known + '\"'), '-o', 'StrictHostKeyChecking=yes', '-o', 'BatchMode=yes')
}
if ($Action -eq 'join') {
    New-Item -ItemType Directory -Path $stateDir -Force | Out-Null
    if (-not (Test-Path -LiteralPath $key)) {
        & (Get-OpenSSHApplication 'ssh-keygen.exe') -q -t ed25519 -N '""' -f $key
        if ($LASTEXITCODE) { throw 'Cannot create a forwarding key.' }
    }
    @{Hub=$Hub; Port=$Port} | ConvertTo-Json | Set-Content -LiteralPath $config -Encoding UTF8
    $fresh = Join-Path $stateDir ([guid]::NewGuid().ToString())
    $machine = $env:COMPUTERNAME
    if ($machine -notmatch '^[A-Za-z0-9._-]{1,128}$') { throw 'Invalid machine name.' }
    Write-Host $machine
    $first = $true
    $grant = $null
    & $ssh @common -o ('UserKnownHostsFile=\"' + $fresh + '\"') -o StrictHostKeyChecking=ask -- $dest "join $machine" |
        ForEach-Object {
            if ($first) { Write-Host "Approval: $_"; $first = $false }
            else { $grant = $_ }
        }
    if (-not $first -and -not $grant) { throw 'Approval expired or refused. Run join again.' }
    if ($LASTEXITCODE -or $grant -notmatch '^[a-zA-Z0-9_-]{43}$') { throw 'Join failed. Check the Hub and approval. For a disconnected key, run leave before join.' }
    Move-Item -LiteralPath $fresh -Destination $known -Force
}
if ($Action -ne 'leave') {
    $sshArgs = $pinned + @('-N', '-o', 'ExitOnForwardFailure=yes', '-o', 'ServerAliveInterval=15',
        '-o', 'ServerAliveCountMax=3', '-L', "127.0.0.1:${Port}:127.0.0.1:${Port}", '--', $dest)
} elseif ($saved) {
    try {
        & (Get-OpenSSHApplication 'ssh.exe') @pinned -- $dest leave
        if ($LASTEXITCODE) { Write-Warning 'Check that the Hub disconnected this machine.' }
    } catch { Write-Warning 'Check that the Hub disconnected this machine.' }
}
function Get-ForwardActionId($encoded) {
    $hash = [Security.Cryptography.SHA256]::Create()
    try { 'previous-' + [BitConverter]::ToString($hash.ComputeHash([Text.Encoding]::ASCII.GetBytes($encoded))) }
    finally { $hash.Dispose() }
}
function Quote-Literal([string]$value) { return "'" + $value.Replace("'", "''") + "'" }
if ($Action -ne 'refresh') {
    $existing = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
    if ($existing) {
        Stop-ScheduledTask -TaskName $taskName
        Unregister-ScheduledTask -TaskName $taskName -Confirm:$false
        # Stopping the task ends only the process it started, so its loop and ssh
        # would outlive it. They end a generation at a time: each is gone before
        # its children are listed, so none can start a child after the list. The
        # last argument, the encoded loop, is in the console's and the loop's
        # command lines alike.
        $loop = ($existing.Actions[0].Arguments -split ' ')[-1]
        $previous = $existing.Actions[0].Id
        $generation = @(Get-CimInstance Win32_Process | Where-Object {
            $_.CommandLine -and $_.CommandLine -match '-EncodedCommand ([A-Za-z0-9+/=]+)$' -and
                ($Matches[1] -ceq $loop -or ($previous -like 'previous-*' -and (Get-ForwardActionId $Matches[1]) -eq $previous))
        })
        while ($generation) {
            $generation | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
            Wait-Process -Id $generation.ProcessId -Timeout 10 -ErrorAction SilentlyContinue
            $ended = Get-Date
            # A child starts while its parent runs; any other process naming the
            # parent's ID names an earlier or later holder of that ID.
            $generation = @(Get-CimInstance Win32_Process | Where-Object {
                $child = $_
                $parent = $generation | Where-Object ProcessId -eq $child.ParentProcessId
                $parent -and $parent.CreationDate -le $child.CreationDate -and $child.CreationDate -lt $ended })
        }
    }
    if ($Action -eq 'leave') {
        if ($saved -and (Test-Path -LiteralPath $client)) {
            & $client leave
            if ($LASTEXITCODE) { throw 'Retry leave to finish cleanup.' }
            Remove-Item -LiteralPath $client -Force
        }
        Remove-Item -LiteralPath $key, "$key.pub", $config, $known, $exitPath -Force -ErrorAction SilentlyContinue
        return
    }
    New-Item -ItemType Directory -Path $stateDir -Force | Out-Null
    Remove-Item -LiteralPath $exitPath -Force -ErrorAction SilentlyContinue
}
# Encode arguments as PowerShell literals, without evaluating any user text.
$arguments = ($sshArgs | ForEach-Object { Quote-Literal $_ }) -join ', '
$source = @"
`$ErrorActionPreference = 'Stop'
`$sshArgs = @($arguments)
`$exitPath = $(Quote-Literal $exitPath)
`$delay = 1000
while (`$true) {
    `$timer = [Diagnostics.Stopwatch]::StartNew()
    `$tail = New-Object 'System.Collections.Generic.Queue[string]'
    `$code = `$null
    try {
        # PowerShell 5.1 wraps native stderr in ErrorRecord objects. Continue
        # lets ssh finish, retaining its exit code even when it writes stderr.
        `$ErrorActionPreference = 'Continue'
        & $(Quote-Literal $ssh) @sshArgs 2>&1 | ForEach-Object {
            if (`$_ -is [System.Management.Automation.ErrorRecord]) {
                `$line = `$_.ToString()
                `$tail.Enqueue(`$line.Substring(0, [Math]::Min(2000, `$line.Length)))
                if (`$tail.Count -gt 5) { `$null = `$tail.Dequeue() }
            }
        }
        `$code = `$LASTEXITCODE
    }
    catch {
        `$tail.Enqueue(`$_.Exception.Message)
        if (`$tail.Count -gt 5) { `$null = `$tail.Dequeue() }
    }
    finally { `$timer.Stop(); `$ErrorActionPreference = 'Stop' }
    # Replace one bounded record, so status never reads a partially written JSON.
    [pscustomobject]@{
        EndedAt = [DateTimeOffset]::Now.ToString('o'); ExitCode = `$code
        Stderr = @(`$tail.ToArray())
    } | ConvertTo-Json | Set-Content -LiteralPath (`$exitPath + '.tmp') -Encoding UTF8
    Move-Item -LiteralPath (`$exitPath + '.tmp') -Destination `$exitPath -Force
    if (`$timer.Elapsed.TotalSeconds -ge 60) { `$delay = 1000 }
    `$wait = Get-Random -Minimum ([int](`$delay * 0.8)) -Maximum ([int](`$delay * 1.2) + 1)
    Start-Sleep -Milliseconds ([Math]::Min(60000, `$wait))
    `$delay = [Math]::Min(60000, 2 * `$delay)
}
"@
# The loop travels in the task itself: a file written here may be invisible to
# the task, as AppData writes of a process in a packaged (MSIX) app are.
$encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($source))
# -WindowStyle Hidden still shows the console as PowerShell starts; a headless
# console has no window to show.
$conhost = Join-Path $env:windir 'System32\conhost.exe'
$taskAction = New-ScheduledTaskAction -Execute $conhost -Argument "--headless `"$shell`" -NoProfile -NonInteractive -EncodedCommand $encoded"
$user = $identity.Name
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$trigger.Delay = 'PT10S'
# A console that exits at sign-in leaves the task completed, which RestartCount
# never retries. Repeating the trigger starts it again; IgnoreNew skips a running one.
$trigger.Repetition = (New-ScheduledTaskTrigger -Once -At (Get-Date) -RepetitionInterval (New-TimeSpan -Minutes 1)).Repetition
if ($Action -eq 'refresh') {
    # A second profile or test installation can share the Windows SID.
    # Never replace a task whose actual SSH arguments belong to another connection.
    if ($existing.Actions.Count -ne 1 -or $existing.Actions[0].Arguments -notmatch '-EncodedCommand ([A-Za-z0-9+/=]+)$') {
        throw [IO.InvalidDataException]::new($taskName)
    }
    $registered = [Text.Encoding]::Unicode.GetString([Convert]::FromBase64String($Matches[1]))
    if (($registered -split '\r?\n') -cnotcontains ('$sshArgs = @(' + $arguments + ')') -or
        ($registered -split '\r?\n') -cnotcontains ('$exitPath = ' + (Quote-Literal $exitPath))) {
        throw [IO.InvalidDataException]::new($config)
    }
    if ($existing.Actions[0].Execute -ne $taskAction.Execute -or $existing.Actions[0].Arguments -cne $taskAction.Arguments -or
        $existing.Triggers[0].Delay -ne 'PT10S' -or $existing.Triggers[0].Repetition.Interval -ne 'PT1M') {
        # Leave must also find a loop still running the old definition.
        $taskAction.Id = Get-ForwardActionId $Matches[1]
        Set-ScheduledTask -TaskPath '\' -TaskName $taskName -Action $taskAction -Trigger $trigger | Out-Null
    }
    return
}
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -MultipleInstances IgnoreNew -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -StartWhenAvailable
Register-ScheduledTask -TaskName $taskName -Action $taskAction -Trigger $trigger `
    -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $taskName
$download = Join-Path $stateDir ('client-' + [guid]::NewGuid() + '.exe')
try {
    $url = "http://127.0.0.1:$Port/-/guildbotics/api/clients/x86_64-pc-windows-gnu/binary"
    for ($attempt = 0; ; $attempt++) {
        try {
            Invoke-WebRequest -UseBasicParsing -Uri $url -Headers @{'X-GuildBotics-Join'=$grant} -OutFile $download -MaximumRedirection 0 -TimeoutSec 60
            break
        } catch {
            if ($attempt -ge 8) { throw 'Could not download the Hub client.' }
            Start-Sleep -Seconds 1
        }
    }
    $env:GB_BACKUP_DIR = $BackupDir
    $env:GB_KEEP_LIGHT = "$KeepLight"
    $env:GB_KEEP_FULL = "$KeepFull"
    $grant | & $download enroll
    if ($LASTEXITCODE) { throw 'Enrollment failed.' }
} finally {
    Remove-Item -LiteralPath $download -Force -ErrorAction SilentlyContinue
}
# The machine has joined, whatever comes of this. It asks only in a terminal.
& $client environment login claude --local --offer
