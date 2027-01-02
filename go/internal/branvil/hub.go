package branvil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// HubRepository returns the repository named by a checkout's origin on this
// Hub. It never uses the checkout's origin as the destination of a request.
func HubRepository(origin, hub string) (string, error) {
	target, err := localHub(hub)
	if err != nil {
		return "", err
	}
	u, err := base.ParseURL(strings.TrimSpace(origin))
	if err != nil || !u.SameOrigin(target) || u.Username() != "" || u.Password() != "" {
		return "", errors.New("origin does not name this Hub")
	}
	_, query := u.Query()
	_, fragment := u.Fragment()
	if query || fragment {
		return "", errors.New("origin does not name this Hub")
	}
	prefix := strings.TrimRight(target.Path(), "/") + "/git/"
	path, found := strings.CutPrefix(u.Path(), prefix)
	if !found {
		return "", errors.New("origin does not name this Hub")
	}
	repo := strings.TrimSuffix(path, ".git")
	return repo, validateHubRepo(repo)
}

func localHub(hub string) (*base.URL, error) {
	u, err := base.ParseURL(hub)
	if err != nil || (u.Scheme() != "http" && u.Scheme() != "https") ||
		!net.ParseIP(strings.Trim(u.Host(), "[]")).IsLoopback() ||
		u.Username() != "" || u.Password() != "" {
		return nil, errors.New("invalid local Hub URL")
	}
	_, query := u.Query()
	_, fragment := u.Fragment()
	if query || fragment {
		return nil, errors.New("invalid local Hub URL")
	}
	return u, nil
}

func validateHubRepo(repo string) error {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return errors.New("invalid repository")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, func(c rune) bool {
			return !asciiAlnum(c) && !strings.ContainsRune("._-", c)
		}) {
			return errors.New("invalid repository")
		}
	}
	return nil
}

func asciiAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// ErrHubUnavailable is a Hub that did not take a request: nothing connected,
// or it refused the request unprocessed.
var ErrHubUnavailable = errors.New("the Hub is unavailable")

type transientHubError struct {
	error
	// untaken is false when the Hub may have processed the request.
	untaken bool
}

func (e transientHubError) Is(target error) bool { return e.untaken && target == ErrHubUnavailable }

func hubRequest(ctx context.Context, method, hub, token, path string, body any, timeout time.Duration) (*http.Response, error) {
	u, err := localHub(hub)
	if err != nil {
		return nil, err
	}
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(mustJSON(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(u.String(), "/")+APIPrefix+path, payload)
	if err != nil {
		return nil, errors.New("cannot build the Hub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		network, ok := errors.AsType[*net.OpError](err)
		return nil, transientHubError{errors.New("cannot reach the Hub"), ok && network.Op == "dial"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		err := fmt.Errorf("GuildBotics HTTP %d", resp.StatusCode)
		switch resp.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return nil, transientHubError{err, resp.StatusCode == http.StatusServiceUnavailable}
		}
		return nil, err
	}
	return resp, nil
}

func hubJSON(ctx context.Context, hub, token, path string, value any) error {
	resp, err := hubRequest(ctx, http.MethodGet, hub, token, path, nil, 10*time.Second)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(value); err != nil {
		endpoint, _, _ := strings.Cut(path, "?")
		failure := base.ResponseDecodeError("", "Hub GET "+endpoint, err)
		if _, network := errors.AsType[net.Error](err); network || errors.Is(err, io.ErrUnexpectedEOF) {
			return transientHubError{failure, false}
		}
		return failure
	}
	return nil
}

// HubRelease names a release of the default branch.
type HubRelease struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// HubReleaseList is the releases newer than the requested commit.
type HubReleaseList struct {
	SinceOnMain bool         `json:"since_on_main"`
	Releases    []HubRelease `json:"releases"`
}

// HubReleases reads releases from the local Hub for the explicit repo or
// the checkout origin when repo is empty.
func HubReleases(ctx context.Context, hub, token, repo, origin, since string) (HubReleaseList, error) {
	if repo == "" {
		derived, err := HubRepository(origin, hub)
		if err != nil {
			return HubReleaseList{}, err
		}
		repo = derived
	}
	if err := validateHubRepo(repo); err != nil {
		return HubReleaseList{}, err
	}
	if !oid(since) {
		return HubReleaseList{}, errors.New("invalid commit SHA")
	}
	var list HubReleaseList
	path := "/repos/" + url.PathEscape(repo) + "/releases?since=" + since
	for attempt := 0; ; attempt++ {
		err := hubJSON(ctx, hub, token, path, &list)
		if err == nil {
			break
		}
		if _, transient := errors.AsType[transientHubError](err); !transient || attempt == 3 {
			return HubReleaseList{}, err
		}
		select {
		case <-ctx.Done():
			return HubReleaseList{}, ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	if list.Releases == nil {
		return HubReleaseList{}, errors.New("releases missing")
	}
	for _, release := range list.Releases {
		if !oid(release.SHA) || release.Name == "" {
			return HubReleaseList{}, errors.New("invalid release")
		}
	}
	return list, nil
}

// RequestBackup asks the live Hub to back up its code host under dest.
func RequestBackup(ctx context.Context, hub, token, dest string, withoutCI, link bool) error {
	input := backupInput{To: dest, WithoutCIFiles: withoutCI, LinkCIArtifacts: link}
	resp, err := hubRequest(ctx, http.MethodPost, hub, token, "/admin/backup", input, time.Hour)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

// RequestNotice hands the live Hub a notice about itself, whose first line is
// the title, to keep and to send to the webhook unless that has it already.
// It fails with ErrHubUnavailable when the Hub did not take it, and with a
// WebhookProblem when the webhook did not. After any other failure the Hub may
// have sent it, so only the Hub may be asked again.
func RequestNotice(ctx context.Context, hub, token, key, message string, sent bool) error {
	title, body, _ := strings.Cut(message, "\n")
	// Longer than the Hub itself waits for the webhook.
	resp, err := hubRequest(ctx, http.MethodPost, hub, token, "/admin/notices", hubNotice{key, title, body, sent}, time.Minute)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result hubNoticeResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return base.ResponseDecodeError("", "Hub POST /admin/notices", err)
	}
	if result.Problem != "" {
		return WebhookProblem(result.Problem)
	}
	return nil
}

// WebhookProblem is why the webhook did not get a notice that the Hub keeps.
type WebhookProblem string

func (p WebhookProblem) Error() string { return string(p) }

// HubNotify sends a notice, while there is no live Hub to keep it, using the
// same scoped webhook as the code host.
func HubNotify(ctx context.Context, vault Vault, data, message string) (bool, error) {
	secrets := NewSecrets(vault, data)
	return deliverConfiguredWebhook(ctx, secrets, webhookClient(10*time.Second), message)
}
