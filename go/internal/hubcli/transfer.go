package hubcli

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/branvilvault"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/workspace"
)

var machineRecords = []string{"workspaces.json", workspace.ActiveFile, memberruns.PlacementsFile, environment.ChoicesFile}

type transferInfo struct {
	Host string
	Port int
}

func (e cliEntry) transfer(ctx context.Context, action, data, host string, cmd hubDataArguments) error {
	home := filepath.Dir(data)
	if _, err := base.HostDirectory(data, false); err != nil {
		return err
	}
	if !filepath.IsAbs(home) {
		return e.textError("relocation_invalid")
	}
	device := config.DeviceKey{MachineRoot: home, Keychain: e.keys(home, e.language)}
	local, err := device.TransferKey()
	if err != nil {
		return err
	}
	public := hex.EncodeToString(local.PublicKey().Bytes())
	if action == "transfer-key" {
		_, err = fmt.Fprintln(e.stdout, public)
		return err
	}
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	var peer, path string
	exporting := action == "export"
	if exporting {
		peer, path = cmd.Export.Peer, cmd.Export.To
	} else {
		peer, path = cmd.Import.Peer, cmd.Import.From
	}
	transit, mac, err := config.Transfer(local, peer)
	if err != nil || strings.EqualFold(peer, public) {
		return e.textError("transfer_peer")
	}
	if !filepath.IsAbs(path) {
		return e.textError("relocation_invalid")
	}
	path, err = base.HostDirectory(path, exporting)
	if err != nil {
		return err
	}
	if exporting {
		return e.exportHub(ctx, data, host, path, git, port, device, transit, mac)
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	if identity != filepath.Join(home, "identity") || host != filepath.Join(data, backupCodeHost) || withinPath(path, home) || withinPath(home, path) {
		return e.textError("transfer_target")
	}
	return e.importHub(ctx, home, path, git, port, transit, device, mac)
}

// Authenticate names, types, sizes and contents, independently of ownership,
// timestamps and the filesystem's iteration order.
func (e cliEntry) treeMAC(root, snapshot string, mac hash.Hash) ([]byte, error) {
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "transfer.mac" && d.Type().IsRegular() {
			return nil
		}
		if d.IsDir() {
			fmt.Fprintf(mac, "D%q", filepath.ToSlash(rel))
			if snapshot != "" {
				return os.Mkdir(filepath.Join(snapshot, rel), 0700)
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return e.textError("transfer_invalid")
		}
		parent, err := base.OpenHostDirectory(filepath.Dir(path), false)
		if err != nil {
			return err
		}
		defer parent.Close()
		file, err := parent.OpenRegular(filepath.Base(path))
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		fmt.Fprintf(mac, "F%q:%d:", filepath.ToSlash(rel), info.Size())

		if snapshot != "" {
			out, err := os.OpenFile(filepath.Join(snapshot, rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|info.Mode().Perm()&0100)
			if err != nil {
				return err
			}
			dst := io.MultiWriter(mac, out)
			_, err = io.CopyN(dst, file, info.Size())
			return errors.Join(err, out.Close())
		}
		_, err = io.CopyN(mac, file, info.Size())
		return err
	})
	return mac.Sum(nil), err
}

func (e cliEntry) reseal(archive string, old, next config.DeviceKey) (dataRoots, error) {
	roots, err := archivedRoots(e.language, archive)
	if err != nil {
		return roots, err
	}
	if _, err = checkCopiedRecords(e.language, roots, false); err != nil {
		return roots, err
	}
	for i, root := range roots.Files {
		scope := config.WorkspaceScope
		if i == 0 {
			scope = config.IdentityScope
			root = ""
		}
		store, err := config.NewSecretStore(base.NewSharedWrites(roots.Files[0], root), scope, old)
		if err != nil {
			return roots, err
		}
		if err := store.Reseal(next); err != nil {
			return roots, err
		}
	}
	return roots, nil
}

func (e cliEntry) exportHub(ctx context.Context, data, host, to, git string, port int, device, transit config.DeviceKey, mac hash.Hash) error {
	host, err := base.HostDirectory(host, false)
	if err != nil {
		return err
	}
	roots, err := liveRoots(data)
	if err != nil {
		return err
	}
	if withinPath(to, host) || withinPath(to, data) {
		return e.textError("relocation_invalid")
	}
	for _, root := range roots.Files {
		if withinPath(to, filepath.Join(root, ".guildbotics")) {
			return e.textError("relocation_invalid")
		}
		if _, err := base.HostDirectory(filepath.Join(root, ".guildbotics"), false); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return e.textError("transfer_target")
	}
	stage, err := os.MkdirTemp(filepath.Dir(to), ".export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := copyLocked(roots.Files, stage); err != nil {
		return err
	}
	if err := writeBackupManifest(stage, roots.Locations); err != nil {
		return err
	}
	if _, err := e.reseal(stage, device, transit); err != nil {
		return err
	}
	machine := filepath.Join(stage, "data")
	if err := auth.CopyRegistrations(data, machine, port); err != nil {
		return err
	}
	if err := toollogin.CopyLogins(data, machine, device, transit, e.textError("transfer_invalid")); err != nil {
		return err
	}
	for _, name := range machineRecords {
		raw, ok, err := base.ReadHostFileIfPresent(filepath.Join(data, name))
		if err != nil {
			return err
		}
		if ok {
			if err := base.AtomicWrite(filepath.Join(machine, name), raw); err != nil {
				return err
			}
		}
	}
	if _, err := memberruns.Open(filepath.Join(machine, memberruns.PlacementsFile), nil); err != nil {
		return err
	}
	if _, err := environment.ReadChoices(machine, ""); err != nil {
		return err
	}
	if _, err := workspace.RelocateSelection(machine, e.language, nil, e.textError("relocation_invalid")); err != nil {
		return err
	}
	if err := branvil.BackupOffline(ctx, host, filepath.Join(stage, backupCodeHost), "http://127.0.0.1:"+strconv.Itoa(port), git); err != nil {
		return err
	}
	raw, err := json.Marshal(transferInfo{host, port})
	if err != nil {
		return err
	}
	if err := base.AtomicWrite(filepath.Join(stage, "transfer.json"), raw); err != nil {
		return err
	}
	sum, err := e.treeMAC(stage, "", mac)
	if err != nil {
		return err
	}
	if err := base.AtomicWrite(filepath.Join(stage, "transfer.mac"), sum); err != nil {
		return err
	}
	return os.Rename(stage, to)
}

func (e cliEntry) importHub(ctx context.Context, home, from, git string, port int, transit, device config.DeviceKey, mac hash.Hash) error {
	invalid := e.textError("transfer_invalid")
	// Only interpret the private snapshot that passed authentication.
	tmp, err := os.MkdirTemp(home, ".import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(tmp, "archive")
	sum, err := e.treeMAC(from, archive, mac)
	if err != nil {
		return err
	}
	expected, ok, err := base.ReadHostFileIfPresent(filepath.Join(from, "transfer.mac"))
	if err != nil || !ok || !hmac.Equal(sum, expected) {
		return invalid
	}
	raw, err := os.ReadFile(filepath.Join(archive, "transfer.json"))
	if err != nil {
		return err
	}
	var info transferInfo
	if err := json.Unmarshal(raw, &info); err != nil || info.Port != port {
		return invalid
	}
	parts := []string{"identity", "workspaces", "data/code-host", "data/server"}
	for _, name := range machineRecords {
		parts = append(parts, filepath.Join("data", name))
	}
	tools, err := toollogin.Catalog()
	if err != nil {
		return err
	}
	for _, tool := range tools {
		parts = append(parts, filepath.Join("data", "agent_environment", tool.Name))
	}
	if _, err := base.HostDirectory(filepath.Join(home, "data", "agent_environment"), true); err != nil {
		return err
	}
	pending := filepath.Join(home, ".hub-import")
	if _, err := base.HostDirectory(pending, true); err != nil {
		return err
	}
	if marker, ok, err := base.ReadHostFileIfPresent(filepath.Join(pending, "id")); err != nil {
		return err
	} else if ok {
		if !hmac.Equal(marker, sum) {
			return e.textError("transfer_target")
		}
		return e.installTransfer(home, pending, parts, pending)
	}
	stage := filepath.Join(tmp, "ready")
	data := filepath.Join(stage, "data")
	if err := os.MkdirAll(data, 0700); err != nil {
		return err
	}
	roots, err := e.reseal(archive, transit, device)
	if err != nil {
		return err
	}
	moves := map[string]string{}
	for i, root := range roots.Files {
		name := "identity"
		if i > 0 {
			name = filepath.Join("workspaces", strconv.Itoa(i))
		}
		old := roots.Locations[i]
		if !filepath.IsAbs(old) || moves[old] != "" {
			return invalid
		}
		moves[old] = filepath.Join(home, name)
		dest := filepath.Join(stage, name)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		// Interactive conversations belong to the old device. Their history is in state/sessions.
		if err := os.Remove(filepath.Join(root, ".guildbotics", observability.InteractiveTraceRecord)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Rename(root, dest); err != nil {
			return err
		}
	}
	source := filepath.Join(archive, "data")
	if err := toollogin.CopyLogins(source, data, transit, device, invalid); err != nil {
		return err
	}
	if err := auth.CopyRegistrations(source, data, port); err != nil {
		return err
	}
	if raw, ok, err := base.ReadHostFileIfPresent(filepath.Join(source, workspace.ActiveFile)); err != nil {
		return err
	} else if ok {
		var active struct {
			Workspace string `json:"workspace"`
		}
		if err := json.Unmarshal(raw, &active); err != nil || base.MovedPath(moves, active.Workspace) == "" {
			return invalid
		}
	}
	selectRoots, err := workspace.RelocateSelection(source, e.language, moves, invalid)
	if err != nil {
		return err
	}
	if err := selectRoots(); err != nil {
		return err
	}
	for _, name := range machineRecords {
		if err := os.Rename(filepath.Join(source, name), filepath.Join(data, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	host := filepath.Join(data, backupCodeHost)
	if _, err := branvil.Restore(ctx, filepath.Join(archive, backupCodeHost), host, git, io.Discard); err != nil {
		return err
	}
	if err := resetRunnerPaths(host); err != nil {
		return err
	}
	vault := branvilvault.New(filepath.Join(stage, "identity"), home, device.Keychain)
	if err := branvil.Relocate(host, info.Host, filepath.Join(home, "data", backupCodeHost), moves, vault.Rename, invalid); err != nil {
		return err
	}
	if err := store.CompactOffline(branvil.Layout(host).DB()); err != nil {
		return err
	}
	if err := branvil.Check(host, io.Discard); err != nil {
		return err
	}

	if err := base.AtomicWrite(filepath.Join(stage, "id"), sum); err != nil {
		return err
	}
	return e.installTransfer(home, pending, parts, stage)
}

// Leave the data/run lock in place. A rename consumes each prepared part;
// the authenticated archive ID identifies retries after any interruption.
func (e cliEntry) installTransfer(home, pending string, parts []string, stage string) error {
	var remaining []string
	for _, rel := range parts {
		src, dst := filepath.Join(stage, rel), filepath.Join(home, rel)
		info, err := os.Lstat(src)
		if err == nil {
			if !info.IsDir() && !info.Mode().IsRegular() {
				return e.textError("transfer_invalid")
			}
			remaining = append(remaining, rel)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		} else if stage == pending {
			continue
		}
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			return e.textError("transfer_target")
		}
	}
	if stage != pending {
		if err := os.Rename(stage, pending); err != nil {
			return err
		}
	}
	for _, rel := range remaining {
		dst := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(pending, rel), dst); err != nil {
			return err
		}
	}
	return nil
}

func resetRunnerPaths(host string) error {
	file := branvil.Layout(host).ConfigFile()
	raw, ok, err := base.ReadHostFileIfPresent(file)
	if err != nil || !ok {
		return err
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	runner, _ := doc["runner"].(map[string]any)
	delete(runner, "data_dir")
	raw, err = toml.Marshal(doc)
	if err != nil {
		return err
	}
	return base.AtomicWrite(file, raw)
}
