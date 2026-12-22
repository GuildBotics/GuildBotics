package hubcli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/clientrelease"
)

const publicHub = "https://github.com/GuildBotics/GuildBotics"
const preparedClients = "GUILDBOTICS_HUB_PREPARED_CLIENTS"
const hubTag = "GUILDBOTICS_HUB_RELEASE"

var publicTag = regexp.MustCompile(`^(stable|preview)/[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`)
var errInvalidRelease = errors.New("invalid public Hub release")

type publicManifest struct {
	Tag      string         `json:"tag"`
	Kind     string         `json:"kind"`
	SHA      string         `json:"sha"`
	History  []string       `json:"release_commits"`
	Required []string       `json:"required_commits"`
	Clients  []publicClient `json:"clients"`
}

type publicClient struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	Digest string `json:"sha256"`
}

func download(ctx context.Context, tag, name string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicHub+"/releases/download/"+strings.ReplaceAll(tag, "/", "%2F")+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("release download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("release download HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || int64(len(raw)) > limit {
		return nil, errInvalidRelease
	}
	return raw, nil
}

func manifestFor(ctx context.Context, tag, sha string) (publicManifest, error) {
	var m publicManifest
	if !publicTag.MatchString(tag) || !validCommit(sha) {
		return m, errInvalidRelease
	}
	raw, err := download(ctx, tag, "manifest.json", 8<<20)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, errors.Join(errInvalidRelease, base.ResponseDecodeError("", "manifest.json", err))
	}
	if m.SHA != sha || m.Tag != tag || !strings.HasPrefix(tag, m.Kind+"/") || len(m.History) == 0 || m.History[len(m.History)-1] != sha {
		return m, errInvalidRelease
	}
	// Match the clients this Hub distributes, independent of order or
	// additional platforms in newer releases.
	var required [len(protocol.ClientTargets)]publicClient
	for i, t := range protocol.ClientTargets {
		name := t.Artifact
		if strings.HasSuffix(t.Binary, ".exe") {
			name += ".exe"
		}
		for _, c := range m.Clients {
			if c.Target != t.Triple {
				continue
			}
			if c.Name != name || required[i].Target != "" {
				return m, errInvalidRelease
			}
			required[i] = c
		}
		if required[i].Target == "" {
			return m, errInvalidRelease
		}
	}
	m.Clients = required[:]
	return m, nil
}

func checkFailure(err error) string {
	if errors.Is(err, errInvalidRelease) {
		return "invalid"
	}
	return "offline"
}

func publicClients(ctx context.Context, data, tag, sha string) error {
	m, err := manifestFor(ctx, tag, sha)
	if err != nil {
		return err
	}
	version, err := clientrelease.Version(sha)
	if err != nil {
		return err
	}
	var binaries [len(protocol.ClientTargets)][]byte
	changed := false
	for i, t := range protocol.ClientTargets {
		name := m.Clients[i].Name
		digest := m.Clients[i].Digest
		binary, err := clientrelease.Load(data, version, t)
		if err != nil || protocol.ClientDigest(binary) != digest {
			changed = true
			binary, err = download(ctx, tag, name, 256<<20)
			if err != nil {
				return err
			}
			if protocol.ClientDigest(binary) != digest {
				return errInvalidRelease
			}
		}
		binaries[i] = binary
	}
	if !changed {
		return nil
	}
	return clientrelease.Publish(data, version, binaries)
}

func (h *hubUpdater) localHistory(ctx context.Context, head, running string, stage *string) (branvil.HubReleaseList, error) {
	var history branvil.HubReleaseList
	if _, err := h.git(ctx, "fetch", "origin", "main"); err != nil {
		return history, err
	}
	*stage = "releases"
	if err := h.cli(ctx, &history, "server", "hub-releases", "--checkout", h.checkout, "--since", head); err != nil {
		return history, err
	}
	var prepared any
	_ = h.cli(ctx, &prepared, "server", "hub-clients", "--checkout", h.checkout, "--sha", running)
	return history, nil
}

