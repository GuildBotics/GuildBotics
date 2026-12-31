package hubcli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	moveset "guildbotics/go/internal/environment/relocation"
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
	roots, err := workspace.Registered(data)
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
		// The records are matched by text, and Windows spells one path in more
		// than one case.
		for _, root := range roots {
			if rel, err := filepath.Rel(root, old); err == nil && rel == "." {
				old = root
			}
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
	selectRoots, err := workspace.RelocateSelection(data, e.language, moves, invalid)
	if err != nil {
		return err
	}
	cfg, err := branvil.LoadConfig("", host)
	if err != nil {
		return err
	}
	machine := filepath.Dir(data)
	home := filepath.Join(data, "msb")
	worker := filepath.Join(cfg.Runner.Root(filepath.Join(machine, "runner")), "msb-home")
	var plan moveset.RuntimeMove
	defer plan.Close()
	if err := plan.Prepare(home, filepath.Join(from, "data", "msb"), moves, false, invalid); err != nil {
		return err
	}
	if worker != home {
		if err := plan.Prepare(worker, filepath.Join(from, "runner", "msb-home"), moves, true, invalid); err != nil {
			return err
		}
	}
	vault := branvilvault.New(identity, machine, e.keys(machine, e.language))
	if err := branvil.Relocate(host, oldHost, host, moves, vault.Rename, invalid); err != nil {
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
	return plan.Apply()
}
