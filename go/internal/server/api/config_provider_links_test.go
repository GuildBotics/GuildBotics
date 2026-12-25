package api_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

// A model provider is defined by the workspace's own files. One a link leads
// to, inside or outside, is adopted neither by the list of providers nor by
// the check of their keys; both say which link to replace. A link to nothing
// is not taken for a provider that was not added.
func TestModelProvidersAreNotReadThroughLinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	const definition = "label: Linked label\napi_key_env: LINKED_API_KEY\n"
	for _, linked := range []struct{ link, target string }{
		{"models", "<outside>"},
		{"models/linked", "<outside>/linked"},
		{"models/linked/default.yml", "<outside>/linked/default.yml"},
		{"models/linked", "own"},
		{"models/linked", "<models>/own"},
		{"models/linked/default.yml", "../own/default.yml"},
		{"models/linked/default.yml", "nowhere.yml"},
		{"models/openai", "<outside>/linked"}, // in the place of a bundled one
	} {
		t.Run(linked.link+" to "+linked.target, func(t *testing.T) {
			t.Parallel()
			f := newSetupFixture(t, servertest.Options{})
			f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "synthetic-model-key"}})
			outside, models := filepath.Join(f.Root, "outside"), filepath.Join(f.config(), "intelligences", "models")
			replaceFixtureFile(t, filepath.Join(outside, "linked", "default.yml"), definition)
			replaceFixtureFile(t, filepath.Join(models, "own", "default.yml"), definition)
			link := filepath.Join(f.config(), "intelligences", filepath.FromSlash(linked.link))
			target := strings.NewReplacer("<outside>", outside, "<models>", models).Replace(linked.target)
			if err := errors.Join(os.RemoveAll(link), os.MkdirAll(filepath.Dir(link), 0o755), os.Symlink(target, link)); err != nil {
				t.Fatal(err)
			}
			before := fixtureFiles(t, f.config(), outside)

			status := f.Call(t, "GET", api.Prefix+"/intelligences/model-providers", nil)
			if answer := status.JSON(t); !refusesLink(status.Status, answer, link) {
				t.Errorf("the providers: %d %s", status.Status, status.Body)
			}
			checks := f.request(t, "POST", "/verify", nil, 200)
			if body := string(checks.Body); strings.Contains(body, "LINKED_API_KEY") || !strings.Contains(body, link) {
				t.Errorf("the checks: %s", body)
			}
			if after := fixtureFiles(t, f.config(), outside); !maps.Equal(before, after) {
				t.Errorf("%v became %v", before, after)
			}
		})
	}
}

// The workspace's own definition and the bundled ones are listed as before,
// also where the whole .guildbotics is kept on another disk.
func TestModelProvidersOfAWorkspaceKeptOnAnotherDiskAreListed(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "synthetic-model-key"}})
	area, disk := filepath.Join(f.Workspace(), ".guildbotics"), filepath.Join(f.Root, "disk")
	if err := errors.Join(os.Rename(area, disk), os.Symlink(disk, area)); err != nil {
		t.Fatal(err)
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "models", "own", "default.yml"), "label: Own label\napi_key_env: OWN_API_KEY\n")
	rows := f.request(t, "GET", "/intelligences/model-providers", nil, http.StatusOK)
	for _, want := range []string{"Own label", "OWN_API_KEY", "OPENAI_API_KEY"} {
		if !strings.Contains(string(rows.Body), want) {
			t.Errorf("%s is not listed: %s", want, rows.Body)
		}
	}
	checks := f.result(t, "POST", "/verify", nil, 200)
	if !slices.ContainsFunc(checks["checks"].([]any), func(row any) bool { return strings.Contains(fmt.Sprint(row), "OPENAI_API_KEY") }) {
		t.Errorf("the checks: %v", checks)
	}
}
