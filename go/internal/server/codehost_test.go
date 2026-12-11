package server

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/clientrelease"
)

// A runner's update reads the Hub's client release through Branvil's runner
// API, which asks the Hub as its host.
func TestTheRunnerHostServesTheHubsClientRelease(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	host := branvilOwner{data: data}
	windows := protocol.ClientTargets[0]
	serve := func(binary bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/runner/clients/"+windows.Triple, nil)
		r.Header.Set("X-Guildbotics-Language", "ja")
		host.RunnerClient(w, r, windows.Triple, binary)
		return w
	}
	var unavailable map[string]string
	if w := serve(false); w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &unavailable) != nil ||
		unavailable["message"] != base.T("ja", "cli.server.update_unavailable") {
		t.Fatalf("unpublished: %d %s", w.Code, w.Body)
	}
	if err := clientrelease.Publish(data, base.BuildVersion(), [2][]byte{[]byte("windows"), []byte("linux")}); err != nil {
		t.Fatal(err)
	}
	// The manifest the Hub's own /clients answers.
	want := map[string]string{"version": base.BuildVersion(), "target": windows.Triple, "sha256": protocol.ClientDigest([]byte("windows"))}
	var manifest map[string]string
	if w := serve(false); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &manifest) != nil || !maps.Equal(manifest, want) {
		t.Errorf("manifest: %d %s", w.Code, w.Body)
	}
	if w := serve(true); w.Code != http.StatusOK || w.Body.String() != "windows" {
		t.Errorf("binary: %d %s", w.Code, w.Body)
	}
}
