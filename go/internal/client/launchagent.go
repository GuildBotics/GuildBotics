package client

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strconv"

	"guildbotics/go/internal/base"
)

func launchAgent(ctx context.Context, m Machine, root string, port int, service, command, token, lang string) error {
	number := strconv.Itoa(port)
	name := service + "-" + number
	home := base.UserHome(m.Env.Lookup)
	if home == "" {
		return serviceError(lang)
	}
	env := childEnv(m.Env.Lookup)
	p, err := m.LookPath("launchctl")
	if err != nil {
		return err
	}
	run := func(args ...string) error {
		cmd := base.Command(ctx, p, args, env, filepath.Dir(p))
		if args[0] != "print" {
			cmd.Stderr = m.Stderr
		}
		return cmd.Run()
	}
	item := m.Keychain(service, account(port))
	if token != "" {
		if err := item.Set(token); err != nil {
			return err
		}
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	file := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
	target := domain + "/" + name
	if run("print", target) == nil {
		if err := run("bootout", target); err != nil {
			return err
		}
	}
	if token == "" {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return err
		}
		return item.Delete()
	}
	plist := fmt.Sprintf(`<plist version="1.0"><dict><key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>%s</string></array>
<key>EnvironmentVariables</key><dict><key>GUILDBOTICS_HOME</key><string>%s</string><key>GUILDBOTICS_SERVER_PORT</key><string>%s</string></dict>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>ThrottleInterval</key><integer>15</integer></dict></plist>`, name, html.EscapeString(m.Executable), command, html.EscapeString(root), number)
	if err := base.AtomicWrite(file, []byte(plist)); err != nil {
		return err
	}
	if err := run("enable", target); err != nil {
		return err
	}
	return run("bootstrap", domain, file)
}
