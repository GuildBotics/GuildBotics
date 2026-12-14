package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/workspace"
)

// gitKeychain is the keychain service of this machine's owner tokens of
// the code hosts, one item per origin. The member client never sees them.
const gitKeychain = "GuildBotics/branvil-git"

// GitCredentialInput is what Git asked of the credential helper: only its
// origin, built from a safe protocol and host. Passwords and other fields
// are discarded while reading.
type GitCredentialInput struct{ origin string }

// ReadGitCredential reads Git's credential request up to its blank line.
func ReadGitCredential(r io.Reader) (GitCredentialInput, error) {
	fields := map[string]string{}
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		text := strings.TrimRight(strings.TrimSuffix(base.UTF8Lossy(line), "\n"), "\r")
		if text == "" {
			if err != nil && !errors.Is(err, io.EOF) {
				return GitCredentialInput{}, err
			}
			break
		}
		if name, value, ok := strings.Cut(text, "="); ok && (name == "protocol" || name == "host") {
			fields[name] = value
		}
		if err != nil {
			break
		}
	}
	protocol, host := fields["protocol"], fields["host"]
	// The fields are untrusted: never echo a userinfo or a control sequence
	// that poses as the remote's host.
	safe := protocol != "" && host != "" &&
		!strings.ContainsFunc(protocol, func(r rune) bool { return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') }) &&
		!strings.ContainsFunc(host, func(r rune) bool {
			return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune(".:_-[]", r))
		})
	if !safe {
		return GitCredentialInput{}, nil
	}
	return GitCredentialInput{protocol + "://" + host}, nil
}

// NeedsHub is whether answering action needs this machine's server.
func (i GitCredentialInput) NeedsHub(action string) bool { return action == "get" && i.origin != "" }

// Replay is the request again, as a resumed helper reads it.
func (i GitCredentialInput) Replay() string {
	protocol, host, ok := strings.Cut(i.origin, "://")
	if !ok {
		return "\n"
	}
	return "protocol=" + protocol + "\nhost=" + host + "\n\n"
}

// AnswerGitCredential answers Git's get with the credential lookup finds
// for the origin. An origin this machine serves no service at is left to
// the next helper; a failure ends Git's search.
func AnswerGitCredential(action string, input GitCredentialInput, stdout, stderr io.Writer, language string, lookup func(origin string) (*base.GitCredential, error)) error {
	if action != "get" {
		return nil
	}
	credential, err := lookup(input.origin)
	switch {
	case err != nil:
		message := base.T(language, "integrations.branvil.owner_git.unavailable", "reason", err.Error())
		if service, ok := errors.AsType[*base.ServiceError](err); ok {
			var args []string
			for k, v := range service.Args() {
				args = append(args, k, v)
			}
			message = base.T(language, service.Key(), args...)
		}
		if _, err := io.WriteString(stderr, message+"\n"); err != nil {
			return err
		}
		_, err = io.WriteString(stdout, "quit=1\n")
		return err
	case credential == nil:
		_, err = io.WriteString(stderr, base.T(language, "cli.git_credential.not_served", "origin", input.origin)+"\n")
	default:
		_, err = io.WriteString(stdout, "username="+credential.Username()+"\npassword="+credential.Password()+"\n")
	}
	return err
}

// HubCredential shares the runner's service tool environment.
func HubCredential(root, language, name string, lookup base.LookupEnv, lookPath func(string) (string, error)) keychain.HubCredential {
	program, _ := lookPath("systemd-creds")
	dir, _ := lookup("CREDENTIALS_DIRECTORY")
	return keychain.HubCredential{Root: root, Language: language, Name: name, Program: program, Directory: dir, Env: childEnv(lookup)}
}

// RunGitCredential is `guildbotics git-credential <action>`: Git's
// credential helper for the code hosts this machine serves.
func RunGitCredential(ctx context.Context, action string, input GitCredentialInput, stdout, stderr io.Writer, env Environment, hubLookPath func(string) (string, error)) error {
	language := language(ctx, env.Lookup)
	return AnswerGitCredential(action, input, stdout, stderr, language, func(origin string) (*base.GitCredential, error) {
		if origin == "" {
			return nil, nil
		}
		data, err := base.DataDir(env.Lookup)
		if err != nil {
			return nil, err
		}
		var read func() (string, bool, error)
		var keep func(string) error
		if hubLookPath != nil {
			c := HubCredential(filepath.Dir(data), language, keychain.Git, env.Lookup, hubLookPath)
			var tokens map[string]string
			read = func() (string, bool, error) {
				var err error
				tokens, err = c.GitTokens(tokens != nil)
				value, found := tokens[origin]
				return value, found, err
			}
			keep = func(value string) error { tokens[origin] = value; return c.SaveGitTokens(tokens) }
		} else {
			item := keychain.OS(gitKeychain, origin)
			read, keep = item.Read, item.Set
		}
		return acquire(ctx, gitHTTP(), origin, data, read, keep, func() (*base.GitCredential, error) {
			owner, _, err := resolveServer(ctx, data, language, env, hubLookPath != nil)
			if err != nil {
				return nil, err
			}
			device, err := workspace.EnsureDeviceIdentity(data, workspace.MachineName(env.Lookup), time.Now())
			if err != nil {
				return nil, err
			}
			return owner.issueGitCredential(ctx, origin, device)
		})
	})
}

