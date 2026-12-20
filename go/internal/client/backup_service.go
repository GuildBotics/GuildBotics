//go:build !darwin

package client

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"

	"guildbotics/go/internal/base"
)

// encodeCommand is script as powershell -EncodedCommand takes it: base64
// of UTF-16LE.
func encodeCommand(script string) string {
	var data []byte
	for _, unit := range utf16.Encode([]rune(script)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return base64.StdEncoding.EncodeToString(data)
}

func backupToken(m Machine, port int) (string, bool, error) {
	if runtime.GOOS != "linux" {
		return m.Keychain(backupService, account(port)).Read()
	}
	dir := m.Env.get("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return "", false, nil
	}
	raw, found, err := base.ReadIfPresent(filepath.Join(dir, backupService))
	return strings.TrimSpace(string(raw)), found, err
}

func backupDaemon(ctx context.Context, m Machine, root string, port int, token, lang string) error {
	number := strconv.Itoa(port)
	name := backupService + "-" + number
	home := base.UserHome(m.Env.Lookup)
	if home == "" {
		return serviceError(lang)
	}
	env := childEnv(m.Env.Lookup)
	run := func(program string, args ...string) error {
		p, err := m.LookPath(program)
		if err != nil {
			return err
		}
		cmd := base.Command(ctx, p, args, env, filepath.Dir(p))
		cmd.Stderr = m.Stderr
		return cmd.Run()
	}
	if runtime.GOOS == "linux" {
		credential := filepath.Join(root, name+".cred")
		if token == "" {
			if err := removeSystemd(ctx, m, name, home, lang); err != nil {
				return err
			}
			if err := os.Remove(credential); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		unit, ok := userUnit(m.Executable, port, root, credential, backupService, "backup-serve")
		if !ok {
			return serviceError(lang)
		}
		if err := linger(ctx, m, lang); err != nil {
			return err
		}
		encrypted, err := encryptFor(ctx, m.LookPath, []byte(token), lang, env, backupService)
		if err != nil {
			return err
		}
		if err = base.AtomicWriteMode(credential, encrypted, 0600); err != nil {
			return err
		}
		return installSystemd(ctx, m, backupService, port, unit, lang)
	}
	item := m.Keychain(backupService, account(port))
	if token != "" {
		if err := item.Set(token); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		script := "$ErrorActionPreference='Stop'; $sid=[Security.Principal.WindowsIdentity]::GetCurrent().User.Value; $name='guildbotics-backup-'+$sid+'-" + number + "'; if(Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue){Stop-ScheduledTask -TaskName $name; Unregister-ScheduledTask -TaskName $name -Confirm:$false}; "
		if token != "" {
			command := "$env:GUILDBOTICS_SERVER_PORT='" + number + "'; $env:GUILDBOTICS_HOME=" + literal(root) + "; & " + literal(m.Executable) + " backup-serve; exit $LASTEXITCODE"
			script += "$action=New-ScheduledTaskAction -Execute (Join-Path $PSHOME 'powershell.exe') -Argument '-NoProfile -NonInteractive -WindowStyle Hidden -EncodedCommand " + encodeCommand(command) + "'; $trigger=New-ScheduledTaskTrigger -AtLogOn -User $sid; $settings=New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Settings $settings -Force | Out-Null; Start-ScheduledTask -TaskName $name"
		}
		if err := run("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeCommand(script)); err != nil {
			return err
		}
	}
	if token == "" {
		return item.Delete()
	}
	return nil
}
