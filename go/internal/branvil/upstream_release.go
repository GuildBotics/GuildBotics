package branvil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"guildbotics/go/internal/protocol"
)

type previewAsset struct {
	Name string
	Data []byte
}

type githubReleaseAsset struct {
	ID     int64
	Size   int64
	Name   string
	Digest string
	State  string
}

type githubRelease struct {
	ID         int64
	Tag        string `json:"tag_name"`
	Draft      bool
	Prerelease bool
	Body       string
	Assets     []githubReleaseAsset
}

var errPreviewConflict = errors.New("GitHub release content conflict")

func githubMissing(err error) bool {
	var e *githubError
	return errors.As(err, &e) && e.status == 404
}

// Reconcile the tag without ever moving an existing ref.
func (g *githubHost) previewTag(ctx context.Context, who upstreamUser, repo, tag, sha string, create bool) error {
	root := "/repos/" + repo + "/git/"
	ref := "tags/" + tag
	var got struct{ Object struct{ SHA, Type string } }
	err := g.send(ctx, http.MethodGet, who, root+"ref/"+githubEscape(ref, true), nil, &got)
	if create && githubMissing(err) {
		err = g.send(ctx, http.MethodPost, who, root+"refs", map[string]string{"ref": "refs/" + ref, "sha": sha}, &got)
	}
	if err != nil {
		return err
	}
	if got.Object.SHA != sha || got.Object.Type != "commit" {
		return errPreviewConflict
	}
	return nil
}

