package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

// Enroll receives a single-use SSH grant on stdin, never in argv or a file.
func Enroll(ctx context.Context, m Machine, stdin io.Reader) error {
	lang := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), lang)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 128))
	if err != nil {
		return err
	}
	code := strings.TrimSpace(string(raw))
	invalid := errors.New(base.T(lang, "cli.server.invalid_token"))
	if len(code) != 43 {
		return invalid
	}
	origin := "http://" + account(port)
	c := &OwnerClient{newHTTP(), origin + "/-/guildbotics/api", "", lang}
	ctxRequest, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"code": code})
	req, err := http.NewRequestWithContext(ctxRequest, "POST", c.origin+"/machines/exchange", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return withoutURL(err)
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return err
	}
	var answer struct {
		Token  string   `json:"token"`
		Roles  []string `json:"roles"`
		Backup string   `json:"backup"`
		Runner string   `json:"runner"`
	}
	if json.UnmarshalRead(io.LimitReader(res.Body, 4096), &answer) != nil {
		return invalid
	}
	if _, _, ok := protocol.ParseToken(answer.Token); !ok {
		return invalid
	}
	_, _, valid := protocol.ParseToken(answer.Backup)
	if slices.Contains(answer.Roles, "backup") != valid || !valid && answer.Backup != "" {
		return invalid
	}
	owner := slices.Contains(answer.Roles, "owner")
	runner := slices.Contains(answer.Roles, "runner")
	if runner != strings.HasPrefix(answer.Runner, "bvt_") {
		return invalid
	}
	if err := Install(ctx, m, strings.NewReader(""), false); err != nil {
		return err
	}
	root, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	m.Executable = base.ManagedCLI(root)
	item := m.Keychain(serverService, account(port))
	if owner || slices.Contains(answer.Roles, "member") {
		err = item.Set(answer.Token)
	} else {
		err = item.Delete()
	}
	if err != nil {
		return err
	}
	if err = m.Keychain(gitKeychain, origin).Delete(); err != nil {
		return err
	}
	if err := configureBackup(ctx, m, root, port, answer.Backup); err != nil {
		return err
	}
	if runner {
		if err := enrollRunner(ctx, m, answer.Runner); err != nil {
			return err
		}
		// The machine has joined: the runner asks for it again by itself.
		if err := learnClaudeChoice(ctx, m, origin, answer.Runner); err != nil {
			slog.Debug("cannot read the choice for Claude Code: " + err.Error())
		}
	} else if err := removeRunner(ctx, m, port); err != nil {
		return err
	} else {
		forgetClaudeChoice(ctx, m)
	}
	// The license of libdbus asks for an effort to obtain the assent of those
	// who receive it (see go/internal/licenses).
	if _, err := fmt.Fprintln(m.Stdout, base.T(lang, "cli.server.machine_licenses")); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(m.Stdout, base.T(lang, "cli.server.machine_joined", "roles", strings.Join(answer.Roles, ", "))); err != nil {
		return err
	}
	if owner {
		link, err := EntryLink(ctx, m)
		if err != nil {
			return err
		}
		m.Open(link)
	}
	return nil
}

// Leave cleans up only managed local resources, even after revocation.
func Leave(ctx context.Context, m Machine) error {
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language(ctx, m.Env.Lookup))
	if err != nil {
		return err
	}
	root, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	if here, err := OpenClaudeHere(ctx, m); err == nil {
		if choice, err := here.Choice(); err == nil && choice.Chosen {
			fmt.Fprintln(m.Stdout, base.T(language(ctx, m.Env.Lookup), "intelligences.agent_environment.claude.left"))
		}
	}
	err = errors.Join(
		configureBackup(ctx, m, root, port, ""),
		removeRunner(ctx, m, port),
		m.Keychain(serverService, account(port)).Delete(),
		m.Keychain(gitKeychain, "http://"+account(port)).Delete(),
		os.RemoveAll(filepath.Join(root, "runner")),
	)
	if err == nil && m.target().os == "darwin" {
		cli := base.ManagedCLI(root)
		// Install replaces a linked bin directory rather than managing its contents.
		info, statErr := os.Lstat(filepath.Dir(cli))
		if os.IsNotExist(statErr) || statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		err = os.Remove(cli + signingSuffix)
		if os.IsNotExist(err) {
			return nil
		}
	}
	return err
}
