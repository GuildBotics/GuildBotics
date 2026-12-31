# Run from an elevated 64-bit Windows PowerShell as the Hub owner.
param(
    [Parameter(Mandatory)][ValidateSet('forward-setup','forward-status','forward-remove')] [string]$Action,
    [string]$Helper = "$PSScriptRoot\..\target\keys.exe",
    [string]$InstallDir = (Split-Path -Parent $PSScriptRoot),
    [string[]]$PrivatePath = @()
)
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\hub-accept-windows.ps1"
$locale = [IO.File]::ReadAllText("$PSScriptRoot\..\guildbotics\templates\locales\cli\forward.json") | ConvertFrom-Json
$msg = if ((Get-UICulture).TwoLetterISOLanguageName -eq 'ja') { $locale.ja } else { $locale.en }
Assert-Administrator
$instance = [string]$env:GUILDBOTICS_HUB_INSTANCE
$port = $env:GUILDBOTICS_SERVER_PORT
if (-not $port -and -not $instance) { $port = '7878' }
if ($port -notmatch '^[1-9][0-9]{0,4}$' -or [int]$port -gt 65535 -or
    $instance -cnotmatch '^[a-z0-9-]*$' -or $instance -eq 'update') { throw $msg.port }

$user = "gbf$port"
$logon = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon\SpecialAccounts\UserList'
$system = [Environment]::SystemDirectory
$openSSH = "$system\OpenSSH"
$sshd = "$openSSH\sshd.exe"
$ssh = Join-Path $env:ProgramData 'ssh'
$config = "$ssh\sshd_config"
$drop = "$config.d"
$name = "00-guildbotics-$port.conf"
$conf = "$drop\$name"
$include = "Include sshd_config.d/$name"
$root = Join-Path $env:ProgramData 'guildbotics-forward'
$dir = "$root\$port"
$keys = "$dir\keys.exe"
$marker = "$dir\managed"
$path = $keys.Replace('\','/')
if ($path -notmatch '^[a-z]:/[a-z0-9_./ ()-]+$') { throw "$($msg.conflict) $path" }
$adminFile = "O:$($adminSid)D:P(A;;FA;;;SY)(A;;FA;;;$adminSid)"
$publicFile = $adminFile + '(A;;0x1200a9;;;BU)'
$adminFolder = "O:$($adminSid)D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;$adminSid)"
$folder = $adminFolder + '(A;OICI;0x1200a9;;;BU)'
$settings = @(
    'AuthorizedKeysFile none'
    "AuthorizedKeysCommand `"$path`" %k"
    "AuthorizedKeysCommandUser $user"
    'AuthenticationMethods publickey'
    'PubkeyAuthentication yes'
    'PasswordAuthentication no'
    'KbdInteractiveAuthentication no'
    'AllowTcpForwarding local'
    "PermitOpen 127.0.0.1:$port"
    'AllowStreamLocalForwarding no'
    'PermitTTY no'
    'PermitUserRC no'
    'AllowAgentForwarding no'
    'X11Forwarding no'
    'PermitTunnel no'
)
$text = "Match User $user`n    " + ($settings -join "`n    ") + "`nMatch all`n"

function Test-Effective {
    Test-ServerConfig
    $actual = @(Get-EffectiveConfig)
    foreach ($setting in ($settings + 'ForceCommand none')) {
        if ($actual -notcontains $setting) { Write-Warning "$($msg.setting) $setting"; return $false }
    }
    $true
}

function New-ProtectedDirectory($path, $acl) {
    if (-not (Test-Path -LiteralPath $path)) {
        New-Item -ItemType Directory -Path $path | Out-Null
        try { Set-Protection $path $acl }
        catch { [IO.Directory]::Delete($path); throw }
    }
}

function Set-Include($contents) {
    # Preserve all bytes outside the managed Include, including line endings.
    [IO.File]::WriteAllBytes($config, $contents)
    Test-ServerConfig
}

# Bind ownership to both the instance and the SID before changing anything.
foreach ($item in $ssh,$config,$drop,$conf,$root,$dir,$keys,$marker) {
    if ((Test-Path -LiteralPath $item) -and ((Get-Item -Force -LiteralPath $item).Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "$($msg.conflict) $item"
    }
}
foreach ($item in $root,$dir) {
    if ((Test-Path -LiteralPath $item) -and -not (Test-Protection $item $folder)) { throw "$($msg.permissions) $item" }
}
foreach ($item in $ssh,$config,$drop,$conf) {
    if (Test-Path -LiteralPath $item) { Assert-ServerProtection $item }
}
$account = Get-Account
if (Test-Path -LiteralPath $marker) {
    if (-not (Test-Protection $marker $publicFile) -or -not $account -or
        [IO.File]::ReadAllText($marker) -cne "$instance`n$($account.SID.Value)") { throw "$($msg.conflict) $user" }
} elseif ($account -or $null -ne (Get-LogonEntry) -or (Test-Path -LiteralPath $dir) -or (Test-Path -LiteralPath $conf)) {
    throw "$($msg.conflict) $user"
}
$hasConf = Test-Path -LiteralPath $conf
if ($hasConf -and [IO.File]::ReadAllText($conf) -cne $text) { throw "$($msg.conflict) $conf" }
$existing = Test-Path -LiteralPath $config
$before = [byte[]]@()
if ($existing) { $before = [IO.File]::ReadAllBytes($config) }
# One byte per character so removing our ASCII line round-trips non-UTF8 comments.
$bytes = [Text.Encoding]::GetEncoding(28591)
$main = $bytes.GetString($before)
$line = "$include`r`n"
$includes = [regex]::Matches($main, "(?m)^$([regex]::Escape($include))(\r?\n|\z)")
$hasInclude = $includes.Count -gt 0
if ($includes.Count -gt 1 -or (-not $account -and $hasInclude) -or $main -match "(?im)^\s*Match\s+.*\b$user\b") { throw "$($msg.conflict) $config" }
if (Test-Path -LiteralPath $drop) {
    foreach ($file in (Get-ChildItem -LiteralPath $drop -File -Filter '*.conf')) {
        if ($file.FullName -ne $conf -and (Select-String -LiteralPath $file.FullName -Pattern "^\s*Match\s+.*\b$user\b" -Quiet)) {
            throw "$($msg.conflict) $($file.FullName)"
        }
    }
}
$server = Get-Server

if ($Action -eq 'forward-remove') {
    if (-not $account) { throw $msg.incomplete }
    Write-Host "$($msg.remove) $user $($account.SID.Value) $conf $dir"
    if ($hasConf -or $hasInclude) {
        try {
            if ($hasInclude) { Set-Include ($bytes.GetBytes($main.Remove($includes[0].Index, $includes[0].Length))) }
            if ($hasConf) { Remove-Item -LiteralPath $conf }
            Test-ServerConfig
            Restart-Server
        } catch {
            if ($hasConf) {
                [IO.File]::WriteAllText($conf, $text)
                Set-Protection $conf $adminFile
            }
            [IO.File]::WriteAllBytes($config, $before)
            throw
        }
    }
    if (Test-Path -LiteralPath $keys) { Remove-Item -LiteralPath $keys }
    Remove-Account $account
    Remove-Item -LiteralPath $marker
    [IO.Directory]::Delete($dir)
    return
}

$hash = (Get-FileHash -LiteralPath $Helper -Algorithm SHA256).Hash
$installed = (Test-Path -LiteralPath $keys) -and (Test-Protection $keys $publicFile) -and
    (Get-FileHash -LiteralPath $keys -Algorithm SHA256).Hash -eq $hash
$ready = $account -and (Test-Account $account) -and $installed -and $hasConf -and
    (Test-Protection $conf $adminFile) -and $hasInclude -and $server.State -eq 'Running' -and
    (Test-Effective) -and
    (Test-LoadedConfig $server)
if ($account -and -not (Test-PrivatePaths $account)) { throw $msg.incomplete }
if ($ready) {
    Write-Host "$($msg.ready) $user"
    return
}
if ($Action -eq 'forward-status') { throw "$($msg.incomplete) $user" }

Write-Host "$($msg.setup) $user $dir $conf"
if (-not $hasInclude) { Write-Host "+ $config  $include" }
if (-not $server) { Write-Host $msg.install; Install-Server }
New-ProtectedDirectory $root $folder
New-ProtectedDirectory $ssh ($adminFolder + '(A;;0x1200a9;;;BU)')
New-ProtectedDirectory $drop $adminFolder
if (-not $existing) {
    Initialize-Server
    $before = [IO.File]::ReadAllBytes($config)
}
if (-not $account) {
    # Reserve this port exclusively before creating the account. Only this
    # invocation may clean up a directory without a valid marker.
    New-Item -ItemType Directory -Path $dir | Out-Null
    try {
        Set-Protection $dir $folder
        $account = New-Account
        [IO.File]::WriteAllText($marker, "$instance`n$($account.SID.Value)")
        Set-Protection $marker $publicFile
    } catch {
        # The disabled account has no logon settings or rights to undo yet.
        if ($account) { Remove-LocalUser -SID $account.SID }
        [IO.File]::Delete($marker)
        [IO.Directory]::Delete($dir)
        throw
    }
    if (-not (Test-PrivatePaths $account)) { throw $msg.incomplete }
}
if (-not (Test-Account $account)) { Enable-Account $account }
if (-not $installed) {
    $stage = Join-Path $dir ([guid]::NewGuid().ToString('N'))
    try {
        [IO.File]::Copy((Resolve-Path -LiteralPath $Helper).Path, $stage)
        Set-Protection $stage $publicFile
        if ((Get-FileHash -LiteralPath $stage -Algorithm SHA256).Hash -ne $hash) { throw $msg.incomplete }
        Move-Item -LiteralPath $stage -Destination $keys -Force
    } finally { Remove-Item -LiteralPath $stage -ErrorAction SilentlyContinue }
}
try {
    if (-not $hasConf) { [IO.File]::WriteAllText($conf, $text) }
    Set-Protection $conf $adminFile
    if (-not $hasInclude) { Set-Include ([byte[]]([Text.Encoding]::ASCII.GetBytes($line) + $before)) }
    if (-not (Test-Effective)) { throw $msg.incomplete }
    Restart-Server
    $running = Get-Server
    if ($running.State -ne 'Running' -or -not (Test-LoadedConfig $running)) { throw $msg.incomplete }
} catch {
    if (-not $hasInclude) { [IO.File]::WriteAllBytes($config, $before) }
    if (-not $hasConf) { Remove-Item -LiteralPath $conf -ErrorAction SilentlyContinue }
    throw
}
Write-Host "$($msg.ready) $user"
