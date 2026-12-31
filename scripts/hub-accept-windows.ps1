# Windows operations used by hub-accept.ps1. No cmdlet changes the signed-in
# user's group memberships or the policy of other accounts.
$adminSid = 'BA'

function Assert-Administrator {
    $principal = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
    if (-not [Environment]::Is64BitProcess -or -not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw $msg.admin }
    if (-not ('HubLogon' -as [type])) { Add-Type -Path "$PSScriptRoot\HubLogon.cs" }
}

function Get-Account {
    Get-LocalUser | Where-Object Name -eq $user
}

function New-Account {
    $random = [Security.Cryptography.RandomNumberGenerator]::Create()
    $bytes = New-Object byte[] 48
    $password = New-Object Security.SecureString
    try {
        $random.GetBytes($bytes)
        foreach ($b in $bytes) { $password.AppendChar([char](33 + $b % 94)) }
        $password.MakeReadOnly()
        New-LocalUser -Name $user -Password $password -PasswordNeverExpires -UserMayNotChangePassword -Disabled
    } finally {
        [Array]::Clear($bytes, 0, $bytes.Length)
        $password.Dispose()
        $random.Dispose()
    }
}

function Get-LogonEntry {
    if (Test-Path -LiteralPath $logon) { (Get-Item -LiteralPath $logon).GetValue($user) }
}

function Test-Account($account) {
    $value = Get-LogonEntry
    $account.Enabled -and $null -ne $value -and $value -eq 0 -and [HubLogon]::Rights($account.SID, 'check')
}

function Enable-Account($account) {
    if (-not [HubLogon]::Rights($account.SID, 'add')) { throw $msg.rights }
    if (-not (Test-Path -LiteralPath $logon)) { New-Item -Path $logon -Force | Out-Null }
    New-ItemProperty -LiteralPath $logon -Name $user -Value 0 -PropertyType DWord -Force | Out-Null
    Enable-LocalUser -SID $account.SID
}

function Remove-Account($account) {
    Disable-LocalUser -SID $account.SID
    Remove-ItemProperty -LiteralPath $logon -Name $user -ErrorAction SilentlyContinue
    [void][HubLogon]::Rights($account.SID, 'remove')
    Remove-LocalUser -SID $account.SID
}

# Compare the ordered ACEs without descriptor bookkeeping flags like
# SE_DACL_AUTO_INHERITED that Windows may set on a protected DACL.
function Test-Protection($path, $sddl) {
    $acl = Get-Acl -LiteralPath $path
    # FileSystemSecurity canonicalizes explicit ACEs (including ordering
    # peers by SID). Apply the same conversion to both descriptors.
    $container = $acl -is [Security.AccessControl.DirectorySecurity]
    $actual = [Security.AccessControl.CommonSecurityDescriptor]::new($container, $false, $acl.GetSecurityDescriptorBinaryForm(), 0)
    $expected = [Security.AccessControl.CommonSecurityDescriptor]::new($container, $false, $sddl)
    if (-not $acl.AreAccessRulesProtected -or -not $actual.Owner.Equals($expected.Owner) -or
        $null -eq $actual.DiscretionaryAcl -or $actual.DiscretionaryAcl.Count -ne $expected.DiscretionaryAcl.Count) {
        return $false
    }
    for ($i = 0; $i -lt $actual.DiscretionaryAcl.Count; $i++) {
        if (-not $actual.DiscretionaryAcl[$i].Equals($expected.DiscretionaryAcl[$i])) { return $false }
    }
    $true
}

function Set-Protection($path, $sddl) {
    # Persist only owner and DACL. Rewriting the audit rules requires
    # SeSecurityPrivilege even though we do not manage them.
    $item = Get-Item -LiteralPath $path -Force
    $acl = $item.GetAccessControl()
    $acl.SetSecurityDescriptorSddlForm($sddl, [Security.AccessControl.AccessControlSections]'Owner,Access')
    $item.SetAccessControl($acl)
    if (-not (Test-Protection $path $sddl)) { throw "$($msg.permissions) $path" }
}

function Get-LocalGroupSids {
    $local = [ADSI]"WinNT://$env:COMPUTERNAME/$user,user"
    foreach ($group in $local.psbase.Invoke('Groups')) {
        $raw = $group.GetType().InvokeMember('objectSid', 'GetProperty', $null, $group, $null)
        $sid = [Security.Principal.SecurityIdentifier]::new([byte[]]$raw, 0).Value
        if ($sid -eq 'S-1-5-32-544') { throw "$($msg.permissions) $user" }
        $sid
    }
}

