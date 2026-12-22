package hubcli

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
)

const upgradeSource = "go/internal/hubcli/upgrade_path.go"

var formats = [...]struct{ key, path, name string }{
	{"branvil", schemaSource, "SchemaVersion"},
	{"shared", "go/internal/base/files.go", "SharedRecordSchemaVersion"},
	{"local", "go/internal/base/local_schema.go", "LocalRecordSchemaVersion"},
}

type versions [len(formats)]uint64

// Read the same ordered registrations checked by check-schema-raise.py.
// Never execute code from a candidate to determine its eligibility.
var conversion = regexp.MustCompile(`(?m)^\t\{"(branvil|shared|local)", ([0-9]+), ([A-Za-z_]\w*)\},$`)

func missingConversion(path string, from, to versions) string {
	for _, step := range conversion.FindAllStringSubmatch(path, -1) {
		for i, f := range formats {
			if step[1] == f.key && step[3] != "nil" && from[i] < to[i] && step[2] == strconv.FormatUint(from[i]+1, 10) {
				from[i]++
			}
		}
	}
	for i, f := range formats {
		if from[i] != to[i] {
			return fmt.Sprintf("%s %d → %d", f.key, from[i], min(from[i]+1, to[i]))
		}
	}
	return ""
}

func (h *hubUpdater) versions(ctx context.Context, sha string) (versions, error) {
	var v versions
	for i, f := range formats {
		source, err := h.git(ctx, "show", sha+":"+f.path)
		if err != nil {
			return v, err
		}
		v[i], err = schemaVersion(source, f.name)
		if err != nil {
			return v, err
		}
	}
	return v, nil
}

// Verification can batch several declarations into a later release.
// Compare released snapshots, keeping all reasons since the running build.
func (h *hubUpdater) requiredStart(ctx context.Context, running, target string) (string, error) {
	diff, err := h.git(ctx, "diff", "--no-color", "--no-ext-diff", "--text", "--no-textconv", "--unified=0", running, target, "--", "hub-required-runs")
	if err != nil {
		return "", err
	}
	var reasons []string
	inHunk := false
	for line := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(line, "@@ ") {
			inHunk = true
		}
		if inHunk && strings.HasPrefix(line, "+") {
			reasons = append(reasons, strings.TrimSpace(line[1:]))
		}
	}
	return strings.Join(reasons, " / "), nil
}

// Releases are newest first. Only a fresh one-shot request for the
// failed build itself can retry it. Never move the checkout backwards.
func (h *hubUpdater) eligibleReleases(releases []branvil.HubRelease, prefs base.HubPreferences) []branvil.HubRelease {
	if h.state.Result != "failed" && h.state.Result != "updating" {
		return releases
	}
	for i, r := range releases {
		if r.SHA != h.state.Attempt {
			continue
		}
		if prefs.Paused && prefs.Until == r.SHA && prefs.Request != "" && prefs.Request != h.state.Request {
			return releases[i : i+1]
		}
		if i == 0 {
			return nil
		}
		// The first successor inherits a mandatory start, even when
		// only the manifest declares it.
		for _, skipped := range releases[i:] {
			if h.required[skipped.SHA] {
				return releases[i-1 : i]
			}
		}
		return releases[:i]
	}
	return releases
}

func (h *hubUpdater) candidate(ctx context.Context, running string, releases []branvil.HubRelease) (*branvil.HubRelease, string, error) {
	from, err := h.versions(ctx, running)
	if err != nil {
		return nil, "", err
	}
	var reason, missing string
	for i := len(releases) - 1; i >= 0; i-- {
		reason, err = h.requiredStart(ctx, running, releases[i].SHA)
		if err != nil {
			return nil, "", err
		}
		if reason != "" || h.required[releases[i].SHA] {
			releases = releases[i:]
			break
		}
	}
	for i, release := range releases {
		to, err := h.versions(ctx, release.SHA)
		if err != nil {
			return nil, "", err
		}
		path, err := h.git(ctx, "show", release.SHA+":"+upgradeSource)
		if err != nil {
			return nil, "", err
		}
		if gap := missingConversion(path, from, to); gap != "" {
			missing = gap
			continue
		}
		if release.Name == "" {
			return nil, "", fmt.Errorf("invalid release name")
		}
		if i != 0 {
			reason = ""
		}
		return &release, reason, nil
	}
	return nil, missing, nil
}
