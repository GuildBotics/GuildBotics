//go:build unix

package hubcli

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

func TestPublicHubUpdates(t *testing.T) {
	h := newScriptHub(t)
	h.remote()
	h.env = h.env.With("GB_TEST_RELEASES", h.root)
	h.git("config", "url."+filepath.Join(h.root, "origin.git")+".insteadOf", publicHub+".git")
	old := h.git("rev-parse", "HEAD")

	var history, required []string
	publish := func(tag, sha string) {
		t.Helper()
		history = append(history, sha)
		h.git("tag", tag, sha)
		m := publicManifest{Tag: tag, Kind: strings.Split(tag, "/")[0], SHA: sha, History: history, Required: required}
		path := "GuildBotics/GuildBotics/releases/download/" + tag + "/"
		for _, target := range protocol.ClientTargets {
			name := target.Artifact
			if strings.HasSuffix(target.Binary, ".exe") {
				name += ".exe"
			}
			h.write(path+name, sha)
			m.Clients = append(m.Clients, publicClient{name, target.Triple, protocol.ClientDigest([]byte(sha))})
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		h.write(path+"manifest.json", string(raw))
	}
	publish("stable/old", old)
	h.git("push", "origin", "--tags")
	h.git("remote", "set-url", "origin", publicHub+".git")
	h.operation("install", true)
	if p, err := base.ReadHubPreferences(h.state); err != nil || p.Channel != "stable" || p.Paused {
		t.Fatalf("initial preferences %+v %v", p, err)
	}
	h.git("remote", "set-url", "origin", filepath.Join(h.root, "origin.git"))
	writeFixture(t, filepath.Join(h.repo, "hub-required-runs"), "first start\n", 0600)
	first := h.commit("first", 10)
	required = []string{first}
	publish("stable/first", first)
	for _, v := range []string{"1", "2"} {
		writeFixture(t, filepath.Join(h.repo, "hub-update.json"), `{"manual_update_version":`+v+`,"instructions":"https://github.com/GuildBotics/GuildBotics/blob/main/hub-updates/`+v+`.md"}`, 0600)
		writeFixture(t, filepath.Join(h.repo, "hub-updates", v+".md"), "instruction "+v, 0600)
		h.commit("step"+v, 10)
	}
	latest := h.commit("latest", 10)
	publish("stable/latest", latest)
	next := h.commit("next", 10)
	publish("preview/next", next)
	h.git("push", "origin", "main", "--tags")
	h.git("reset", "--hard", old)
	prefs := base.HubPreferences{Channel: "stable", Paused: true}
	poll := func(want string) {
		t.Helper()
		if err := prefs.Save(h.state); err != nil {
			t.Fatal(err)
		}
		h.operation("auto-once", true)
		h.current(want)
	}
	poll("old")
	if c := h.updateState().Check; c == nil || c.SHA != latest {
		t.Fatalf("check %+v", c)
	}
	if _, err := os.Stat(filepath.Join(h.repo, ".git", "FETCH_HEAD")); !os.IsNotExist(err) {
		t.Fatal("paused Hub fetched source")
	}
	prefs.Until = latest
	asset := "GuildBotics/GuildBotics/releases/download/stable/first/" + protocol.ClientTargets[1].Artifact
	h.write(asset, "corrupt")
	poll("old")
	if h.git("rev-parse", "HEAD") != old {
		t.Fatal("advanced with a bad client")
	}
	h.write(asset, first)
	poll("first")
	poll("first")
	status := h.updateState().Status
	if status == nil || status.Manual == nil || len(status.Manual.Steps) != 2 || status.Manual.Steps[1].Document != "instruction 2" {
		t.Fatalf("manual %+v", status)
	}
	manifest := "GuildBotics/GuildBotics/releases/download/stable/latest/manifest.json"
	saved := h.read(manifest)
	h.remove(manifest)
	poll("first")
	if state := h.updateState(); state.Check.State != "offline" || state.Status == nil || state.Status.Manual == nil || state.Status.Manual.Steps[0].Document != "instruction 1" {
		t.Fatal("lost instructions while offline")
	}
	h.write(manifest, saved)
	if err := status.Manual.Confirm(h.state); err != nil {
		t.Fatal(err)
	}
	poll("latest")
	poll("latest")
	if h.git("config", "--get", "remote.origin.url") != filepath.Join(h.root, "origin.git") {
		t.Fatal("changed origin")
	}
	prefs = base.HubPreferences{Channel: "preview"}
	poll("next")
	h.git("tag", "stable/promoted", next)
	h.git("push", "origin", "--tags")
	prefs.Channel = "stable"
	poll("next")
	if !strings.Contains(readHubFixture(t, filepath.Join(h.activeSource(), "hub-build.json")), "preview/next") {
		t.Fatal("promotion changed installed tag")
	}
}
