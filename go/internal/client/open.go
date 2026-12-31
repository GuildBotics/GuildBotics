package client

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/hubtask"
	"guildbotics/go/internal/protocol"
)

// EntryLink is a single-use link that enters the screens of the server on
// this machine's port: the local owner's when it runs here, else the
// forwarded Hub's through the CLI's consent credential.
func EntryLink(ctx context.Context, m Machine) (string, error) {
	owner, err := ownerConnection(ctx, m)
	if err != nil {
		return "", err
	}
	language := owner.language
	var answer map[string]any
	if err := owner.postLink(ctx, &answer); err != nil {
		return "", errors.New(base.T(language, "cli.server.refused", "reason", err.Error()))
	}
	link, ok := answer["url"].(string)
	if !ok {
		return "", errors.New(base.T(language, "cli.server.invalid_link"))
	}
	return link, nil
}

// postLink asks the server for an entry link to its first screen.
func (c *OwnerClient) postLink(ctx context.Context, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := c.request(ctx, http.MethodPost, "/session/links", "application/json", bytes.NewReader([]byte(`{"next":"/"}`)))
	if err != nil {
		return withoutURL(err)
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return err
	}
	return json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), answer)
}

func ownerConnection(ctx context.Context, m Machine) (*OwnerClient, error) {
	language := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return nil, err
	}
	data, err := base.DataDir(m.Env.Lookup)
	if err != nil {
		return nil, err
	}
	owner, err := ConnectLocal(ctx, data, port, language)
	if err != nil {
		return nil, err
	}
	if owner == nil {
		// A pending local switch can leave even the active executable missing.
		if home := base.UserHome(m.Env.Lookup); home != "" {
			_, _, marker := hubtask.Builds(runtime.GOOS, home, m.Env.get("XDG_STATE_HOME"), m.Env.get("GUILDBOTICS_HUB_INSTANCE"))
			if file, err := os.Stat(marker); err == nil && filepath.IsAbs(marker) && file.Mode().IsRegular() {
				return nil, errors.New(base.T(language, "cli.server.update_interrupted"))
			}
		}
		// The Hub enforces the owner role on each request.
		if owner, err = consentClient(ctx, data, port, language, "cli.server.role_missing_owner", m.Keychain(serverService, account(port)).Read); err != nil {
			return nil, err
		}
	}
	return owner, nil
}

func ReadDiagnostic(ctx context.Context, m Machine, path, workspace string) ([]byte, error) {
	if m.Env.get("GUILDBOTICS_RESOLVED_GUEST") != "" {
		return nil, errors.New(base.T(language(ctx, m.Env.Lookup), "cli.server.role_missing_owner"))
	}
	owner, err := ownerConnection(ctx, m)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*requestTimeout)
	defer cancel()
	res, err := owner.workspaceRequest(ctx, http.MethodGet, "/diagnostics/"+path, "", nil, workspace)
	if err != nil {
		return nil, withoutURL(err)
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return nil, err
	}
	return io.ReadAll(res.Body)
}
