package api_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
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
	for _, target := range protocol.ClientTargets {
		if err := clientrelease.Publish(f.Data(), base.BuildVersion(), target, []byte(target.System)); err != nil {
			t.Fatal(err)
		}
	}
	if other := get("other", "Cookie", cookie); other.Status != http.StatusServiceUnavailable {
		t.Errorf("a target no client is built for: %d %s", other.Status, other.Body)
	}
	if anonymous := get(windows.Triple + "/binary"); anonymous.Status != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", anonymous.Status)
	}
	app := "Bearer " + f.AppToken(t, "Laptop")
	for _, target := range protocol.ClientTargets {
		if target.System == "macos" && target.Triple != "aarch64-apple-darwin" {
			t.Fatalf("unexpected macOS target: %v", target)
		}
		manifest := get(target.Triple, "Authorization", app)
		want := map[string]any{"version": base.BuildVersion(), "target": target.Triple, "sha256": protocol.ClientDigest([]byte(target.System))}
		if manifest.Status != http.StatusOK || len(manifest.JSON(t)) != 3 {
			t.Fatalf("%s manifest: %d %s", target.Triple, manifest.Status, manifest.Body)
		}
		for key, value := range want {
			if manifest.JSON(t)[key] != value {
				t.Errorf("%s manifest %s: %v", target.Triple, key, manifest.JSON(t)[key])
			}
		}
		binary := get(target.Triple+"/binary", "Cookie", cookie)
		if binary.Status != http.StatusOK || string(binary.Body) != target.System ||
			binary.Header.Get("Content-Disposition") != `attachment; filename="`+target.Binary+`"` ||
			!strings.HasPrefix(binary.Header.Get("Content-Type"), "application/octet-stream") {
			t.Errorf("%s binary: %d %v %q", target.Triple, binary.Status, binary.Header, binary.Body)
		}
	}
}

func TestOwnerPicksTheClientsTheHubBuilds(t *testing.T) {
	t.Parallel()
	var data string
	results := make(chan error)
	f := servertest.New(t, servertest.Options{NoWorkspace: true, BuildClient: func(_ context.Context, system string) error {
		if err := <-results; err != nil {
			return err
		}
		return clientrelease.Publish(data, base.BuildVersion(), protocol.ClientTargets[0], []byte(system))
	}})
	data = f.Data()
	cookie, csrf := sessionOf(t, f)
	call := func(method, path string, body any, want int) servertest.Response {
		t.Helper()
		got := f.Do(t, f.Request(t, method, api.Prefix+path, body, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
		if got.Status != want {
			t.Fatalf("%s %s: %d %s", method, path, got.Status, got.Body)
		}
		return got
	}
	ask := func(system string, wanted bool, want int) {
		t.Helper()
		call("POST", "/hub-status/clients", map[string]any{"system": system, "wanted": wanted}, want)
	}
	windows := func(want map[string]any) {
		t.Helper()
		want["system"] = "windows"
		others := []any{map[string]any{"system": "linux", "state": "none"}, map[string]any{"system": "macos", "state": "none"}}
		var got any
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			got = call("GET", "/hub-status", nil, 200).JSON(t)["clients"]
			if reflect.DeepEqual(got, append([]any{want}, others...)) {
				return
			}
		}
		t.Fatalf("clients %v, want windows %v", got, want)
	}
	windows(map[string]any{"state": "none"})
	ask("other", true, 422)
	ask("windows", true, 200)
	windows(map[string]any{"state": "building"})
	// Asking again while it builds starts no second build.
	ask("windows", true, 200)
	results <- errors.New("no network")
	windows(map[string]any{"state": "failed", "reason": "no network"})
	ask("windows", true, 200)
	results <- nil
	windows(map[string]any{"state": "ready"})
	ask("windows", false, 200)
	windows(map[string]any{"state": "none"})
	if clientrelease.Published(data, base.BuildVersion(), protocol.ClientTargets[0]) {
		t.Fatal("the withdrawn client is still published")
	}
}
