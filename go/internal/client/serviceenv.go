package client

import (
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
)

// childVariables are the variables the service managers' tools get from
// this process: what reaches the user's systemd and D-Bus, and what
// Windows PowerShell needs to load its modules.
var childVariables = []string{
	"PATH", "HOME", "USER", "LOGNAME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"SystemRoot", "SystemDrive", "windir", "PATHEXT", "ComSpec", "USERPROFILE", "USERNAME", "USERDOMAIN",
	"COMPUTERNAME", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles",
	"ProgramFiles(x86)", "PSModulePath",
}

func childEnv(lookup base.LookupEnv) []string {
	env := []string{}
	for _, name := range childVariables {
		if value, ok := lookup(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// HubCredential shares the runner's service tool environment.
func HubCredential(root, language, name string, lookup base.LookupEnv, lookPath func(string) (string, error)) keychain.HubCredential {
	program, _ := lookPath("systemd-creds")
	dir, _ := lookup("CREDENTIALS_DIRECTORY")
	return keychain.HubCredential{Root: root, Language: language, Name: name, Program: program, Directory: dir, Env: childEnv(lookup)}
}
