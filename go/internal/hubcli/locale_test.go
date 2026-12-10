package hubcli

import "testing"

func lookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestEachEnvironmentRereadsHostIANAZoneAndUnknownOrUnreadableIsUTC(t *testing.T) {
	t.Parallel()
	unset := lookup(nil)
	for _, zone := range []string{"Asia/Tokyo", "America/Los_Angeles"} {
		if got := timeZone(unset, func() string { return zone }); got != zone {
			t.Errorf("%s: %s", zone, got)
		}
	}
	for _, zone := range []string{"", "Not/A_Zone", "Tokyo Standard Time"} {
		if got := timeZone(unset, func() string { return zone }); got != "UTC" {
			t.Errorf("%q: %s", zone, got)
		}
	}
	mustNotAsk := func() string { t.Error("TZ must win"); return "" }
	if got := timeZone(lookup(map[string]string{"TZ": "America/New_York"}), mustNotAsk); got != "America/New_York" {
		t.Error(got)
	}
	if got := timeZone(lookup(map[string]string{"TZ": "Not/A_Zone"}), mustNotAsk); got != "UTC" {
		t.Error(got)
	}
}

func TestOnlyKnownIANANamesAreAcceptedAsConfiguredZones(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"", "../etc/passwd", "/etc/passwd", "zone.tab", "Not/A_Zone"} {
		if validZone(zone) {
			t.Errorf("%q", zone)
		}
	}
	for _, zone := range []string{"UTC", "Asia/Tokyo", "America/New_York"} {
		if !validZone(zone) {
			t.Errorf("%q", zone)
		}
	}
}

func TestValidIANAOverrideIsIndependentOfTheNativeZone(t *testing.T) {
	t.Parallel()
	native := func() string { return "Asia/Tokyo" }
	if got := timeZone(lookup(map[string]string{"TZ": "America/New_York"}), native); got != "America/New_York" {
		t.Error(got)
	}
	if got := timeZone(lookup(map[string]string{"TZ": "Not/A_Zone"}), native); got != "UTC" {
		t.Error(got)
	}
}

// The language the guest is told is the operating system's, as gettext
// names it, or none.
func TestTheUILanguageIsTheGettextNameOfTheOSTag(t *testing.T) {
	t.Parallel()
	for tag, want := range map[string]string{
		"ja-JP": "ja_JP", "en_US.UTF-8": "en_US", "zh-Hant-TW": "zh_TW", "es-419": "es_419", "fr": "fr",
		"und": "", "C": "", "ja-JP-x": "", "en-": "",
	} {
		if got := gettextName(tag); got != want {
			t.Errorf("%q: %q", tag, got)
		}
	}
	if tag, ok := macOSTag("(\n    \"ja-JP\",\n    \"en-JP\"\n)\n"); !ok || tag != "ja-JP" {
		t.Errorf("%q", tag)
	}
	if tag, ok := posixTag(lookup(map[string]string{"LANGUAGE": "", "LANG": "ja_JP.UTF-8:en"})); !ok || tag != "ja_JP.UTF-8" {
		t.Errorf("%q", tag)
	}
}
