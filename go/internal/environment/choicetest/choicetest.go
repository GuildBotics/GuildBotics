// Package choicetest has the person choose AI CLI tools in a test's own
// machine data, under terms no provider's own ledger decides.
package choicetest

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics"
	"guildbotics/go/internal/environment"
)

const ledger = "templates/locales/intelligences/cli_terms.json"

// Tools are the tools the ledger judges.
var Tools = []string{"codex", "claude", "grok"}

// Package is a copy of the Python package pkg ("" for the ledger alone) whose
// terms leave every use of every tool to the person, but the one a post by
// anyone starts and a login of Claude Code the Hub keeps.
func Package(t testing.TB, pkg string) string {
	t.Helper()
	copied := filepath.Join(t.TempDir(), "guildbotics")
	if pkg != "" {
		if err := os.CopyFS(filepath.Join(copied, "templates"), os.DirFS(filepath.Join(pkg, "templates"))); err != nil {
			t.Fatal(err)
		}
	}
	terms, err := guildbotics.Assets.ReadFile("guildbotics/" + ledger)
	if err != nil {
		t.Fatal(err)
	}
	revise(t, copied, terms, func(tools map[string]any) {
		for name, tool := range tools {
			for use, route := range tool.(map[string]any)["routes"].(map[string]any) {
				if use != "others" && (name != environment.ClaudeTool || use != "login") {
					route.(map[string]any)["offer"] = "choice"
				}
			}
		}
	})
	return copied
}

// Revise changes the terms of the tool in the package pkg, as an update of
// GuildBotics does.
func Revise(t testing.TB, pkg, tool string, change func(terms map[string]any)) {
	t.Helper()
	terms, err := os.ReadFile(filepath.Join(pkg, filepath.FromSlash(ledger)))
	if err != nil {
		t.Fatal(err)
	}
	revise(t, pkg, terms, func(tools map[string]any) { change(tools[tool].(map[string]any)) })
}

func revise(t testing.TB, pkg string, data []byte, change func(tools map[string]any)) {
	t.Helper()
	var terms map[string]any
	if err := json.Unmarshal(data, &terms); err != nil {
		t.Fatal(err)
	}
	change(terms["tools"].(map[string]any))
	file := filepath.Join(pkg, filepath.FromSlash(ledger))
	data, err := json.Marshal(terms)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o700)
	}
	if err == nil {
		err = os.WriteFile(file, data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Choose has the person choose the tool on the Hub and the machines, with its
// login if the Hub keeps it, under pkg's terms.
func Choose(t testing.TB, data, pkg, tool string, machines ...string) {
	t.Helper()
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		t.Fatal(err)
	}
	request := choices.Offered(tool)
	if len(request.Machines) == 0 {
		t.Fatalf("the terms of %s offer nothing to choose", tool)
	}
	request.Machines = append(request.Machines, machines...)
	if err := environment.Choose(data, pkg, tool, tool, request); err != nil {
		t.Fatal(err)
	}
}

// Download has the person choose only to download the tool, on the Hub and the
// machines.
func Download(t testing.TB, data, pkg, tool string, machines ...string) {
	t.Helper()
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		t.Fatal(err)
	}
	request := choices.Offered(tool)
	request.Login, request.Machines = false, append([]string{environment.HubMachine}, machines...)
	if err := environment.Choose(data, pkg, tool, tool, request); err != nil {
		t.Fatal(err)
	}
}

// Confirmed leaves the uses alone of what was chosen of the tool, as a version
// that asked for each use saved it.
func Confirmed(t testing.TB, data, tool string, uses ...string) {
	t.Helper()
	file := filepath.Join(data, environment.ChoicesFile)
	raw, err := os.ReadFile(file)
	var tools map[string]map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &tools)
	}
	if err == nil {
		maps.DeleteFunc(tools[tool]["uses"].(map[string]any), func(use string, _ any) bool { return !slices.Contains(uses, use) })
		raw, err = json.Marshal(tools)
	}
	if err == nil {
		err = os.WriteFile(file, raw, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// ChooseAll has the person choose every tool.
func ChooseAll(t testing.TB, data, pkg string, machines ...string) {
	t.Helper()
	for _, tool := range Tools {
		Choose(t, data, pkg, tool, machines...)
	}
}

// Recipe is what the Hub builds of pkg with the tools chosen in data.
func Recipe(t testing.TB, data, pkg string) environment.Recipe {
	t.Helper()
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"), choices.Tools(environment.HubMachine))
	if err != nil {
		t.Fatal(err)
	}
	return recipe
}
