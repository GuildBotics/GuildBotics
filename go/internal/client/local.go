package client

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

// ConnectLocal proves that the listener has the local owner credential before
// sending authenticated requests to it. An absent credential or listener
// yields a nil client.
func ConnectLocal(ctx context.Context, data string, port int, language string) (*OwnerClient, error) {
	owner, _, err := connectLocal(ctx, data, port, language)
	return owner, err
}

// The presence of a local owner credential identifies this port even offline.
func connectLocal(ctx context.Context, data string, port int, language string) (*OwnerClient, bool, error) {
	token, err := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return connect(ctx, port, string(token), language), true, nil
}

// LocalOwner is the proven local owner for a request to the embedded code host.
func LocalOwner(ctx context.Context, data string, port int, language string) (string, string, error) {
	proved, err := ConnectLocal(ctx, data, port, language)
	if err != nil {
		return "", "", err
	}
	if proved == nil {
		return "", "", errors.New(base.T(language, "cli.server.unreachable"))
	}
	return strings.TrimSuffix(proved.origin, "/-/guildbotics/api"), proved.token, nil
}

// Get reads a JSON view of the authenticated local API.
func (c *OwnerClient) Get(ctx context.Context, path string, value any) error {
	return c.get(ctx, path, value)
}

// Post submits one authenticated request with an optional JSON body.
func (c *OwnerClient) Post(ctx context.Context, path string, body, value any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return c.PostAndWait(ctx, path, body, value)
}

// PostAndWait lets the caller set the deadline for a long-running operation.
func (c *OwnerClient) PostAndWait(ctx context.Context, path string, body, value any) error {
	res, err := c.postJSON(ctx, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return err
	}
	var discard any
	if value == nil {
		value = &discard
	}
	return json.UnmarshalRead(res.Body, value)
}

func (c *OwnerClient) postJSON(ctx context.Context, path string, body any) (*http.Response, error) {
	if body == nil {
		return c.request(ctx, http.MethodPost, path, "", nil)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodPost, path, "application/json", bytes.NewReader(payload))
}

func stopAfter(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
