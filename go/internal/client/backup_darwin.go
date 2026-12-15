package client

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strconv"

	"guildbotics/go/internal/base"
)

func backupToken(m Machine, port int) (string, bool, error) {
	return m.Keychain(backupService, account(port)).Read()
}

func backupDaemon(ctx context.Context, m Machine, root string, port int, token, lang string) error {
	number := strconv.Itoa(port)
	name := backupService + "-" + number
	home := base.UserHome(m.Env.Lookup)
	if home == "" {
		return errors.New(base.T(lang, "cli.server.backup_options"))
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
	item := m.Keychain(backupService, account(port))
	if token != "" {
		if err := item.Set(token); err != nil {
			return err
		}
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	file := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
	if token == "" {
		if run("launchctl", "print", domain+"/"+name) == nil {
			if err := run("launchctl", "bootout", domain+"/"+name); err != nil {
				return err
			}
		}
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else {
		plist := fmt.Sprintf(`<plist version="1.0"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string><string>backup-serve</string></array><key>EnvironmentVariables</key><dict><key>GUILDBOTICS_HOME</key><string>%s</string><key>GUILDBOTICS_SERVER_PORT</key><string>%s</string></dict><key>KeepAlive</key><true/></dict></plist>`, name, html.EscapeString(m.Executable), html.EscapeString(root), number)
		if err := base.AtomicWrite(file, []byte(plist)); err != nil {
			return err
		}
		return run("launchctl", "bootstrap", domain, file)
	}
	return item.Delete()
}
