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
	for _, scenario := range []string{"normal", "repeat", "extra", "missing", "failed", "interrupted", "offline", "invalid", "network", "manual", "retry"} {
		t.Run(scenario, func(t *testing.T) { publicScenario(t, scenario) })
	}
}
func publicScenario(t *testing.T, scenario string) {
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
		if tag == "stable/first" && (scenario == "extra" || scenario == "missing") {
			m.Clients = append(m.Clients, publicClient{"future", "future", protocol.ClientDigest([]byte(sha))})
			if scenario == "missing" {
				m.Clients = m.Clients[1:]
			}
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
	if scenario != "interrupted" {
		writeFixture(t, filepath.Join(h.repo, "hub-required-runs"), "first start\n", 0600)
	}
	first := h.commit("first", 10)
	required = []string{first}
	publish("stable/first", first)
	prefs := base.HubPreferences{Channel: "stable", Paused: true}
	poll := func(want string) {
		t.Helper()
		if err := prefs.Save(h.state); err != nil {
			t.Fatal(err)
		}
		h.operation("auto-once", true)
		h.current(want)
	}
	switch scenario {
	case "repeat", "extra", "missing":
		h.git("push", "origin", "main", "--tags")
		h.git("reset", "--hard", old)
		prefs.Until = first
		if scenario == "missing" {
			poll("old")
			if h.updateState().Check.State != "invalid" {
				t.Fatal("missing target accepted")
			}
			return
		}
		if scenario == "extra" {
			// An older updater prepared a set that lacks a newly required platform.
			env := h.env.With(hubTag, "stable/first", preparedClients, first)
			if out, err := h.run(env, h.buildFile("current"), "server", "hub-clients", "--checkout", h.repo, "--sha", first); err != nil {
				t.Fatalf("incomplete prepared set: %v %s", err, out)
			}
		}
		if scenario == "repeat" {
			h.write("fail-build", "")
			poll("old")
			h.remove("fail-build")
			h.operation("auto-once", true)
			h.current("old")
			if state := h.updateState(); state.Result != "failed" || state.Check.SHA != first || state.Check.State != "available" {
				t.Fatal("expected failed release to remain available")
			}
			// The owner can retry without enabling automatic updates. If
			// this attempt also fails, it must consume only that request.
			previous := h.updateState().Finished
			h.write("fail-build", "")
			poll("old")
			if state := h.updateState(); state.Finished == previous || state.Finished != state.Request {
				t.Fatal("retry was not consumed independently")
			}
			h.remove("fail-build")
			h.operation("auto-once", true)
			h.current("old")
		}
		poll("first")
		return
	}
	if scenario == "interrupted" {
		publish("stable/successor", h.commit("successor", 10))
	}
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
	switch scenario {
	case "network":
		h.git("config", "url."+filepath.Join(h.root, "absent.git")+".insteadOf", publicHub+".git")
		h.git("config", "--unset", "url."+filepath.Join(h.root, "origin.git")+".insteadOf")
		poll("old")
		if state := h.updateState(); state.Check.State != "offline" || state.Status != nil || len(state.Notified) > 0 {
			t.Fatal("transient outage reported as terminal")
		}
		return
	case "offline", "invalid":
		h.remove("GuildBotics/GuildBotics/releases/download/stable/latest/manifest.json")
		if scenario == "invalid" {
			h.write("GuildBotics/GuildBotics/releases/download/stable/latest/manifest.json", "{}")
		}
		poll("old")
		state := h.updateState()
		if state.Check.State != scenario || state.Status != nil || len(state.Notified) > 0 {
			t.Fatalf("check %+v status %+v", state.Check, state.Status)
		}
		return
	case "interrupted":
		writeFixture(t, filepath.Join(h.state, "auto-update.json"), `{"attempt":"`+first+`","result":"updating"}`, 0600)
		prefs.Paused = false
		poll("successor")
		return
	case "failed", "retry":
		prefs.Until = first
		if scenario == "retry" {
			prefs.Until = latest
		}
		h.write("fail-build", "")
		poll("old")
		h.remove("fail-build")
		if scenario == "retry" {
			h.operation("update", true)
			h.current("first")
			for range 2 {
				h.operation("auto-once", true)
			}
			if state := h.updateState(); state.Status != nil {
				t.Fatal("completed request resumed after manual retry")
			}
			return
		}
		h.operation("auto-once", true)
		if c := h.updateState().Check; c.SHA != latest {
			t.Fatalf("still pinned: %+v", c)
		}
		prefs.Until = latest
		poll("old")
		if status := h.updateState().Status; status == nil || status.Manual == nil {
			t.Fatal("second request ignored")
		}
		if err := h.updateState().Status.Manual.Confirm(h.state); err != nil {
			t.Fatal(err)
		}
		poll("latest")
		return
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
	if h.updateState().Check.State != "invalid" || h.git("rev-parse", "HEAD") != old {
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
	if scenario == "manual" {
		h.operation("install", false)
		h.operation("update", true)
	}
	if !strings.Contains(readHubFixture(t, filepath.Join(h.activeSource(), "hub-build.json")), "preview/next") {
		t.Fatal("promotion changed installed tag")
	}
}