function Test-PrivatePaths($account) {
    # A network logon includes Users and Authenticated Users even with no
    # explicit group assignment. Evaluate FILE_LIST_DIRECTORY in ACE order.
    $ids = @($account.SID.Value, 'S-1-1-0', 'S-1-5-2', 'S-1-5-11', 'S-1-5-32-545', 'S-1-5-113')
    $ids += @(Get-LocalGroupSids)
    $homeDir = $env:GUILDBOTICS_HOME
    if (-not $homeDir) { $homeDir = Join-Path $env:USERPROFILE '.guildbotics' }
    $dirs = @($env:USERPROFILE, $homeDir, "$homeDir\data", "$homeDir\data\code-host", "$homeDir\data\server", "$homeDir\identity", "$homeDir\workspaces",
        $env:GUILDBOTICS_CODE_HOST_DATA_DIR, $env:GUILDBOTICS_IDENTITY_ROOT, $env:GUILDBOTICS_HUB_STORAGE,
        $InstallDir) + $PrivatePath
    $safe = $true
    foreach ($path in ($dirs | Where-Object { $_ } | Sort-Object -Unique)) {
        if (-not (Test-Path -LiteralPath $path)) { continue }
        $acl = Get-Acl -LiteralPath $path
        foreach ($ace in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
            if ($ace.IdentityReference.Value -notin $ids -or
                ($ace.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) -or
                -not ($ace.FileSystemRights -band [Security.AccessControl.FileSystemRights]::ReadData)) { continue }
            if ($ace.AccessControlType -eq 'Allow') {
                Write-Warning "$($msg.readable) $path"
                $safe = $false
            }
            break
        }
    }
    $safe
}

function Assert-ServerProtection($path) {
    $acl = Get-Acl -LiteralPath $path
    $trusted = @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464')
    if ($acl.GetOwner([Security.Principal.SecurityIdentifier]).Value -notin $trusted) { throw "$($msg.permissions) $path" }
    foreach ($ace in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($ace.AccessControlType -eq 'Allow' -and $ace.IdentityReference.Value -notin $trusted -and
            -not ($ace.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) -and
            ($ace.FileSystemRights -band [Security.AccessControl.FileSystemRights]'Write,Delete,DeleteSubdirectoriesAndFiles,ChangePermissions,TakeOwnership')) {
            throw "$($msg.permissions) $path"
        }
    }
}

function Test-LoadedConfig($service) {
    $started = (Get-Process -Id $service.ProcessId).StartTime.ToUniversalTime()
    $started -ge [IO.File]::GetLastWriteTimeUtc($config) -and $started -ge [IO.File]::GetLastWriteTimeUtc($conf)
}

function Get-Server {
    $service = Get-CimInstance Win32_Service -Filter "Name='sshd'"
    if ($service -and $service.PathName.Trim('"') -ne $sshd) { throw "$($msg.conflict) sshd" }
    $service
}

function Install-Server {
    $result = Add-WindowsCapability -Online -Name 'OpenSSH.Server~~~~0.0.1.0'
    if ($result.RestartNeeded) { throw $msg.reboot }
}

function Initialize-Server {
    if (-not (Test-Path -LiteralPath $config)) {
        Copy-Item -LiteralPath "$openSSH\sshd_config_default" -Destination $config
        Set-Protection $config $adminFile
    }
    $hostKey = "$ssh\ssh_host_ed25519_key.pub"
    $hasKey = Test-Path -LiteralPath $hostKey
    & "$openSSH\ssh-keygen.exe" -A
    if ($LASTEXITCODE) { throw 'ssh-keygen -A' }
    if (-not $hasKey) { Set-Protection $hostKey $publicFile }
}

function Test-ServerConfig {
    & $sshd -t
    if ($LASTEXITCODE) { throw 'sshd -t' }
}

function Restart-Server {
    $service = Get-Server
    if ($service.State -ne 'Running' -and $service.StartMode -ne 'Auto') { Set-Service sshd -StartupType Automatic }
    if ($service.State -eq 'Running') { Restart-Service sshd } else { Start-Service sshd }
}

function Get-EffectiveConfig {
    # Match Group resolution can fail with ga_init in an administrator
    # session. Run only the inbox sshd diagnostic as its service identity.
    # The task has no trigger and writes in our protected directory.
    $name = 'GuildBotics-sshd-' + [guid]::NewGuid().ToString('N')
    $output = Join-Path $dir $name
    $argsText = "/d /c `"`"$sshd`" -T -C user=$user,host=localhost,addr=127.0.0.1 > $name.tmp && ren $name.tmp $name`""
    $action = New-ScheduledTaskAction -Execute "$system\cmd.exe" -Argument $argsText -WorkingDirectory $dir
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit (New-TimeSpan -Minutes 1)
    Register-ScheduledTask -TaskName $name -User 'SYSTEM' -Action $action -Settings $settings | Out-Null
    try {
        Start-ScheduledTask -TaskName $name
        $limit = [DateTime]::UtcNow.AddSeconds(15)
        while (-not (Test-Path -LiteralPath $output)) {
            if ([DateTime]::UtcNow -gt $limit) { throw 'sshd -T -C' }
            Start-Sleep -Milliseconds 100
        }
        [IO.File]::ReadAllLines($output)
    } finally {
        Unregister-ScheduledTask -TaskName $name -Confirm:$false
        Remove-Item -LiteralPath $output, "$output.tmp" -ErrorAction SilentlyContinue
    }
}
