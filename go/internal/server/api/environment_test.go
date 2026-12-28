package api_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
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
