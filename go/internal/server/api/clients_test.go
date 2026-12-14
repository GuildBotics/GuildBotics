package api_test

import (
	"net/http"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/clientrelease"
	"guildbotics/go/internal/server/servertest"
)

func TestConsentDownloadsOnlyTheRunningBuildsVerifiedClient(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	cookie, _ := sessionOf(t, f)
	windows := protocol.ClientTargets[0]
	get := func(path string, headers ...string) servertest.Response {
		return f.Do(t, f.Request(t, "GET", api.Prefix+"/clients/"+path, nil, append([]string{"X-Guildbotics-Language", "ja"}, headers...)...))
	}
	unavailable := get(windows.Triple, "Cookie", cookie)
	if unavailable.Status != http.StatusServiceUnavailable || unavailable.JSON(t)["message"] != base.T("ja", "cli.server.update_unavailable") {
		t.Fatalf("unpublished: %d %s", unavailable.Status, unavailable.Body)
	}
	if err := clientrelease.Publish(f.Data(), base.BuildVersion(), [...][]byte{[]byte("client-windows"), []byte("client-linux"), []byte("client-macos")}); err != nil {
		t.Fatal(err)
	}
	if other := get("other", "Cookie", cookie); other.Status != http.StatusServiceUnavailable {
		t.Errorf("a target no client is built for: %d %s", other.Status, other.Body)
	}
	if anonymous := get(windows.Triple + "/binary"); anonymous.Status != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", anonymous.Status)
	}
	app := "Bearer " + f.AppToken(t, "Laptop")
	for _, target := range protocol.ClientTargets {
		if target.Artifact == "client-macos" && target.Triple != "aarch64-apple-darwin" {
			t.Fatalf("unexpected macOS target: %v", target)
		}
		manifest := get(target.Triple, "Authorization", app)
		want := map[string]any{"version": base.BuildVersion(), "target": target.Triple, "sha256": protocol.ClientDigest([]byte(target.Artifact))}
		if manifest.Status != http.StatusOK || len(manifest.JSON(t)) != 3 {
			t.Fatalf("%s manifest: %d %s", target.Triple, manifest.Status, manifest.Body)
		}
		for key, value := range want {
			if manifest.JSON(t)[key] != value {
				t.Errorf("%s manifest %s: %v", target.Triple, key, manifest.JSON(t)[key])
			}
		}
		binary := get(target.Triple+"/binary", "Cookie", cookie)
		if binary.Status != http.StatusOK || string(binary.Body) != target.Artifact ||
			binary.Header.Get("Content-Disposition") != `attachment; filename="`+target.Binary+`"` ||
			!strings.HasPrefix(binary.Header.Get("Content-Type"), "application/octet-stream") {
			t.Errorf("%s binary: %d %v %q", target.Triple, binary.Status, binary.Header, binary.Body)
		}
	}
}
