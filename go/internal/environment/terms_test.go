package environment

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"guildbotics"
)

type pinnedTool struct {
	Name      string `json:"name"`
	Provision struct {
		Package string `json:"package"`
		Install string `json:"install"`
		Broker  struct {
			Format string `json:"format"`
		} `json:"credential_broker"`
	} `json:"provision"`
}

func pinnedTools(t *testing.T) []pinnedTool {
	t.Helper()
	data, err := guildbotics.Assets.ReadFile("guildbotics/templates/environment/cli_provision.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools []pinnedTool
	if err := json.Unmarshal(data, &tools); err != nil {
		t.Fatal(err)
	}
	return tools
}

func storedTerms(t *testing.T) termsLedger {
	t.Helper()
	ledger, err := readTerms()
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

// termsProblems names what the ledger lacks or contradicts for the tools the
// catalog installs.
func termsProblems(ledger termsLedger, tools []pinnedTool) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	worded := func(where string, said text) {
		for _, language := range []string{"en", "ja"} {
			if strings.TrimSpace(said[language]) == "" {
				report("%s: no %s", where, language)
			}
		}
	}
	optional := func(where string, said text) {
		if said != nil {
			worded(where, said)
		}
	}
	worded("position", ledger.Position)
	for _, words := range []map[string]text{ledger.Labels, ledger.Statuses, ledger.Offers, ledger.Recheck} {
		for name, said := range words {
			worded(name, said)
		}
	}
	for _, name := range uses {
		use := ledger.Uses[name]
		worded(name+" name", use.Name)
		worded(name+" about", use.About)
		optional(name+" guildbotics", use.GuildBotics)
		optional(name+" user", use.User)
	}
	for name := range ledger.Tools {
		if !slices.ContainsFunc(tools, func(tool pinnedTool) bool { return tool.Name == name }) {
			report("%s: not in the catalog", name)
		}
	}
	for _, tool := range tools {
		judged, found := ledger.Tools[tool.Name]
		if !found {
			report("%s: no terms", tool.Name)
			continue
		}
		if judged.Login != tool.Provision.Broker.Format {
			report("%s: judged for the login %s", tool.Name, judged.Login)
		}
		if judged.Provider == "" || judged.Version == "" || judged.Checked == "" || len(judged.Recheck) == 0 {
			report("%s: no provider, version, date or recheck", tool.Name)
		}
		worded(tool.Name+" summary", judged.Summary)
		for _, fact := range []string{"contract", "credentials", "data", "risk", "stop"} {
			worded(tool.Name+" "+fact, judged.Facts[fact])
		}
		for _, method := range judged.Methods {
			worded(tool.Name+" "+method.ID, method.Name)
			worded(tool.Name+" "+method.ID+" billing", method.Billing)
		}
		for _, change := range judged.Recheck {
			if ledger.Recheck[change] == nil {
				report("%s: unknown recheck %s", tool.Name, change)
			}
		}
		for _, name := range uses {
			where := tool.Name + " " + name
			route := judged.Routes[name]
			if route.ID == "" || ledger.Statuses[route.Status] == nil || ledger.Offers[route.Offer] == nil || len(route.Sources) == 0 {
				report("%s: no subject, status, offer or source", where)
			}
			worded(where+" reason", route.Reason)
			optional(where+" open", route.Open)
			optional(where+" guildbotics", route.GuildBotics)
			optional(where+" user", route.User)
			use := ledger.Uses[name]
			ours, theirs := route.GuildBotics != nil || use.GuildBotics != nil, route.User != nil || use.User != nil
			switch route.Status {
			case "conditional":
				if !ours {
					report("%s: conditions without GuildBotics' part", where)
				}
			case "contract":
				if !theirs {
					report("%s: nothing for the person to check", where)
				}
			case "uncertain":
				if route.Open == nil || !ours {
					report("%s: unclear without what is open and GuildBotics' part", where)
				}
			case "prohibited":
				if route.Offer != "withheld" || !ours {
					report("%s: prohibited but offered, or without GuildBotics' part", where)
				}
			}
			for _, source := range route.Sources {
				if page := judged.Sources[source]; page.Label == "" || !strings.HasPrefix(page.URL, "https://") {
					report("%s: no source %s", where, source)
				}
			}
		}
	}
	return problems
}

func TestEveryInstalledToolHasConsistentTermsInBothLanguages(t *testing.T) {
	t.Parallel()
	if problems := termsProblems(storedTerms(t), pinnedTools(t)); len(problems) != 0 {
		t.Error(strings.Join(problems, "\n"))
	}
}

func TestTermsLeftBehindByAChangeAreFound(t *testing.T) {
	t.Parallel()
	for _, changed := range []struct {
		name, problem string
		change        func(*termsLedger, []pinnedTool) []pinnedTool
	}{
		{"added tool", "new: no terms", func(_ *termsLedger, tools []pinnedTool) []pinnedTool {
			return append(tools, pinnedTool{Name: "new"})
		}},
		{"changed login", "codex: judged for the login codex-chatgpt", func(_ *termsLedger, tools []pinnedTool) []pinnedTool {
			tools[slices.IndexFunc(tools, func(tool pinnedTool) bool { return tool.Name == "codex" })].Provision.Broker.Format = "other"
			return tools
		}},
		{"one language", "claude login reason: no ja", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			delete(ledger.Tools["claude"].Routes["login"].Reason, "ja")
			return tools
		}},
		{"prohibited but offered", "claude login: prohibited but offered, or without GuildBotics' part", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			route := ledger.Tools["claude"].Routes["login"]
			route.Offer = "choice"
			ledger.Tools["claude"].Routes["login"] = route
			return tools
		}},
		{"lost evidence", "grok login: no source terms", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			delete(ledger.Tools["grok"].Sources, "terms")
			return tools
		}},
	} {
		ledger := storedTerms(t)
		tools := changed.change(&ledger, pinnedTools(t))
		if problems := termsProblems(ledger, tools); !slices.Contains(problems, changed.problem) {
			t.Errorf("%s: %q", changed.name, problems)
		}
	}
}

// A release nobody checked is told as such, so that raising a pin neither
// fails nor passes for a checked one.
func TestTermsTellAnUncheckedRelease(t *testing.T) {
	t.Parallel()
	ledger := storedTerms(t)
	for _, tool := range pinnedTools(t) {
		judged := ledger.Tools[tool.Name].Version
		for _, language := range []string{"en", "ja"} {
			told := func(version string) bool {
				pin := strings.ReplaceAll(tool.Provision.Package+tool.Provision.Install, judged, version)
				terms, err := ToolTerms(tool.Name, pin, language)
				if err != nil {
					t.Fatal(err)
				}
				return strings.Contains(terms.Checked, ledger.Labels["changed"][language])
			}
			if told(judged) || !told(judged+"0") {
				t.Errorf("%s %s: checked %t, unchecked %t", tool.Name, language, told(judged), told(judged+"0"))
			}
		}
	}
}
