package client

import (
	"context"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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
	args := []string{m.Executable, command}
	keepAlive := "<true/>"
	if service == runnerService {
		// launchd retries nonzero exits. Only revocation (77) stops the
		// runner, including when the CLI resumes after a self-update.
		// Forward launchd's stop to the runner and wait for its cleanup.
		// Before the launch there is no runner to stop. A just-forked child
		// still has this shell's handler and can lose the signal before it
		// executes the runner, so repeat the signal until the runner ends.
		const supervise = `mask=$(umask)
umask 077
exec 2>"$1"
umask "$mask"
shift
trap 'pid=$!
test "$pid" || exit 1
while kill -TERM "$pid" 2>/dev/null; do /bin/sleep 1; done &
wait "$pid"
exit 1' TERM
"$@" &
wait "$!"
test "$?" -eq 77`
		args = append([]string{"/bin/sh", "-c", supervise, "sh", filepath.Join(root, name+".log")}, args...)
		keepAlive = "<dict><key>SuccessfulExit</key><false/></dict>"
	}
	for i, arg := range args {
		args[i] = html.EscapeString(arg)
	}
	plist := fmt.Sprintf(`<plist version="1.0"><dict><key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string></array>
<key>EnvironmentVariables</key><dict><key>GUILDBOTICS_HOME</key><string>%s</string><key>GUILDBOTICS_SERVER_PORT</key><string>%s</string></dict>
<key>RunAtLoad</key><true/><key>KeepAlive</key>%s<key>ThrottleInterval</key><integer>15</integer></dict></plist>`, name, strings.Join(args, "</string><string>"), html.EscapeString(root), number, keepAlive)
	if err := base.AtomicWrite(file, []byte(plist)); err != nil {
		return err
	}
	if err := run("enable", target); err != nil {
		return err
	}
	return run("bootstrap", domain, file)
}