func gitHTTP() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       15 * time.Second,
	}
}

func (c *OwnerClient) issueGitCredential(ctx context.Context, origin string, device workspace.DeviceIdentity) (*base.GitCredential, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	body, err := json.Marshal(map[string]string{"origin": origin, "device_id": device.DeviceID, "display_name": device.DisplayName})
	if err != nil {
		return nil, err
	}
	res, err := c.request(ctx, http.MethodPost, "/git-credentials", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return nil, err
	}
	var answer *struct {
		Username *string `json:"username"`
		Password *string `json:"password"`
	}
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &answer); err != nil {
		return nil, base.ResponseDecodeError(c.language, "Hub POST /git-credentials", err)
	}
	if answer == nil {
		return nil, nil
	}
	if answer.Username == nil || answer.Password == nil {
		return nil, invalidCodeHost()
	}
	credential := base.NewGitCredential(*answer.Username, *answer.Password)
	return &credential, nil
}

func invalidCodeHost() error {
	return base.ServiceDiagnostic(base.ServiceFailure, "integrations.branvil.api.invalid", nil)
}

// acquire is the origin's owner token from the keychain while the code
// host still takes it, or else one issue makes; concurrent misses issue
// once.
func acquire(ctx context.Context, client *http.Client, origin, data string, read func() (string, bool, error), keep func(string) error, issue func() (*base.GitCredential, error)) (*base.GitCredential, error) {
	cached := func() (*base.GitCredential, error) {
		token, found, err := read()
		if err != nil || !found || token == "" {
			return nil, err
		}
		name, err := codeHostOwner(ctx, client, origin, token)
		if err != nil || name == "" {
			return nil, err
		}
		credential := base.NewGitCredential(name, token)
		return &credential, nil
	}
	if credential, err := cached(); err != nil || credential != nil {
		return credential, err
	}
	lock, err := base.HoldLock(filepath.Join(data, "run", "branvil-git.lock"), time.Minute)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if credential, err := cached(); err != nil || credential != nil {
		return credential, err
	}
	credential, err := issue()
	if err != nil || credential == nil {
		return nil, err
	}
	for _, value := range []string{credential.Username(), credential.Password()} {
		if value == "" || strings.ContainsAny(value, "\r\n") {
			return nil, invalidCodeHost()
		}
	}
	if err := keep(credential.Password()); err != nil {
		return nil, err
	}
	return credential, nil
}

// codeHostOwner is the owner's name the token authenticates as at origin;
// "" for a token the code host no longer takes or not the owner's.
func codeHostOwner(ctx context.Context, client *http.Client, origin, token string) (string, error) {
	unreachable := func(err error) error {
		key := "integrations.branvil.api.unreachable"
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			key = "integrations.branvil.api.timeout"
		}
		return base.ServiceDiagnostic(base.ServiceFailure, key, map[string]string{"base_url": origin})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/v1/me", nil)
	if err != nil {
		return "", unreachable(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(req)
	if err != nil {
		return "", unreachable(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return "", nil
	}
	var answer struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", invalidCodeHost()
	}
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &answer); err != nil {
		if isTimeout(err) {
			return "", unreachable(err)
		}
		return "", base.ServiceDiagnostic(base.ServiceFailure, base.ResponseDecodeKey,
			map[string]string{"source": "Branvil GET /api/v1/me", "reason": base.DecodeReason("", err)})
	}
	if answer.Kind != "owner" || answer.Name == "" || strings.ContainsAny(answer.Name, "\r\n") {
		return "", nil
	}
	return answer.Name, nil
}

func isTimeout(err error) bool {
	timeout, ok := errors.AsType[interface {
		error
		Timeout() bool
	}](err)
	return ok && timeout.Timeout()
}
