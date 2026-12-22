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

// Releases are newest first. The first required start caps this poll even
// if the corresponding tag has not yet been published.
func (h *hubUpdater) candidate(ctx context.Context, running string, releases []branvil.HubRelease) (*branvil.HubRelease, string, error) {
	from, err := h.versions(ctx, running)
	if err != nil {
		return nil, "", err
	}
	log, err := h.git(ctx, "log", "--first-parent", "--reverse", "--format=%H", running+".."+releases[0].SHA, "--", "hub-required-runs")
	if err != nil {
		return nil, "", err
	}
	var boundary, reason, missing string
	if commits := strings.Fields(log); len(commits) > 0 {
		boundary = commits[0]
		declarations, err := h.git(ctx, "show", boundary+":hub-required-runs")
		if err != nil {
			return nil, "", err
		}
		lines := strings.Split(declarations, "\n")
		reason = lines[len(lines)-1]
		missing = base.T(h.language, "cli.server.required_pending", "reason", reason)
	}
	for _, release := range releases {
		if boundary != "" && release.SHA != boundary {
			before, err := h.includes(ctx, boundary, release.SHA)
			if err != nil {
				return nil, "", err
			}
			if !before {
				continue
			}
		}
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
		if release.SHA != boundary {
			reason = ""
		}
		return &release, reason, nil
	}
	return nil, missing, nil
}
