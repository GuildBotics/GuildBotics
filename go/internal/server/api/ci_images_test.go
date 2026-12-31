package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

const ciImagesPath = api.Prefix + "/intelligences/agent-environment/ci-images"

// The owner's CI image routes act on the code host as its owner, and say
// why when the code host is stopped or refuses.
func TestCIImageRoutesActAsTheBranvilOwnerAndExplainRefusals(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true})
	stopped := f.Call(t, "POST", ciImagesPath+"/state", map[string]any{})
	if body := stopped.JSON(t); stopped.Status != http.StatusBadRequest || body["code"] != "branvil" ||
		body["message"] != base.T("en", "integrations.branvil.api.stopped") {
		t.Errorf("stopped: %d %s", stopped.Status, stopped.Body)
	}
	data := filepath.Join(t.TempDir(), "data")
	branviltest.Initialize(t, data, "owner1")
	host := server.Branvil(data, branviltest.GitPath(t), &branvil.MemoryVault{}, nil, nil)
	embedded, err := host.Prepare(t.Context(), f.Auth, f.Root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(embedded.Close)
	f.API.AttachCodeHost(embedded)
	state := f.Call(t, "POST", ciImagesPath+"/state", map[string]any{})
	if body := state.JSON(t); state.Status != http.StatusOK || body["operation"] != nil {
		t.Errorf("state: %d %s", state.Status, state.Body)
	} else if _, ok := body["images"].(map[string]any); !ok {
		t.Errorf("state: %s", state.Body)
	}
	archive, architecture := branviltest.ForeignArchive(t)
	links := t.TempDir()
	for name, target := range map[string]string{"file.tar": archive, "folder": filepath.Dir(archive)} {
		if err := os.Symlink(target, filepath.Join(links, name)); err != nil {
			t.Skipf("cannot create the fixture link: %v", err)
		}
	}
	for path, reason := range map[string]string{
		"relative.tar":                                         "absolute path",
		filepath.Dir(archive):                                  "regular file",
		filepath.Join(links, "file.tar"):                       "real path",
		filepath.Join(links, "folder", filepath.Base(archive)): "real path",
	} {
		refused := f.Call(t, "POST", ciImagesPath, map[string]any{"path": path})
		body := refused.JSON(t)
		message, _ := body["message"].(string)
		if refused.Status != http.StatusBadRequest || body["code"] != "branvil" ||
			!strings.Contains(message, reason) || strings.Contains(message, "%{") {
			t.Errorf("%s refused: %d %s", path, refused.Status, refused.Body)
		}
	}
	if catalog, err := cifile.ListImages(data); err != nil || len(catalog) != 0 {
		t.Errorf("catalog after refusals: %v %v", catalog, err)
	}
	load := f.Call(t, "POST", ciImagesPath, map[string]any{"path": archive})
	if load.Status != http.StatusOK {
		t.Fatalf("load: %d %s", load.Status, load.Body)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		state := f.Call(t, "POST", ciImagesPath+"/state", map[string]any{})
		operation := branviltest.J{V: state.JSON(t)}.At("operation")
		if state.Status == http.StatusOK && operation.S("state") == "succeeded" {
			break
		}
		if state.Status != http.StatusOK || operation.S("state") != "running" || time.Now().After(deadline) {
			t.Fatalf("state: %d %s", state.Status, state.Body)
		}
	}
	catalog, err := cifile.ListImages(data)
	if err != nil || len(catalog) != 1 || len(catalog[0].Images) != 1 ||
		catalog[0].Images[0].Reference != "test/image:dev" || catalog[0].Images[0].Architecture != architecture {
		t.Errorf("catalog %v %v", catalog, err)
	}
}
