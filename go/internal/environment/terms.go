package environment

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"guildbotics"
	"guildbotics/go/internal/base"
)

const termsFile = "guildbotics/templates/locales/intelligences/cli_terms.json"

// uses is every way a tool is used that the terms are judged for, in the
// order people meet them.
var uses = []string{"install", "login", "own", "scheduled", "read", "others"}

// runs are the uses that choosing the tool allows, all of them together.
var runs = []string{"own", "scheduled", "read"}

// facts is what is told of a tool, in order. Only "output" may be missing: it is
// for a tool whose terms ask something of those who publish what it made.
var facts = []string{"eligibility", "contract", "credentials", "data", "output", "risk", "stop"}

// text is one sentence in each language of the screens.
type text map[string]string

type termsNotes struct {
	Reason      text `json:"reason"`
	Open        text `json:"open"`
	GuildBotics text `json:"guildbotics"`
	User        text `json:"user"`
}

type termsRoute struct {
	termsNotes
	ID      string   `json:"id"`
	Status  string   `json:"status"`
	Offer   string   `json:"offer"`
	Sources []string `json:"sources"`
}

type termsFact struct {
	Text    text     `json:"text"`
	Sources []string `json:"sources"`
}

type toolTerms struct {
	Provider string `json:"provider"`
	// Version is the release that was judged.
	Version string `json:"version"`
	// Revision is raised when something a person agreed to by choosing the
	// tool changed, other than a judgment: they are asked to choose again.
	Revision int                  `json:"revision"`
	Checked  string               `json:"checked"`
	Summary  text                 `json:"summary"`
	Facts    map[string]termsFact `json:"facts"`
	Methods  []struct {
		ID string `json:"id"`
		// Login is the format in which the catalog says the login is kept,
		// for the one way to sign in that GuildBotics uses.
		Login   string `json:"login"`
		Name    text   `json:"name"`
		Billing text   `json:"billing"`
	} `json:"methods"`
	Sources map[string]TermsSource `json:"sources"`
	Recheck []string               `json:"recheck"`
	Routes  map[string]termsRoute  `json:"routes"`
}

// termsLedger is the one record of the terms the AI CLI tools are used under:
// the judgment of each route and the sentences that explain it.
type termsLedger struct {
	Position text            `json:"position"`
	Labels   map[string]text `json:"labels"`
	Statuses map[string]text `json:"statuses"`
	Offers   map[string]text `json:"offers"`
	Recheck  map[string]text `json:"recheck"`
	Uses     map[string]struct {
		termsNotes
		Name  text `json:"name"`
		About text `json:"about"`
	} `json:"uses"`
	Tools map[string]toolTerms `json:"tools"`
}

// TermsSource is a page a judgment rests on. Unread is set for one that could
// not be retrieved: what it says is unknown, not unclear.
type TermsSource struct {
	Label  string `json:"label"`
	URL    string `json:"url"`
	Unread bool   `json:"unread"`
}

// TermsNote is a sentence under its heading, with the pages it rests on.
type TermsNote struct {
	Heading string        `json:"heading"`
	Text    string        `json:"text"`
	Sources []TermsSource `json:"sources,omitempty"`
}

// TermsMethod is a way to sign in to the tool.
type TermsMethod struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Billing   string `json:"billing"`
	Supported bool   `json:"supported"`
	State     string `json:"state"`
}

// TermsRoute is the judgment of one use of a tool. ID is the subject of the
// investigation it comes from. Status is what the provider's terms say, and
// Offer whether GuildBotics offers the use.
type TermsRoute struct {
	Use        string        `json:"use"`
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	About      string        `json:"about"`
	Status     string        `json:"status"`
	StatusText string        `json:"status_text"`
	Offer      string        `json:"offer"`
	OfferText  string        `json:"offer_text"`
	Notes      []TermsNote   `json:"notes"`
	Sources    []TermsSource `json:"sources"`
}

// Terms is what a person reads before choosing a tool, in their language.
type Terms struct {
	// Judgment names the terms a choice is made under, and Method the way to
	// sign in it is made for.
	Judgment string `json:"judgment"`
	Method   string `json:"method"`
	// NeedsHub is whether no other machine gets the tool unless the Hub does,
	// which keeps its login.
	NeedsHub       bool          `json:"needs_hub"`
	Provider       string        `json:"provider"`
	Summary        string        `json:"summary"`
	Position       string        `json:"position"`
	Checked        string        `json:"checked"`
	Facts          []TermsNote   `json:"facts"`
	MethodsHeading string        `json:"methods_heading"`
	Methods        []TermsMethod `json:"methods"`
	RoutesHeading  string        `json:"routes_heading"`
	Routes         []TermsRoute  `json:"routes"`
	Recheck        TermsNote     `json:"recheck"`
	Unread         string        `json:"unread"`
}

