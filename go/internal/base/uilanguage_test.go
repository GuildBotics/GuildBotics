package base

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func lookupIn(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

// The microVM is told the host's UI language as the Python version tells it:
// records/golden/environment.json, which
// tests/guildbotics/test_environment_golden.py checks against the Python
// version.
type languageGolden struct {
	Tags []struct {
		Tag      string  `json:"tag"`
		Expected *string `json:"expected"`
	} `json:"tags"`
	MacOS []struct {
		Stdout   string  `json:"stdout"`
		Expected *string `json:"expected"`
	} `json:"macos"`
	Posix []struct {
		Environ  map[string]string `json:"environ"`
		Expected *string           `json:"expected"`
	} `json:"posix"`
}

func goldenLanguages(t *testing.T) languageGolden {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "records", "golden", "environment.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden languageGolden
	if err := json.Unmarshal(text, &golden); err != nil {
		t.Fatal(err)
	}
	return golden
}

// declined are tags this names no language for, which the Python version
// names: deprecated or macro codes langcodes replaces, regions and whole
// tags it replaces, and tags of more than a language, a script and a region.
var declined = []string{
	"ja-JP-u-ca-japanese", "en-GB-oxendict", "iw-IL", "in", "x-klingon", "i-klingon", "art-lojban",
	"sgn-BE-FR", "en-US-x-private", "123", "de-DE-1996", "mo", "sh", "tl", "ja-999", "en-UK", "zh-yue",
	"sh-BA", "en-1234", "sgn-BR", "sgn_de", "sgn-US.UTF-8", "no-bok", "en-GB-oed",
}

// named is the value a fixture expects, "" for null.
func named(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestATagNamesThePythonVersionsLanguageOrNone(t *testing.T) {
	t.Parallel()
	for _, c := range goldenLanguages(t).Tags {
		got := gettextName(c.Tag)
		if slices.Contains(declined, c.Tag) {
			if got != "" || c.Expected == nil {
				t.Errorf("%s: %q, declined needlessly: %v", c.Tag, got, c.Expected == nil)
			}
		} else if got != named(c.Expected) {
			t.Errorf("%s: %q, want %q", c.Tag, got, named(c.Expected))
		}
	}
}

func TestMacOSNamesThePythonVersionsTag(t *testing.T) {
	t.Parallel()
	for _, c := range goldenLanguages(t).MacOS {
		if tag, ok := macOSTag(c.Stdout); tag != named(c.Expected) || ok != (c.Expected != nil) {
			t.Errorf("%q: %q", c.Stdout, tag)
		}
	}
}

func TestTheVariablesNameThePythonVersionsTag(t *testing.T) {
	t.Parallel()
	for _, c := range goldenLanguages(t).Posix {
		if tag, ok := PosixTag(lookupIn(c.Environ)); tag != named(c.Expected) || ok != (c.Expected != nil) {
			t.Errorf("%v: %q", c.Environ, tag)
		}
	}
}
