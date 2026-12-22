package branvil

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
)

const previewBaseline = "go/internal/hubcli/upgrade_path.go"

var errInvalidManifest = errors.New("invalid preview update history")

// Missing versions default to zero. Explicit null is not a version.
func manualVersion(raw string) (uint64, error) {
	var fields map[string]jsontext.Value
	if base.DecodeJSON([]byte(raw), &fields) != nil || fields == nil {
		return 0, errInvalidManifest
	}
	var version uint64
	if value, ok := fields["manual_update_version"]; ok && base.DecodeJSON(value, &version) != nil {
		return 0, errInvalidManifest
	}
	return version, nil
}

// A verification can cover several merges. Map each declaration to the
// earliest actual release containing it, once per release, oldest first.
func (a *App) previewHistory(ctx context.Context, repo *Repo, m *releaseMain, sha string) (previewManifest, error) {
	dir := a.Layout.RepoDir(repo.Path)
	git := func(args ...string) (string, error) { return a.git.runOK(ctx, dir, args...) }
	var result previewManifest
	base, err := git("log", "--first-parent", "--diff-filter=A", "--format=%H", "-1", sha, "--", previewBaseline)
	if err != nil {
		return result, err
	}
	base = strings.TrimSpace(base)
	if !oid(base) {
		return result, errInvalidManifest
	}
	result.Required = []string{}
	result.Manual = []previewStep{}
	changes, err := git("log", "--first-parent", "--format=%H", base+".."+sha, "--", "hub-required-runs")
	if err != nil {
		return result, err
	}
	declarations := strings.Fields(changes)
	tags := m.tags()
	start, end := slices.Index(m.history, base), slices.Index(m.history, sha)
	if end < 0 || start < end || len(tags[sha]) == 0 {
		return result, errInvalidManifest
	}
	pending := false
	for _, commit := range slices.Backward(m.history[end : start+1]) {
		if len(declarations) > 0 && declarations[len(declarations)-1] == commit {
			pending = true
			declarations = declarations[:len(declarations)-1]
		}
		if len(tags[commit]) == 0 {
			continue
		}
		result.Releases = append(result.Releases, commit)
		if pending {
			result.Required = append(result.Required, commit)
			pending = false
		}
	}
	if pending || len(declarations) > 0 {
		return result, errInvalidManifest
	}
	for _, f := range []struct {
		path, name string
		from       uint64
		dest       *previewFormat
	}{
		{"go/internal/branvil/store/schema.go", "SchemaVersion", 60, &result.Branvil},
		{"go/internal/base/files.go", "SharedRecordSchemaVersion", 6, &result.Shared},
		{"go/internal/base/local_schema.go", "LocalRecordSchemaVersion", 6, &result.Local},
	} {
		source, err := git("show", sha+":"+f.path)
		if err != nil {
			return result, err
		}
		for line := range strings.SplitSeq(source, "\n") {
			if raw, ok := strings.CutPrefix(line, "const "+f.name+" = "); ok {
				to, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
				if err != nil || to < f.from || f.dest.From != 0 {
					return result, errInvalidManifest
				}
				*f.dest = previewFormat{f.from, to}
			}
		}
		if f.dest.From == 0 {
			return result, errInvalidManifest
		}
	}
	updates, err := git("log", "--first-parent", "--reverse", "--format=%H", base+".."+sha, "--", "hub-update.json")
	if err != nil {
		return result, err
	}
	// The baseline can predate the first externally accessible instructions.
	// Read the versioned documents from the release tree, never a Hub URL.
	var version uint64
	for _, commit := range append([]string{base}, strings.Fields(updates)...) {
		raw, err := git("show", commit+":hub-update.json")
		if err != nil {
			return result, err
		}
		next, err := manualVersion(raw)
		if err != nil || next < version {
			return result, errInvalidManifest
		}
		if next == version {
			continue
		}
		version = next
		path := fmt.Sprintf("hub-updates/%d.md", version)
		doc, err := git("show", sha+":"+path)
		if err != nil || strings.TrimSpace(doc) == "" || containsHubLink(doc, a.BaseURL) {
			return result, errInvalidManifest
		}
		step := previewStep{Version: version}
		step.Instructions = a.upstream.github.web + "/" + repo.Upstream.Repository + "/blob/" + sha + "/" + path
		result.Manual = append(result.Manual, step)
	}
	return result, nil
}