// readTerms reads the ledger of the Python package pkg, or this program's own
// for "".
func readTerms(pkg string) (termsLedger, error) {
	var ledger termsLedger
	read := guildbotics.Assets.ReadFile
	if pkg != "" {
		read = func(name string) ([]byte, error) {
			return os.ReadFile(filepath.Join(filepath.Dir(pkg), filepath.FromSlash(name)))
		}
	}
	data, err := read(termsFile)
	if err == nil {
		err = json.Unmarshal(data, &ledger, json.RejectUnknownMembers(true))
	}
	return ledger, err
}

// ToolTerms words the terms the package pkg holds of the tool in language, or
// fails when they were never judged. pin is what the catalog installs the tool
// with: a release other than the one judged is told as unchecked.
func ToolTerms(pkg, tool, pin, language string) (*Terms, error) {
	ledger, err := readTerms(pkg)
	if err != nil {
		return nil, err
	}
	judged, found := ledger.Tools[tool]
	if !found {
		return nil, fmt.Errorf("%s has no terms in %s", tool, termsFile)
	}
	return ledger.words(judged, pin, base.Language(language)), nil
}

func (ledger termsLedger) words(judged toolTerms, pin, language string) *Terms {
	label := func(name string) string { return ledger.Labels[name][language] }
	pages := func(names []string) []TermsSource {
		var sources []TermsSource
		for _, name := range names {
			sources = append(sources, judged.Sources[name])
		}
		return sources
	}
	terms := &Terms{Judgment: judged.judgment(), Method: judged.method(), NeedsHub: !judged.signsInHere(), Provider: judged.Provider, Summary: judged.Summary[language], Position: ledger.Position[language],
		Checked:        strings.NewReplacer("{date}", judged.Checked, "{version}", judged.Version).Replace(label("checked")),
		MethodsHeading: label("methods"), RoutesHeading: label("routes"), Unread: label("unread")}
	if !pins(pin, judged.Version) {
		terms.Checked += " " + label("changed")
	}
	for _, name := range facts {
		if fact, told := judged.Facts[name]; told {
			terms.Facts = append(terms.Facts, TermsNote{label(name), fact.Text[language], pages(fact.Sources)})
		}
	}
	for _, method := range judged.Methods {
		state := "unsupported"
		if method.Login != "" {
			state = "supported"
		}
		terms.Methods = append(terms.Methods, TermsMethod{method.ID, method.Name[language], method.Billing[language], method.Login != "", label(state)})
	}
	for _, name := range uses {
		use, route := ledger.Uses[name], judged.Routes[name]
		worded := TermsRoute{Use: name, ID: route.ID, Name: use.Name[language], About: use.About[language],
			Status: route.Status, StatusText: ledger.Statuses[route.Status][language],
			Offer: route.Offer, OfferText: ledger.Offers[route.Offer][language], Sources: pages(route.Sources)}
		for _, note := range []struct {
			label       string
			own, shared text
		}{
			{"reason", route.Reason, use.Reason},
			{"open", route.Open, use.Open},
			{"guildbotics", route.GuildBotics, use.GuildBotics},
			{"user", route.User, use.User},
		} {
			said := note.own
			if said == nil {
				said = note.shared
			}
			if said != nil {
				worded.Notes = append(worded.Notes, TermsNote{label(note.label), said[language], nil})
			}
		}
		terms.Routes = append(terms.Routes, worded)
	}
	changes := make([]string, len(judged.Recheck))
	for i, change := range judged.Recheck {
		changes[i] = ledger.Recheck[change][language]
	}
	separator := ", "
	if language == "ja" {
		separator = "、"
	}
	terms.Recheck = TermsNote{label("recheck"), strings.Join(changes, separator), nil}
	return terms
}

// pins is whether an npm package or install script names exactly version.
func pins(pin, version string) bool {
	return strings.HasSuffix(pin, "@"+version) || strings.Contains(pin, " -s "+version+"\n")
}

// String is the terms as the CLI prints them before the tool is used.
func (t Terms) String() string {
	var out strings.Builder
	line := func(parts ...string) { out.WriteString(strings.Join(parts, "") + "\n") }
	pages := func(indent string, sources []TermsSource) {
		for _, source := range sources {
			unread := ""
			if source.Unread {
				unread = " (" + t.Unread + ")"
			}
			line(indent, source.Label, unread, " ", source.URL)
		}
	}
	line(t.Provider, ": ", t.Summary)
	line(t.Position)
	line(t.Checked)
	for _, fact := range t.Facts {
		line("\n", fact.Heading, "\n  ", fact.Text)
		pages("  ", fact.Sources)
	}
	line("\n", t.MethodsHeading)
	for _, method := range t.Methods {
		line("  - ", method.Name, " [", method.State, "]: ", method.Billing)
	}
	line("\n", t.RoutesHeading)
	for _, route := range t.Routes {
		line("  - ", route.Name, " [", route.StatusText, " / ", route.OfferText, "]")
		line("    ", route.About)
		for _, note := range route.Notes {
			line("    ", note.Heading, ": ", note.Text)
		}
		pages("    ", route.Sources)
	}
	line("\n", t.Recheck.Heading, "\n  ", t.Recheck.Text)
	return out.String()
}
