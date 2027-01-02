package api_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const environmentPath = api.Prefix + "/intelligences/agent-environment"

// The owner reads the selected workspace's preflight with its members, the
// images the device holds, and a build's output: a build that cannot run
// here says why in the output the preflight shows.
func TestTheOwnerReadsThePreflightAndABuildsOutput(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("no command runs")
		return wire.CommandReplyJson{}, nil
	})
	status := f.Call(t, "GET", environmentPath, nil, "X-GuildBotics-Language", "ja")
	view := status.JSON(t)
	snapshot, _ := view["snapshot"].(map[string]any)
	members, _ := view["members"].([]any)
	if status.Status != http.StatusOK || snapshot["state"] != "ready" || len(snapshot["output"].([]any)) != 0 ||
		len(view["tools"].([]any)) != 3 || len(members) != 1 || members[0].(map[string]any)["name"] != "Fixture Member" {
		t.Fatalf("%d %s", status.Status, status.Body)
	}
	images := f.Call(t, "GET", environmentPath+"/images", nil)
	if body := images.JSON(t); images.Status != http.StatusOK || body["problem"] != servertest.ErrNoRuntime.Error() ||
		len(body["images"].([]any)) != 0 || body["architecture"] != environment.DeviceArchitecture() {
		t.Errorf("%d %s", images.Status, images.Body)
	}
	build := f.Call(t, "POST", environmentPath+"/build", map[string]any{"force": true}, "X-GuildBotics-Language", "ja")
	if body := build.JSON(t); build.Status != http.StatusOK || body["state"] != "building" || len(body["output"].([]any)) != 0 {
		t.Fatalf("%d %s", build.Status, build.Body)
	}
	f.API.Work.Close()
	f.API.Work.Wait()
	output := f.Call(t, "GET", environmentPath, nil).JSON(t)["snapshot"].(map[string]any)["output"].([]any)
	want := base.T("ja", "intelligences.agent_environment.snapshot.build_ended", "error", servertest.ErrNoRuntime.Error())
	if !slices.Equal(output, []any{want}) || !strings.Contains(want, "ビルド") {
		t.Errorf("output %v", output)
	}
}

// Each tool comes with its terms in the reader's language, with the same
// judgments in both.
func TestTheOwnerReadsEachToolsTermsInTheirLanguage(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	judgments := map[string][]string{}
	for language, said := range map[string]string{"en": "Prohibited by the terms", "ja": "規約で禁止"} {
		response := f.Call(t, "GET", environmentPath, nil, "X-GuildBotics-Language", language)
		tools, _ := response.JSON(t)["tools"].([]any)
		if len(tools) != 3 {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		for _, tool := range tools {
			terms, _ := tool.(map[string]any)["terms"].(map[string]any)
			routes, _ := terms["routes"].([]any)
			if len(routes) != 6 || terms["title"] == "" || terms["common"] == "" || terms["basic"] == "" || terms["details"] == "" {
				t.Fatalf("%s: %v", language, tool)
			}
			for _, route := range routes {
				route := route.(map[string]any)
				judgments[language] = append(judgments[language], fmt.Sprint(route["id"], route["use"], route["status"], route["offer"]))
			}
			if others := routes[5].(map[string]any); others["use"] != "others" || others["status_text"] != said {
				t.Errorf("%s: %v", language, others)
			}
		}
	}
	if !slices.Equal(judgments["en"], judgments["ja"]) {
		t.Errorf("%v", judgments)
	}
}

func TestWithoutASelectedWorkspaceThereIsNoPreflightToReadOrBuild(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true})
	for _, method := range []string{"GET", "POST"} {
		path := environmentPath
		if method == "POST" {
			path += "/build"
		}
		if response := f.Call(t, method, path, nil); response.Status != http.StatusBadRequest || response.JSON(t)["code"] != "config_not_found" {
			t.Errorf("%s: %d %s", method, response.Status, response.Body)
		}
	}
}

