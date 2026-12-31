param($Sandbox)
$ErrorActionPreference = 'Stop'
$source = (Resolve-Path "$PSScriptRoot\..\..\..").Path
# Parse the real cmdlet definitions and compile the LSA binding, then replace
# machine operations in the test checkout without touching the host.
. "$source\scripts\hub-accept-windows.ps1"
Add-Type -Path "$source\scripts\HubLogon.cs"
$entry = "$Sandbox\scripts\hub-accept.ps1"
$locales = "$Sandbox\guildbotics\templates\locales\cli"
New-Item -ItemType Directory -Path "$Sandbox\scripts",$locales | Out-Null
Copy-Item "$source\scripts\hub-accept.ps1" $entry
Copy-Item "$source\guildbotics\templates\locales\cli\forward.json" $locales
$env:ProgramData = "$Sandbox\Public Data"
$env:GUILDBOTICS_HUB_INSTANCE = 'test'
$env:GUILDBOTICS_SERVER_PORT = '8989'
$helperFile = "$Sandbox\helper.exe"
[IO.File]::WriteAllText($helperFile, 'first')
$global:machine = @{ Acl=@{}; Changed=0; Private=$true; Effective=$true }
@'
function Assert-Administrator {}
function Get-Account { $global:machine.Account }
function New-Account {
    $global:machine.Changed++
    $global:machine.Account = @{ SID=@{Value='S-1-5-21-1234'}; Enabled=$false }
    $global:machine.Account
}
function Test-Account($account) { $account.Enabled }
function Enable-Account($account) { $global:machine.Changed++; $account.Enabled = $true }
function Remove-Account($account) { $global:machine.Changed++; $global:machine.Account = $null }
function Test-PrivatePaths($account) { $global:machine.Private }
function Get-Protection($path) { $global:machine.Acl[$path] }
function Set-Protection($path, $sddl) { $global:machine.Changed++; $global:machine.Acl[$path] = $sddl }
function Assert-ServerProtection($path) {}
function Test-LoadedConfig($service) { $true }
function Get-Server { $global:machine.Service }
function Install-Server { $global:machine.Changed++; $global:machine.Service=@{State='Stopped'} }
function Initialize-Server { [IO.File]::WriteAllText($config, "Port 22`r`n# retained`n") }
function Test-ServerConfig { if ($global:machine.Invalid) { throw 'invalid config' } }
function Restart-Server { $global:machine.Changed++; $global:machine.Service=@{State='Running'; StartMode='Auto'} }
function Get-EffectiveConfig {
    if ($global:machine.Effective) {
        'forcecommand none'
        Get-Content -LiteralPath $conf | Where-Object { $_ -like '    *' } | ForEach-Object { $_.Trim().ToLowerInvariant() }
    }
}
'@ | Set-Content -LiteralPath "$Sandbox\scripts\hub-accept-windows.ps1" -Encoding UTF8
function Invoke-Entry($action) { & $entry $action -Helper $helperFile }
function Assert-Rejected($action) {
    try { Invoke-Entry $action } catch { return }
    throw "accepted $action"
}
$global:machine.Account = @{ SID=@{Value='unmanaged'} }
Assert-Rejected forward-setup
if ($machine.Changed -or (Test-Path $env:ProgramData)) { throw 'touched foreign account' }
$global:machine.Account = $null
$main = "$env:ProgramData\ssh\sshd_config"
$confPath = "$main.d\00-guildbotics-8989.conf"
$binary = "$env:ProgramData\guildbotics-forward\8989\keys.exe"
New-Item -ItemType Directory -Path "$main.d" -Force | Out-Null
[IO.File]::WriteAllText($confPath, 'foreign')
Assert-Rejected forward-setup
if ($machine.Changed -or [IO.File]::ReadAllText($confPath) -ne 'foreign') { throw 'touched foreign configuration' }
Remove-Item $confPath
$baseline = 'Port 22' + [Environment]::NewLine + '# retained' + [char]10
$machine.Invalid = $true
Assert-Rejected forward-setup
if ((Test-Path $confPath) -or [IO.File]::ReadAllText($main) -cne $baseline) { throw 'rollback' }
$machine.Invalid = $false
Invoke-Entry forward-setup
$changed = $machine.Changed
$stamp = (Get-Item $main).LastWriteTimeUtc
Invoke-Entry forward-status
Invoke-Entry forward-setup
if ($machine.Changed -ne $changed -or (Get-Item $main).LastWriteTimeUtc -ne $stamp) { throw 'reinstalled' }
if (-not (Select-String -SimpleMatch -Pattern 'PermitOpen 127.0.0.1:8989' -LiteralPath $confPath)) { throw 'wrong destination' }
$machine.Effective = $false
Assert-Rejected forward-status
$machine.Effective = $true
$machine.Private = $false
Assert-Rejected forward-status
$machine.Private = $true
$machine.Acl[$binary] = 'writable'
Assert-Rejected forward-status
$env:GUILDBOTICS_HUB_INSTANCE = 'other'
Assert-Rejected forward-setup
$env:GUILDBOTICS_HUB_INSTANCE = 'test'
$machine.Account.SID.Value = 'reused'
Assert-Rejected forward-remove
if ($machine.Changed -ne $changed) { throw 'changed foreign installation' }
$machine.Account.SID.Value = 'S-1-5-21-1234'
Invoke-Entry forward-setup
Invoke-Entry forward-status
Invoke-Entry forward-remove
if ($machine.Account -or (Test-Path $binary) -or (Test-Path $confPath) -or
    [IO.File]::ReadAllText($main) -cne $baseline) { throw 'removal' }
