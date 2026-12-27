package environment

import (
	"cmp"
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
	ledger, err := readTerms("")
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

// blanks reports the path of every empty text and list in a worded value.
func blanks(path string, value any, report func(string)) {
	switch value := value.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			report(path)
		}
	case []any:
		if len(value) == 0 {
			report(path)
		}
		for i, item := range value {
			blanks(fmt.Sprint(path, ".", i), item, report)
		}
	case map[string]any:
		for name, item := range value {
			blanks(path+"."+name, item, report)
		}
	}
}

// termsProblems names what people would miss or read contradicted for the
// tools the catalog installs.
func termsProblems(ledger termsLedger, tools []pinnedTool) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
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
		for _, language := range []string{"en", "ja"} {
			terms := ledger.words(judged, "@"+judged.Version, language)
			data, err := json.Marshal(terms)
			var worded any
			if err == nil {
				err = json.Unmarshal(data, &worded)
			}
			if err != nil {
				report("%s %s: %v", tool.Name, language, err)
			}
			blanks("", worded, func(path string) { report("%s %s: blank %s", tool.Name, language, path) })
			for name, source := range judged.Sources {
				if !strings.Contains(terms.String(), source.Label+" ") || !strings.Contains(terms.String(), " "+source.URL+"\n") {
					report("%s: source %s is not shown", tool.Name, name)
				}
			}
		}
		shown := 0
		for _, fact := range facts {
			if _, told := judged.Facts[fact]; told {
				shown++
			} else if fact != "output" {
				report("%s: no %s", tool.Name, fact)
			}
		}
		if len(judged.Facts) != shown || len(judged.Routes) != len(uses) || len(ledger.Uses) != len(uses) {
			report("%s: a fact, route or use that is not shown", tool.Name)
		}
		for _, fact := range []string{"eligibility", "contract", "risk"} {
			if len(judged.Facts[fact].Sources) == 0 {
				report("%s: %s without a source", tool.Name, fact)
			}
		}
		for name, source := range judged.Sources {
			if !strings.HasPrefix(source.URL, "https://") {
				report("%s: source %s is not a link", tool.Name, name)
			}
		}
		used := 0
		for _, method := range judged.Methods {
			if method.Login == "" {
				continue
			} else if method.Login == cmp.Or(tool.Provision.Broker.Format, "own") {
				used++
			} else {
				report("%s: signs in with %s", tool.Name, method.Login)
			}
		}
		if used != 1 {
			report("%s: %d ways to sign in for %s", tool.Name, used, cmp.Or(tool.Provision.Broker.Format, "own"))
		}
		if judged.Version == "" || judged.Checked == "" || len(judged.Recheck) == 0 {
			report("%s: no version, date or recheck", tool.Name)
		}
		for _, change := range judged.Recheck {
			if ledger.Recheck[change]["en"] == "" || ledger.Recheck[change]["ja"] == "" {
				report("%s: unknown recheck %s", tool.Name, change)
			}
		}
		for _, name := range uses {
			where := tool.Name + " " + name
			route, use := judged.Routes[name], ledger.Uses[name]
			ours, theirs := route.GuildBotics != nil || use.GuildBotics != nil, route.User != nil || use.User != nil
			if route.Reason == nil {
				report("%s: no reason", where)
			}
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
		{"changed login", "codex: 0 ways to sign in for other", func(_ *termsLedger, tools []pinnedTool) []pinnedTool {
			tools[slices.IndexFunc(tools, func(tool pinnedTool) bool { return tool.Name == "codex" })].Provision.Broker.Format = "other"
			return tools
		}},
		{"one language", "claude ja: blank .routes.1.notes.0.text", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			delete(ledger.Tools["claude"].Routes["login"].Reason, "ja")
			return tools
		}},
		{"prohibited but offered", "claude login: prohibited but offered, or without GuildBotics' part", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			route := ledger.Tools["claude"].Routes["login"]
			route.Offer = "choice"
			ledger.Tools["claude"].Routes["login"] = route
			return tools
		}},
		{"lost ways to sign in", "codex: 0 ways to sign in for codex-chatgpt", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			tool := ledger.Tools["codex"]
			tool.Methods = nil
			ledger.Tools["codex"] = tool
			return tools
		}},
		{"lost used way to sign in", "claude: 0 ways to sign in for own", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			tool := ledger.Tools["claude"]
			tool.Methods = tool.Methods[1:]
			ledger.Tools["claude"] = tool
			return tools
		}},
		{"lost heading", "grok ja: blank .facts.5.heading", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			delete(ledger.Labels, "risk")
			return tools
		}},
		{"lost fact", "claude: no eligibility", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			delete(ledger.Tools["claude"].Facts, "eligibility")
			return tools
		}},
		{"fact nobody shows", "codex: a fact, route or use that is not shown", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			ledger.Tools["codex"].Facts["refund"] = ledger.Tools["codex"].Facts["contract"]
			return tools
		}},
		{"risk without evidence", "grok: risk without a source", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			ledger.Tools["grok"].Facts["risk"] = termsFact{Text: ledger.Tools["grok"].Facts["risk"].Text}
			return tools
		}},
		{"evidence that is no link", "codex: source pricing is not a link", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			page := ledger.Tools["codex"].Sources["pricing"]
			page.URL = strings.TrimPrefix(page.URL, "https://")
			ledger.Tools["codex"].Sources["pricing"] = page
			return tools
		}},
		{"evidence nobody reaches", "claude: source costs is not shown", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
			fact := ledger.Tools["claude"].Facts["contract"]
			fact.Sources = []string{"auth"}
			ledger.Tools["claude"].Facts["contract"] = fact
			return tools
		}},
		{"lost evidence", "grok en: blank .routes.1.sources.5.url", func(ledger *termsLedger, tools []pinnedTool) []pinnedTool {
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
				terms, err := ToolTerms("", tool.Name, pin, language)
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
