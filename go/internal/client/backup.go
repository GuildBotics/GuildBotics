package client

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/protocol/backup"
)

const backupService = "guildbotics-backup"

func backupConfig(root string, port int) string {
	return filepath.Join(root, backupService+"-"+strconv.Itoa(port)+".json")
}

func configureBackup(ctx context.Context, m Machine, root string, port int, token string) error {
	lang := language(ctx, m.Env.Lookup)
	config := backupConfig(root, port)
	raw, exists, err := base.ReadIfPresent(config)
	if err != nil {
		return err
	}
	if exists {
		var old protocol.BackupDestination
		if err = base.DecodeJSON(raw, &old); err != nil {
			return err
		}
		if err = backupDaemon(ctx, m, root, port, "", lang); err != nil {
			return err
		}
		if err = os.Remove(config); err != nil {
			return err
		}
		fmt.Fprintln(m.Stdout, base.T(lang, "cli.server.backup_kept", "path", old.Path))
	}
	if token == "" {
		return nil
	}
	light, _ := strconv.Atoi(m.Env.get("GB_KEEP_LIGHT"))
	full, _ := strconv.Atoi(m.Env.get("GB_KEEP_FULL"))
	d := protocol.BackupDestination{Path: m.Env.get("GB_BACKUP_DIR"), Light: light, Full: full}
	if !d.Valid() || !filepath.IsAbs(d.Path) || strings.ContainsAny(d.Path, "\r\n") {
		return errors.New(base.T(lang, "cli.server.backup_options"))
	}
	for _, name := range []string{"runner", "bin"} {
		if rel, err := filepath.Rel(filepath.Join(root, name), d.Path); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return errors.New(base.T(lang, "cli.server.backup_options"))
		}
	}
	if err = os.MkdirAll(d.Path, 0700); err != nil {
		return err
	}
	raw, err = base.EncodeJSON(d)
	if err != nil {
		return err
	}
	if err = base.AtomicWrite(config, raw); err != nil {
		return err
	}
	return backupDaemon(ctx, m, root, port, token, lang)
}

func ServeBackup(ctx context.Context, m Machine) error {
	lang := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), lang)
	if err != nil {
		return err
	}
	root, err := machineRoot(m.Env)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(backupConfig(root, port))
	if err != nil {
		return err
	}
	var d protocol.BackupDestination
	if err = base.DecodeJSON(raw, &d); err != nil {
		return err
	}
	token, ok, err := backupToken(m, port)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(base.T(lang, "cli.server.invalid_token"))
	}
	for {
		if c := connect(ctx, port, token, lang); c != nil {
			poll, cancel := context.WithTimeout(ctx, 6*time.Hour)
			c.pullBackup(poll, d)
			cancel()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Minute):
		}
	}
}

func (c *OwnerClient) pullBackup(ctx context.Context, d protocol.BackupDestination) {
	send := func(q protocol.BackupRequest) (io.ReadCloser, string, error) {
		raw, err := json.Marshal(q)
		if err != nil {
			return nil, "", err
		}
		res, err := c.request(ctx, "POST", "/backup", "application/json", bytes.NewReader(raw))
		if err != nil {
			return nil, "", err
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return nil, "", nil
		}
		return res.Body, res.Header.Get("X-Backup-Kind"), nil
	}
	body, kind, err := send(protocol.BackupRequest{Destination: d})
	if err != nil || body == nil {
		return
	}
	keep := d.Light
	if kind == "full" {
		keep = d.Full
	}
	result := "ok"
	if err = backup.Receive(body, d.Path, kind, keep); err != nil {
		result = "stream"
		_, pathError := errors.AsType[*os.PathError](err)
		_, linkError := errors.AsType[*os.LinkError](err)
		if pathError || linkError {
			result = "write"
		}
	}
	// Report local failures before closing an unread stream. Otherwise the Hub
	// can record the broken connection first and discard the write failure.
	defer body.Close()
	if reply, _, _ := send(protocol.BackupRequest{Kind: kind, Result: result}); reply != nil {
		reply.Close()
	}
}