// Read refs and manifests only until the owner permits downloading source.
func (h *hubUpdater) publicHistory(ctx context.Context, running string, p base.HubPreferences) (history branvil.HubReleaseList, err error) {
	history.SinceOnMain = true
	check := &base.HubCheck{Channel: p.Channel, Checked: time.Now().UTC().Format(time.RFC3339), State: "current"}
	h.state.Check = check
	defer func() {
		if err != nil {
			check.State = checkFailure(err)
		}
		h.persist()
	}()
	refs, err := h.git(ctx, "ls-remote", "--refs", publicHub+".git", "refs/tags/stable/*", "refs/tags/preview/*")
	if err != nil {
		return history, err
	}
	tags := map[string]string{}
	var installed string
	for line := range strings.Lines(refs) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), "\trefs/tags/")
		if !publicTag.MatchString(ref) || !validCommit(sha) {
			continue
		}
		if sha == running {
			installed = ref
		}
		if p.Channel == "stable" && !strings.HasPrefix(ref, "stable/") {
			continue
		}
		if tags[sha] == "" || strings.HasPrefix(ref, "stable/") {
			tags[sha] = ref
		}
	}
	if installed != "" && !p.Paused {
		if root := h.settings[base.HomeEnv]; root != nil {
			version, _ := clientrelease.Version(running)
			if !clientrelease.Ready(filepath.Join(*root, "data"), version) {
				if err := publicClients(ctx, filepath.Join(*root, "data"), installed, running); err != nil {
					return history, err
				}
			}
		}
	}
	if len(tags) == 0 {
		check.State = "empty"
		return history, nil
	}
	past, err := h.git(ctx, "rev-list", running)
	if err != nil {
		return history, err
	}
	for sha := range strings.FieldsSeq(past) {
		delete(tags, sha)
	}
	if len(tags) == 0 {
		return history, nil
	}
	var latest publicManifest
	for sha, tag := range tags {
		if p.Until != "" && p.Until != running && p.Until != sha || slices.Contains(latest.History, sha) {
			continue
		}
		m, err := manifestFor(ctx, tag, sha)
		if err != nil {
			return history, err
		}
		if latest.SHA != "" && !slices.Contains(m.History, latest.SHA) {
			return history, errInvalidRelease
		}
		latest = m
	}
	if latest.SHA == "" {
		return history, errInvalidRelease
	}
	check.State, check.Tag, check.SHA = "available", latest.Tag, latest.SHA
	if p.Paused && (p.Until == "" || p.Until == running) {
		return history, nil
	}
	if _, err = h.git(ctx, "fetch", "--no-tags", publicHub+".git", "refs/tags/"+latest.Tag); err != nil {
		return history, err
	}
	fetched, err := h.git(ctx, "rev-parse", "FETCH_HEAD^{commit}")
	if err != nil || fetched != latest.SHA {
		return history, errInvalidRelease
	}
	commits, err := h.git(ctx, "rev-list", "--first-parent", fetched)
	if err != nil {
		return history, err
	}
	chain := strings.Fields(commits)
	start := slices.Index(chain, running)
	if start < 1 {
		return history, errInvalidRelease
	}
	h.required = map[string]bool{}
	for _, sha := range latest.Required {
		i := slices.Index(chain, sha)
		if i < 0 || !slices.Contains(latest.History, sha) {
			return history, errInvalidRelease
		}
		if i < start {
			h.required[sha] = true
		}
	}
	for _, sha := range chain[:start] {
		if h.required[sha] && tags[sha] == "" {
			return history, errInvalidRelease
		}
		if tag := tags[sha]; tag != "" && slices.Contains(latest.History, sha) {
			history.Releases = append(history.Releases, branvil.HubRelease{Name: tag, SHA: sha})
		}
	}
	return history, nil
}
