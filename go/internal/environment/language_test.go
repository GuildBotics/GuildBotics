package environment

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
)

func lookupIn(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestEachEnvironmentRereadsHostIANAZoneAndUnknownOrUnreadableIsUTC(t *testing.T) {
	t.Parallel()
	unset := lookupIn(nil)
	for _, zone := range []string{"Asia/Tokyo", "America/Los_Angeles"} {
		if got := TimeZone(unset, func() string { return zone }); got != zone {
			t.Errorf("%s: %s", zone, got)
		}
	}
	for _, zone := range []string{"", "Not/A_Zone", "Tokyo Standard Time"} {
		if got := TimeZone(unset, func() string { return zone }); got != "UTC" {
			t.Errorf("%q: %s", zone, got)
		}
	}
	mustNotAsk := func() string { t.Error("TZ must win"); return "" }
	if got := TimeZone(lookupIn(map[string]string{"TZ": "America/New_York"}), mustNotAsk); got != "America/New_York" {
		t.Error(got)
	}
	if got := TimeZone(lookupIn(map[string]string{"TZ": "Not/A_Zone"}), mustNotAsk); got != "UTC" {
		t.Error(got)
	}
	// The OS's own source: the zone /etc/localtime links to.
	for target, zone := range map[string]string{
		"/var/db/timezone/zoneinfo/Asia/Tokyo": "Asia/Tokyo",
		"../usr/share/zoneinfo/Europe/Berlin":  "Europe/Berlin",
		"/usr/share/zoneinfo/posix/Asia/Tokyo": "posix/Asia/Tokyo",
		"/etc/localtime-copy":                  "",
	} {
		if got := zoneOfLink(target); got != zone {
			t.Errorf("%s: %q", target, got)
		}
	}
}

func TestOnlyKnownIANANamesAreAcceptedAsConfiguredZones(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"", "../etc/passwd", "/etc/passwd", "zone.tab", "Not/A_Zone", "asia/tokyo", "Local", "Factory"} {
		if base.ValidTimeZone(zone) {
			t.Errorf("%q", zone)
		}
	}
	for _, zone := range []string{"UTC", "Asia/Tokyo", "America/New_York", "US/Eastern"} {
		if !base.ValidTimeZone(zone) {
			t.Errorf("%q", zone)
		}
	}
}

func TestValidIANAOverrideIsIndependentOfTheNativeZone(t *testing.T) {
	t.Parallel()
	native := func() string { return "Asia/Tokyo" }
	if got := TimeZone(lookupIn(map[string]string{"TZ": "America/New_York"}), native); got != "America/New_York" {
		t.Error(got)
	}
	if got := TimeZone(lookupIn(map[string]string{"TZ": "Not/A_Zone"}), native); got != "UTC" {
		t.Error(got)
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
