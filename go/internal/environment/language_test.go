package environment

import (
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