// Drafts are not returned by the published-release-by-tag endpoint.
func (g *githubHost) previewDraft(ctx context.Context, who upstreamUser, repo, tag, body string) (githubRelease, error) {
	path := "/repos/" + repo + "/releases"
	var release githubRelease
	for page := 1; ; page++ {
		var rows []githubRelease
		if err := g.send(ctx, http.MethodGet, who, fmt.Sprintf("%s?per_page=100&page=%d", path, page), nil, &rows); err != nil {
			return release, err
		}
		for _, item := range rows {
			if item.Tag == tag {
				if release.ID != 0 || item.ID <= 0 {
					return release, errPreviewConflict
				}
				release = item
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if release.ID == 0 {
		input := map[string]any{"tag_name": tag, "draft": true, "prerelease": strings.HasPrefix(tag, "preview/"), "body": body, "name": tag}
		if err := g.send(ctx, http.MethodPost, who, path, input, &release); err != nil {
			return release, err
		}
	}
	if release.ID <= 0 || release.Tag != tag || release.Prerelease != strings.HasPrefix(tag, "preview/") || release.Body != body {
		return release, errPreviewConflict
	}
	return release, nil
}

func (g *githubHost) uploadPreview(ctx context.Context, who upstreamUser, path string, asset previewAsset) error {
	// Do not send the installation credential to a URL from release metadata.
	host := strings.TrimSuffix(g.api, "/")
	if host == "https://api.github.com" {
		host = "https://uploads.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+path+"/assets?name="+url.QueryEscape(asset.Name), bytes.NewReader(asset.Data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+who.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	// Allow two minutes for setup and at least one second per 128 KiB.
	client := *g.http
	client.Timeout = 2*time.Minute + time.Duration(len(asset.Data)/(128<<10))*time.Second
	resp, err := client.Do(req)
	if err != nil {
		return &githubError{0, "GitHub upload interrupted"}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return githubFailure(resp, who.token)
	}
	return nil
}

func (r githubRelease) missing(assets []previewAsset) ([]previewAsset, error) {
	existing := map[string]githubReleaseAsset{}
	for _, item := range r.Assets {
		if _, ok := existing[item.Name]; ok {
			return nil, errPreviewConflict
		}
		existing[item.Name] = item
	}
	var missing []previewAsset
	for _, asset := range assets {
		item, ok := existing[asset.Name]
		delete(existing, asset.Name)
		switch {
		case !ok:
			missing = append(missing, asset)
		case r.Draft && item.State == "starter" && item.Size == 0 && item.ID > 0 && item.Digest == "":
			missing = append(missing, asset)
		case item.State != "uploaded" || item.Digest != "sha256:"+protocol.ClientDigest(asset.Data):
			return nil, errPreviewConflict
		}
	}
	if len(existing) > 0 || (!r.Draft && len(missing) > 0) {
		return nil, errPreviewConflict
	}
	return missing, nil
}

func (g *githubHost) publishPreview(ctx context.Context, who upstreamUser, repo, tag, sha, body string, assets []previewAsset, stage func(string) error) error {
	if err := g.previewTag(ctx, who, repo, tag, sha, true); err != nil {
		return err
	}
	if err := stage("assets"); err != nil {
		return err
	}
	draft, err := g.previewDraft(ctx, who, repo, tag, body)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/releases/%d", repo, draft.ID)
	missing, err := draft.missing(assets)
	if err != nil {
		return err
	}
	// Validate the entire draft before removing any incomplete uploads.
	for _, item := range draft.Assets {
		if item.State != "starter" {
			continue
		}
		resp, err := g.request(ctx, http.MethodDelete, who, fmt.Sprintf("/repos/%s/releases/assets/%d", repo, item.ID), "", nil)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusNoContent {
			err = githubFailure(resp, who.token)
		}
		resp.Body.Close()
		if err != nil {
			return err
		}
	}
	for _, asset := range missing {
		if err := g.uploadPreview(ctx, who, path, asset); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		var checked githubRelease
		if err := g.send(ctx, http.MethodGet, who, path, nil, &checked); err != nil {
			return err
		}
		if checked.ID != draft.ID || checked.Tag != tag || checked.Prerelease != strings.HasPrefix(tag, "preview/") || checked.Body != body {
			return errPreviewConflict
		}
		left, err := checked.missing(assets)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return &githubError{0, "GitHub assets not yet visible"}
		}
		draft = checked
	}
	if !draft.Draft {
		return nil
	}
	if err := stage("publish"); err != nil {
		return err
	}
	if err := g.previewTag(ctx, who, repo, tag, sha, true); err != nil {
		return err
	}
	var published githubRelease
	change := map[string]any{"draft": false, "prerelease": draft.Prerelease}
	if !draft.Prerelease {
		change["make_latest"] = "true"
	}
	if err := g.send(ctx, http.MethodPatch, who, path, change, &published); err != nil {
		return err
	}
	if published.ID != draft.ID || published.Tag != tag || published.Draft || published.Prerelease != strings.HasPrefix(tag, "preview/") || published.Body != body {
		return errPreviewConflict
	}
	_, err = published.missing(assets)
	return err
}

// Check GitHub's digests before enqueueing. On publication also hash the
// downloaded bytes before creating any remote ref.
func (g *githubHost) previewFiles(ctx context.Context, who upstreamUser, repo string, manifest *previewManifest, download bool) ([]previewAsset, error) {
	if err := g.previewTag(ctx, who, repo, manifest.Tag, manifest.SHA, false); err != nil {
		return nil, err
	}
	root := "/repos/" + repo + "/releases/"
	var release githubRelease
	if err := g.send(ctx, http.MethodGet, who, root+"tags/"+githubEscape(manifest.Tag, false), nil, &release); err != nil {
		return nil, err
	}
	if release.Draft || !release.Prerelease || release.Tag != manifest.Tag || len(release.Assets) != len(protocol.ClientTargets)+1 {
		return nil, errPreviewConflict
	}
	items := map[string]githubReleaseAsset{}
	for _, item := range release.Assets {
		if item.ID <= 0 || item.State != "uploaded" || items[item.Name].ID != 0 {
			return nil, errPreviewConflict
		}
		items[item.Name] = item
	}
	readAsset := func(item githubReleaseAsset, limit int64) ([]byte, error) {
		if item.ID == 0 {
			return nil, errPreviewConflict
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.api+root+fmt.Sprintf("assets/%d", item.ID), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+who.token)
		req.Header.Set("Accept", "application/octet-stream")
		client := *g.http
		client.Timeout = 2*time.Minute + time.Duration(limit/(128<<10))*time.Second
		resp, err := client.Do(req)
		if err != nil {
			return nil, &githubError{0, "GitHub download interrupted"}
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, githubFailure(resp, who.token)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return nil, &githubError{0, "GitHub download interrupted"}
		}
		if len(raw) == 0 || int64(len(raw)) > limit || item.Digest != "sha256:"+protocol.ClientDigest(raw) {
			return nil, errPreviewConflict
		}
		return raw, nil
	}
	raw, err := readAsset(items["manifest.json"], 8<<20)
	if err != nil {
		return nil, err
	}
	var source previewManifest
	if json.Unmarshal(raw, &source) != nil || len(source.Clients) != len(protocol.ClientTargets) {
		return nil, errInvalidManifest
	}
	manifest.Clients = source.Clients
	if !reflect.DeepEqual(*manifest, source) {
		return nil, errInvalidManifest
	}
	var assets []previewAsset
	for i, target := range protocol.ClientTargets {
		client := source.Clients[i]
		item := items[client.Name]
		if client.Target != target.Triple || client.Name != clientAssetName(target.Artifact, target.Binary) || len(client.SHA256) != 64 || item.Digest != "sha256:"+client.SHA256 {
			return nil, errPreviewConflict
		}
		if download {
			data, err := readAsset(item, 128<<20)
			if err != nil {
				return nil, err
			}
			assets = append(assets, previewAsset{client.Name, data})
		}
	}
	return assets, nil
}