// The preflight tells first what has to be put right first, and a problem of
// the DNS also behind another one.
func TestThePreflightTellsTheFirstProblemAndStillTheDNSs(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	noDNS := "dns: {nameservers: [not-ipv4]}\nimage: {reference: 'local/custom:1', digests: {amd64: 'sha256:" + strings.Repeat("a", 64) + "'}}\n"
	for name, c := range map[string]struct {
		options               servertest.Options
		declared              string
		setting, problem, dns string
	}{
		"no runtime":            {servertest.Options{NoEnvironmentStandIn: true}, noDNS, "runtime", servertest.ErrNoRuntime.Error(), "IPv4"},
		"no image, no snapshot": {servertest.Options{Runtime: new(vm.Runtime)}, noDNS, "declaration", "IPv4", "IPv4"},
		"an unreadable image":   {servertest.Options{Runtime: new(vm.Runtime)}, "image: []\n", "declaration", "agent_environment.yml", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.options.Package = pkg
			f, _ := runFixtureIn(t, servertest.New(t, c.options), pkg)
			if err := os.RemoveAll(environment.SnapshotsDir(f.Workspace())); err != nil {
				t.Fatal(err)
			}
			replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), c.declared)
			response := f.Call(t, "GET", environmentPath, nil)
			view := response.JSON(t)
			problem, _ := view["problem"].(string)
			if response.Status != http.StatusOK || view["problem_setting"] != c.setting || !strings.Contains(problem, c.problem) {
				t.Fatalf("%d %s", response.Status, response.Body)
			}
			dns, _ := view["dns"].(map[string]any)["problem"].(string)
			if (dns == "") != (c.dns == "") || !strings.Contains(dns, c.dns) {
				t.Errorf("the DNS problem %q", dns)
			}
			if device := view["runtime"].(map[string]any); device["available"] != (c.setting != "runtime") || c.setting == "runtime" && device["reason"] != problem {
				t.Errorf("the runtime %v", device)
			}
			if snapshot := view["snapshot"].(map[string]any); snapshot["build_due"] != false {
				t.Errorf("a build is due: %v", snapshot)
			}
		})
	}
}

func TestThePreflightShowsTheDeclaredNetworkAndDNS(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, Runtime: new(vm.Runtime)}), pkg)
	replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"),
		"network: {mode: allowlist, allowed_domains: [api.example.test], allow_local_network: true}\ndns: {nameservers: [1.1.1.1, 8.8.8.8]}\n")
	view := f.Call(t, "GET", environmentPath, nil).JSON(t)
	if got := view["network"]; !reflect.DeepEqual(got, map[string]any{"mode": "allowlist", "allowed_domains": []any{"api.example.test"}, "allow_local_network": true}) {
		t.Errorf("network %v", got)
	}
	if dns := view["dns"].(map[string]any); dns["declared"] != "1.1.1.1, 8.8.8.8" || !reflect.DeepEqual(dns["nameservers"], []any{"1.1.1.1", "8.8.8.8"}) {
		t.Errorf("dns %v", dns)
	}
}

// A failed build is not tried again at once, and leaves the environment built
// before it.
func TestThePreflightShowsAFailedBuildDueOnlyAfterItsDelay(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, Runtime: new(vm.Runtime)}), pkg)
	replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n")
	snapshots := environment.SnapshotsDir(f.Workspace())
	built, earlier := must(filepath.Glob(filepath.Join(snapshots, "guildbotics-*"))), filepath.Join(snapshots, "guildbotics-0123456789abcdef")
	if err := os.Rename(built[0], earlier); err != nil {
		t.Fatal(err)
	}
	failedBuild(t, f, pkg)
	if _, err := os.Stat(earlier); err != nil {
		t.Errorf("the failed build removed the environment before it: %v", err)
	}
	shows := func(ended time.Time, due bool) {
		t.Helper()
		if err := os.Chtimes(built[0]+".failed", ended, ended); err != nil {
			t.Fatal(err)
		}
		snapshot := f.Call(t, "GET", environmentPath, nil).JSON(t)["snapshot"].(map[string]any)
		if snapshot["state"] != "failed" || snapshot["detail"] != "the download failed" || snapshot["build_due"] != due ||
			snapshot["next_retry_at"] != float64(ended.Add(10*time.Minute).UnixMilli()) {
			t.Errorf("due %v: %v", due, snapshot)
		}
	}
	now := time.Now().Truncate(time.Second)
	shows(now, false)
	shows(now.Add(-11*time.Minute), true)
}
