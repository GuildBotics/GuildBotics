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
# Use the actual filesystem for DACLs and same-volume replacements.
$testSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$env:USERPROFILE = "$Sandbox\owner"
$env:GUILDBOTICS_HOME = "$env:USERPROFILE\.guildbotics"
$env:GUILDBOTICS_CODE_HOST_DATA_DIR = $null
$env:GUILDBOTICS_IDENTITY_ROOT = $null
$env:GUILDBOTICS_HUB_STORAGE = $null
New-Item -ItemType Directory -Path $env:USERPROFILE | Out-Null
$ownerOnly = "O:$($testSid)D:P(A;OICI;FA;;;$testSid)"
Set-Protection $env:USERPROFILE $ownerOnly
if (Test-Protection $env:USERPROFILE ($ownerOnly.Replace('FA', 'FR'))) { throw 'wrong access mask accepted' }
# The same ACEs with either value of the AI flag must be accepted.
if (-not (Test-Protection $env:USERPROFILE ($ownerOnly.Replace('D:P(', 'D:PAI(')))) { throw 'auto-inheritance flag' }
if (Test-Protection $env:USERPROFILE ($ownerOnly.Replace("O:$testSid", 'O:SY'))) { throw 'wrong owner accepted' }
$global:machine = @{ Changed=0; Effective=$true }
@'
. "$source\scripts\hub-accept-windows.ps1"
$adminSid = $testSid
function Assert-Administrator {}
function Get-Account { $global:machine.Account }
function New-Account {
    $global:machine.Changed++
    $global:machine.Account = @{ SID=@{Value='S-1-5-21-1234'}; Enabled=$false }
    $global:machine.Account
}
function Test-Account($account) { $account.Enabled }
function Enable-Account($account) { $global:machine.Changed++; $account.Enabled = $true }
function Get-LogonEntry { $global:machine.LogonEntry }
function Remove-LocalUser($SID) {
    if ($SID.Value -ne $global:machine.Account.SID.Value) { throw 'wrong account' }
    $global:machine.Changed++
    $global:machine.Account = $null
}
function Remove-Account($account) {
    if (-not $account.Enabled) { throw 'unexpected logon cleanup' }
    Remove-LocalUser -SID $account.SID
}
function Get-LocalGroupSids {}
function Set-Acl {
    param($LiteralPath, $AclObject)
    $global:machine.Changed++
    if ($global:machine.FailMarker -and $LiteralPath -eq $marker) { throw 'marker ACL failure' }
    Microsoft.PowerShell.Security\Set-Acl @PSBoundParameters
    if (-not (Test-Protection $LiteralPath $sddl)) {
        $readBack = (Get-Acl -LiteralPath $LiteralPath).Sddl
        throw "ACL mismatch for $LiteralPath. Requested $sddl. Read $readBack"
    }
}
function Assert-ServerProtection($path) {}
function Test-LoadedConfig($service) { $true }
function Get-Server { $global:machine.Service }
function Install-Server { $global:machine.Changed++; $global:machine.Service=@{State='Stopped'} }
function Initialize-Server { [IO.File]::WriteAllText($config, $baseline) }
function Test-ServerConfig { if ($global:machine.Invalid) { throw 'invalid config' } }
function Restart-Server { $global:machine.Changed++; $global:machine.Service=@{State='Running'; StartMode='Auto'} }
function Get-EffectiveConfig {
    if ($global:machine.Effective) {
        'forcecommand none'
        Get-Content -LiteralPath $conf | Where-Object { $_ -like '    *' } | ForEach-Object { $_.Trim().ToLowerInvariant() }
    }
}
'@ | Set-Content -LiteralPath "$Sandbox\scripts\hub-accept-windows.ps1" -Encoding UTF8
function Invoke-Entry($action) { & $entry $action -Helper $helperFile -InstallDir $env:USERPROFILE }
function Assert-Rejected($action, $reason) {
    try { Invoke-Entry $action } catch {
        if ($reason -and $_.Exception.Message -ne $reason) { throw }
        return
    }
    throw "accepted $action"
}
$global:machine.Account = @{ SID=@{Value='unmanaged'} }
Assert-Rejected forward-setup
if ($machine.Changed -or (Test-Path $env:ProgramData)) { throw 'touched foreign account' }
$global:machine.Account = $null
$machine.LogonEntry = 0
Assert-Rejected forward-setup
if ($machine.Changed -or (Test-Path $env:ProgramData)) { throw 'touched foreign logon setting' }
$machine.LogonEntry = $null
$main = "$env:ProgramData\ssh\sshd_config"
$confPath = "$main.d\00-guildbotics-8989.conf"
$binary = "$env:ProgramData\guildbotics-forward\8989\keys.exe"
New-Item -ItemType Directory -Path "$main.d" -Force | Out-Null
[IO.File]::WriteAllText($confPath, 'foreign')
Assert-Rejected forward-setup
if ($machine.Changed -or [IO.File]::ReadAllText($confPath) -ne 'foreign') { throw 'touched foreign configuration' }
Remove-Item $confPath
$baseline = '# Include sshd_config.d/00-guildbotics-8989.conf' + [Environment]::NewLine + 'Port 22' + [Environment]::NewLine + '# retained' + [char]10
$machine.FailMarker = $true
Assert-Rejected forward-setup 'marker ACL failure'
if ($machine.Account -or (Test-Path (Split-Path -Parent $binary))) { throw 'partial account installation' }
$machine.FailMarker = $false
$portDir = Split-Path -Parent $binary
New-Item -ItemType Directory -Path $portDir | Out-Null
$parentAcl = Get-Acl -LiteralPath (Split-Path -Parent $portDir)
Set-Protection $portDir ($parentAcl.GetSecurityDescriptorSddlForm([Security.AccessControl.AccessControlSections]'Owner,Access'))
$changed = $machine.Changed
Assert-Rejected forward-setup
if ($machine.Changed -ne $changed -or -not (Test-Path $portDir)) { throw 'touched foreign directory' }
[IO.Directory]::Delete($portDir)
$machine.Invalid = $true
Assert-Rejected forward-setup 'invalid config'
if ((Test-Path $confPath) -or [IO.File]::ReadAllText($main) -cne $baseline) { throw 'rollback' }
$machine.Invalid = $false
Invoke-Entry forward-setup
$installedAcl = (Get-Acl -LiteralPath $binary).Sddl
if (-not $installedAcl) { throw 'missing helper ACL after install' }
$changed = $machine.Changed
$stamp = (Get-Item $main).LastWriteTimeUtc
Invoke-Entry forward-status
Invoke-Entry forward-setup
if ($machine.Changed -ne $changed -or (Get-Item $main).LastWriteTimeUtc -ne $stamp) { throw 'reinstalled' }
if (-not (Select-String -SimpleMatch -Pattern 'PermitOpen 127.0.0.1:8989' -LiteralPath $confPath)) { throw 'wrong destination' }
$original = [IO.File]::ReadAllText($confPath)
[IO.File]::WriteAllText($confPath, 'foreign')
Assert-Rejected forward-setup
Assert-Rejected forward-remove
if ([IO.File]::ReadAllText($confPath) -ne 'foreign') { throw 'overwrote foreign configuration' }
[IO.File]::WriteAllText($confPath, $original)
$machine.Effective = $false
Assert-Rejected forward-status
$machine.Effective = $true
foreach ($group in 'AU','BU') {
    Set-Protection $env:USERPROFILE ($ownerOnly + "(A;;FR;;;$group)")
    Assert-Rejected forward-status
}
Set-Protection $env:USERPROFILE $ownerOnly
Invoke-Entry forward-status
Set-Protection $binary "O:$($testSid)D:P(A;;FA;;;$testSid)(A;;FA;;;BU)"
Assert-Rejected forward-status
$env:GUILDBOTICS_HUB_INSTANCE = 'other'
Assert-Rejected forward-setup
$env:GUILDBOTICS_HUB_INSTANCE = 'test'
$machine.Account.SID.Value = 'reused'
Assert-Rejected forward-remove
if ($machine.Changed -ne $changed) { throw 'changed foreign installation' }
$machine.Account.SID.Value = 'S-1-5-21-1234'
Invoke-Entry forward-setup
if (-not (Test-Protection $binary $installedAcl)) { throw 'helper ACL not restored on replacement' }
Invoke-Entry forward-status
Invoke-Entry forward-remove
if ($machine.Account -or (Test-Path $binary) -or (Test-Path $confPath) -or
    [IO.File]::ReadAllText($main) -cne $baseline) { throw 'removal' }
