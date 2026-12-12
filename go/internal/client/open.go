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

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
)

// EntryLink is a single-use link that enters the screens of the server on
// this machine's port: the local owner's when it runs here, else the
// forwarded Hub's through the CLI's consent credential.
func EntryLink(ctx context.Context, m Machine) (string, error) {
	language := language(ctx, m.Env.Lookup)
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return "", err
	}
	data, err := base.DataDir(m.Env.Lookup)
	if err != nil {
		return "", err
	}
	var owner *OwnerClient
	if token, err := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile)); err == nil {
		owner = connect(ctx, port, string(token), language)
	}
	if owner == nil {
		token, found, err := m.Keychain(serverService, account(port)).Read()
		if errors.Is(err, keychain.ErrLocked) {
			return "", errors.New(base.T(language, "cli.server.keychain_locked"))
		}
		if err == nil && found {
			owner = connect(ctx, port, token, language)
		}
	}
	if owner == nil {
		return "", errors.New(base.T(language, "cli.server.unreachable"))
	}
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
