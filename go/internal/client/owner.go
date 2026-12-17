package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
)

const (
	proofTimeout   = 2 * time.Second
	requestTimeout = 10 * time.Second
)

type OwnerClient struct {
	http                    *http.Client
	origin, token, language string
}

func newHTTP() *http.Client {
	t := &http.Transport{DialContext: (&net.Dialer{Timeout: proofTimeout}).DialContext, DisableKeepAlives: true}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// connect verifies the port before giving it either credentials or language.
func connect(ctx context.Context, port int, token, language string) *OwnerClient {
	id, secret, ok := protocol.ParseToken(token)
	if !ok {
		return nil
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port) + "/-/guildbotics/api"
	client := newHTTP()
	ctx, cancel := context.WithTimeout(ctx, proofTimeout)
	defer cancel()
	nonce := hex.EncodeToString(randBytes())
	payload, _ := json.Marshal(map[string]string{"token_id": id, "nonce": nonce})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/local-api/proof", bytes.NewReader(payload))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil
	}
	var answer struct {
		Proof string `json:"proof"`
	}
	if json.UnmarshalRead(io.LimitReader(res.Body, 4096), &answer) != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(secret))
	expected := protocol.Proof(hex.EncodeToString(sum[:]), id, nonce)
	if subtle.ConstantTimeCompare([]byte(answer.Proof), []byte(expected)) != 1 {
		return nil
	}
	return &OwnerClient{client, origin, strings.TrimSpace(token), language}
}

func randBytes() []byte {
	var random [32]byte
	rand.Read(random[:])
	return random[:]
}

func (c *OwnerClient) request(ctx context.Context, method, path, kind string, body io.Reader) (*http.Response, error) {
	return c.workspaceRequest(ctx, method, path, kind, body, "")
}

func (c *OwnerClient) workspaceRequest(ctx context.Context, method, path, kind string, body io.Reader, workspace string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Guildbotics-Language", c.language)
	if workspace != "" {
		req.Header.Set("X-GuildBotics-Workspace", workspace)
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	return c.http.Do(req)
}

func checked(res *http.Response) error {
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	var answer struct {
		Message string `json:"message"`
	}
	if json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &answer) == nil && strings.TrimSpace(answer.Message) != "" {
		return errors.New(answer.Message)
	}
	return errors.New("HTTP " + res.Status)
}

func (c *OwnerClient) get(ctx context.Context, path string, value any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := c.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return err
	}
	return json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), value)
}

// MachineRevoked stops a service even when authorization fails during the update check.
type MachineRevoked struct{ message string }

func (e *MachineRevoked) Error() string { return e.message }

func (c *OwnerClient) health(ctx context.Context, value any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	failed := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New(base.T(c.language, "cli.server.health_timeout"))
		}
		return errors.New(base.T(c.language, "cli.server.health_failed", "reason", err.Error()))
	}
	res, err := c.request(ctx, http.MethodGet, "/health", "", nil)
	if err != nil {
		return failed(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized && strings.HasSuffix(c.origin, "/api/v1/runner") {
		return &MachineRevoked{base.T(c.language, "cli.server.machine_revoked")}
	}
	if err := checked(res); err != nil {
		reason := res.Status
		if err.Error() != "HTTP "+res.Status {
			reason += " (" + err.Error() + ")"
		}
		return errors.New(base.T(c.language, "cli.server.health_http_error", "reason", reason))
	}
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), value); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return failed(err)
		}
		return base.ResponseDecodeError(c.language, "Hub GET /health", err)
	}
	return nil
}

func cliServer(ctx context.Context, data, language string, env Environment) (*OwnerClient, bool, error) {
	return resolveServer(ctx, data, language, env, false)
}

func resolveServer(ctx context.Context, data, language string, env Environment, localOnly bool) (*OwnerClient, bool, error) {
	running, err := protocol.Running(data, language)
	if err != nil {
		return nil, false, err
	}
	unavailable := errors.New(base.T(language, "cli.server.unreachable"))
	if running != nil {
		owner, err := ConnectLocal(ctx, data, running.Port, language)
		if err != nil {
			return nil, true, err
		}
		if owner != nil {
			return owner, true, nil
		}
		return nil, true, unavailable
	}
	if localOnly {
		return nil, false, unavailable
	}
	port, err := protocol.ParsePort(env.get(protocol.PortEnv), language)
	if err != nil {
		return nil, false, err
	}
	client, err := consentClient(ctx, data, port, language, "cli.server.role_missing", func() (string, bool, error) {
		return keychain.OS("guildbotics-server", fmt.Sprintf("127.0.0.1:%d", port)).Read()
	})
	return client, false, err
}

// consentClient is the forwarded Hub's API with the CLI's consent
// credential; without one, missing is the key that names the role the
// caller needs.
func consentClient(ctx context.Context, data string, port int, language, missing string, read func() (string, bool, error)) (*OwnerClient, error) {
	token, found, err := read()
	if errors.Is(err, keychain.ErrLocked) {
		return nil, errors.New(base.T(language, "cli.server.keychain_locked"))
	}
	if err == nil && !found {
		// The Hub's machine keeps the owner's token in its data instead, even
		// while the Hub is stopped; elsewhere only the owner and member roles
		// keep this credential.
		_, err := os.Stat(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New(base.T(language, missing))
		}
	}
	if err == nil {
		if client := connect(ctx, port, token, language); client != nil {
			return client, nil
		}
	}
	return nil, errors.New(base.T(language, "cli.server.unreachable"))
}

func callerPath(path, home, cwd string) (string, error) {
	path = base.ExpandHome(path, home)
	if !filepath.IsAbs(path) {
		if cwd == "" {
			return "", errors.New("current directory is unavailable")
		}
		path = cwd + string(filepath.Separator) + path
	}
	// Check before resolving dot segments so an existing file cannot be
	// traversed with a subsequent parent component.
	if real, err := base.Canonicalize(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return real, err
	}
	for remaining, prefix := path, ""; remaining != ""; {
		i := strings.IndexAny(remaining, "/"+string(filepath.Separator))
		var part string
		if i < 0 {
			part, remaining = remaining, ""
		} else {
			part, remaining = remaining[:i], remaining[i+1:]
		}
		if part == ".." && prefix != "" {
			if info, err := os.Stat(prefix); err == nil && !info.IsDir() {
				return "", syscall.ENOTDIR
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		prefix += part + string(filepath.Separator)
	}
	return base.ResolvedPath(path)
}
