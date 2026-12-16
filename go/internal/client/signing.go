package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"guildbotics/go/internal/base"
)

const signingSuffix = ".signing"

var teamID = regexp.MustCompile(`(?m)^TeamIdentifier=([A-Z0-9]{10})$`)

// Sign only a staged copy. A failed update must leave the running service restartable.
func (env Environment) writeMacCLI(ctx context.Context, path string, data []byte, identity, lang string) error {
	record := path + signingSuffix
	signer := struct{ Identity, Team string }{Identity: identity}
	invalid := errors.New(base.T(lang, "cli.server.signing_team"))
	if identity == "" {
		b, err := os.ReadFile(record)
		if os.IsNotExist(err) {
			return base.AtomicWriteMode(path, data, 0755)
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &signer); err != nil {
			return err
		}
		if signer.Identity == "" || signer.Team == "" {
			return invalid
		}
	}
	dir := filepath.Dir(path)
	tmp, err := os.MkdirTemp(dir, ".sign-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	candidate := filepath.Join(tmp, "guildbotics")
	if err := os.WriteFile(candidate, data, 0755); err != nil {
		return err
	}
	program := env.codesign
	if program == "" {
		program = "/usr/bin/codesign"
	}
	run := func(args ...string) (string, error) {
		output, err := base.Command(ctx, program, append(args, candidate), childEnv(env.Lookup), dir).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("codesign: %w: %s", err, strings.TrimSpace(string(output)))
		}
		return string(output), nil
	}
	if _, err := run("--force", "-s", signer.Identity, "-i", "local.guildbotics.client"); err != nil {
		return err
	}
	info, err := run("-dv")
	if err != nil {
		return err
	}
	match := teamID.FindStringSubmatch(info)
	if match == nil || identity == "" && match[1] != signer.Team {
		return invalid
	}
	if identity != "" {
		signer.Team = match[1]
		b, err := json.Marshal(signer)
		if err != nil {
			return err
		}
		if err := base.AtomicWrite(record, b); err != nil {
			return err
		}
	}
	return os.Rename(candidate, path)
}
