package hubcli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/workspace"
)

func (e cliEntry) relocate(data, host string, args relocation) error {
	invalid := e.textError("relocation_invalid")
	from, err := base.NormalizePath(args.FromHome, "")
	if err != nil {
		return err
	}
	oldHost, err := base.NormalizePath(args.FromCodeHost, "")
	if err != nil {
		return err
	}
	host, err = base.HostDirectory(host, false)
	if err != nil {
		return err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	identity, err = base.HostDirectory(identity, false)
	if err != nil {
		return err
	}
	moves := map[string]string{}
	targets := map[string]bool{}
	for _, pair := range args.Workspace {
		a, b, ok := strings.Cut(pair, "=")
		if !ok {
			return invalid
		}
		old, err := base.NormalizePath(a, "")
		if err != nil {
			return err
		}
		next, err := base.HostDirectory(b, false)
		if err != nil {
			return err
		}
		if targets[next] || moves[old] != "" || targets[old] || moves[next] != "" || old == next {
			return invalid
		}
		moves[old] = next
		targets[next] = true
	}
	selectRoots, err := workspace.RelocateSelection(data, moves, fmt.Errorf("%s: %w", filepath.Join(data, workspace.ActiveFile), invalid))
	if err != nil {
		return err
	}
	cfg, err := branvil.LoadConfig("", host)
	if err != nil {
		return err
	}
	runner, err := ci.ParseConfig(cfg.CI)
	if err != nil {
		return err
	}
	machine := filepath.Dir(data)
	home := filepath.Join(data, "msb")
	worker := filepath.Join(machine, "runner", "msb-home")
	if runner.Microsandbox.Home != nil {
		worker, err = base.NormalizePath(*runner.Microsandbox.Home, "")
		if err != nil {
			return err
		}
	}
	var plan runtimeMove
	defer plan.close()
	if err := plan.prepare(home, filepath.Join(from, "data", "msb"), moves, false, invalid); err != nil {
		return err
	}
	if worker != home {
		if err := plan.prepare(worker, filepath.Join(from, "runner", "msb-home"), moves, true, invalid); err != nil {
			return err
		}
	}
	vault := branvilvault.New(identity, machine, e.keys)
	if err := branvil.Relocate(host, oldHost, moves, vault.Rename, invalid); err != nil {
		if errors.Is(err, config.ErrSecretMissing) {
			return e.textError("relocation_missing")
		}
		if errors.Is(err, config.ErrSecretConflict) {
			return e.textError("relocation_conflict")
		}
		return err
	}
	if err := selectRoots(); err != nil {
		return err
	}
	return plan.apply()
}
