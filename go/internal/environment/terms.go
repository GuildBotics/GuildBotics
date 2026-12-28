package environment

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// text is one paragraph in each language of the screens.
type text map[string]string

// guidance is what a person reads in Markdown, a text for each paragraph. One
// starts with its heading in bold.
type guidance []text

func (g guidance) in(language string) string {
	paragraphs := make([]string, len(g))
	for i, paragraph := range g {
		paragraphs[i] = paragraph[language]
	}
	return strings.Join(paragraphs, "\n\n")
}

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

type toolTerms struct {
	// Version is the release that was judged.
	Version string `json:"version"`
	// Revision is raised when something a person agreed to by choosing the
	// tool changed, other than a judgment: they are asked to choose again.
	Revision int      `json:"revision"`
	Checked  string   `json:"checked"`
	Title    text     `json:"title"`
	Basic    guidance `json:"basic"`
	Details  guidance `json:"details"`
	Links    []struct {
		Label text   `json:"label"`
		URL   string `json:"url"`
	} `json:"links"`
	// Method is the one way to sign in that GuildBotics uses. Login is the
	// format in which the catalog says the login is kept.
	Method struct {
		ID      string `json:"id"`
		Login   string `json:"login"`
		Name    text   `json:"name"`
		Billing text   `json:"billing"`
	} `json:"method"`
	Sources map[string]TermsSource `json:"sources"`
	Routes  map[string]termsRoute  `json:"routes"`
}

// termsLedger is the one record of the terms the AI CLI tools are used under:
// the judgment of each route and the sentences that explain it.
type termsLedger struct {
	Common   guidance        `json:"common"`
	Labels   map[string]text `json:"labels"`
	Statuses map[string]text `json:"statuses"`
	Offers   map[string]text `json:"offers"`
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

// TermsNote is a sentence under its heading.
type TermsNote struct {
	Heading string `json:"heading"`
	Text    string `json:"text"`
}

// TermsLink is a page a person can read on.
type TermsLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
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
	// MethodName and MethodBilling word the way to sign in.
	MethodName    string `json:"method_name"`
	MethodBilling string `json:"method_billing"`
	// NeedsHub is whether no other machine gets the tool unless the Hub does,
	// which keeps its login.
	NeedsHub bool `json:"needs_hub"`
	// Common, the same for every tool, Basic and Details are Markdown.
	Title         string       `json:"title"`
	Common        string       `json:"common"`
	Basic         string       `json:"basic"`
	Details       string       `json:"details"`
	Checked       string       `json:"checked"`
	Links         []TermsLink  `json:"links"`
	RoutesHeading string       `json:"routes_heading"`
	Routes        []TermsRoute `json:"routes"`
	Unread        string       `json:"unread"`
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
	terms := &Terms{Judgment: judged.judgment(), Method: judged.Method.ID, MethodName: judged.Method.Name[language], MethodBilling: judged.Method.Billing[language], NeedsHub: !judged.signsInHere(),
		Title: judged.Title[language], Common: ledger.Common.in(language), Basic: judged.Basic.in(language), Details: judged.Details.in(language),
		Checked:       strings.NewReplacer("{date}", judged.Checked, "{version}", judged.Version).Replace(label("checked")),
		RoutesHeading: label("routes"), Unread: label("unread")}
	if !pins(pin, judged.Version) {
		terms.Checked += " " + label("changed")
	}
	for _, link := range judged.Links {
		terms.Links = append(terms.Links, TermsLink{link.Label[language], link.URL})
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
				worded.Notes = append(worded.Notes, TermsNote{label(note.label), said[language]})
			}
		}
		terms.Routes = append(terms.Routes, worded)
	}
	return terms
}

// pins is whether an npm package or install script names exactly version.
func pins(pin, version string) bool {
	return strings.HasSuffix(pin, "@"+version) || strings.Contains(pin, " -s "+version+"\n")
}

// The Markdown of the guidance that a terminal does not show as such.
var (
	termsLink    = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	termsHeading = regexp.MustCompile(`(?m)^\*\*(.+?)\*\*[ 　]`)
)

// plain words the guidance for a terminal.
func plain(markdown string) string {
	return termsHeading.ReplaceAllString(termsLink.ReplaceAllString(markdown, "$1 <$2>"), "$1\n")
}

// String is the terms as the CLI prints them before the tool is used.
func (t Terms) String() string {
	var out strings.Builder
	line := func(parts ...string) { out.WriteString(strings.Join(parts, "") + "\n") }
	line(plain(t.Common), "\n\n", t.Title, "\n\n", plain(t.Basic), "\n\n", plain(t.Details), "\n\n", t.Checked, "\n")
	for _, link := range t.Links {
		line("- ", link.Label, " <", link.URL, ">")
	}
	line("\n", t.RoutesHeading)
	for _, route := range t.Routes {
		line("  - ", route.Name, " [", route.StatusText, " / ", route.OfferText, "]")
		line("    ", route.About)
		for _, note := range route.Notes {
			line("    ", note.Heading, ": ", note.Text)
		}
		for _, source := range route.Sources {
			unread := ""
			if source.Unread {
				unread = " (" + t.Unread + ")"
			}
			line("    ", source.Label, unread, " <", source.URL, ">")
		}
	}
	return out.String()
}
