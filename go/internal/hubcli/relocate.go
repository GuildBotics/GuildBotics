package hubcli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	moves := map[string]string{}
	var named []string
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
		for _, path := range []string{old, next} {
			if slices.ContainsFunc(named, func(other string) bool { return base.SamePath(path, other) }) {
				return invalid
			}
			named = append(named, path)
		}
		moves[old] = next
		// A record that names the target already takes this spelling too, so
		// that two of one directory are seen as one.
		moves[next] = next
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
	device := config.DeviceKey{MachineRoot: machine, Keychain: e.keys(machine, e.language)}
	vault := branvilvault.New(identity, machine, device.Keychain)
	rename := func(names map[string]string, webhook string) error {
		if err := vault.Rename(names, webhook); err != nil {
			return err
		}
		// The rename repairs an interrupted index, which Keys refuses. Without
		// a secret of this Hub it moved nothing, and another path's webhook
		// means that the old path is wrong.
		secrets, err := config.NewSecretStore(base.NewSharedWrites(identity, ""), config.IdentityScope, device)
		if err != nil {
			return err
		}
		keys, err := secrets.Keys()
		if err != nil {
			return err
		}
		for _, to := range names {
			if slices.Contains(keys, "branvil_"+to) {
				return nil
			}
		}
		if slices.ContainsFunc(keys, func(key string) bool { return strings.HasPrefix(key, "branvil_webhook_") }) {
			return config.ErrSecretMissing
		}
		return nil
	}
	if err := branvil.Relocate(host, oldHost, host, moves, rename, invalid); err != nil {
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
