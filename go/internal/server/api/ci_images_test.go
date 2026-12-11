package api_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

const ciImagesPath = api.Prefix + "/intelligences/agent-environment/ci-images"

// codeHost is the embedded code host as the server attaches it: its
// handler, and the service behind it.
type codeHost struct {
	http.Handler
	*branvil.Service
}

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
	s := branviltest.Start(t, data, &branvil.MemoryVault{})
	f.API.AttachCodeHost(codeHost{s.Service.Handler(), s.Service})
	state := f.Call(t, "POST", ciImagesPath+"/state", map[string]any{})
	if body := state.JSON(t); state.Status != http.StatusOK || body["operation"] != nil {
		t.Errorf("state: %d %s", state.Status, state.Body)
	} else if _, ok := body["images"].(map[string]any); !ok {
		t.Errorf("state: %s", state.Body)
	}
	refused := f.Call(t, "POST", ciImagesPath, map[string]any{"path": "relative.tar"})
	body := refused.JSON(t)
	message, _ := body["message"].(string)
	if refused.Status != http.StatusBadRequest || body["code"] != "branvil" ||
		!strings.Contains(message, "absolute path") || strings.Contains(message, "%{") {
		t.Errorf("refused: %d %s", refused.Status, refused.Body)
	}
}
