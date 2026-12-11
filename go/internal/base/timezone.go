package base

import (
	_ "embed"
	"strings"
	"sync"
)

// zoneNames are the IANA time zone names, links included, as chrono-tz has
// them: Go's lib/time/zoneinfo.zip without "Factory".
//
//go:embed time_zones.txt
var zoneNames string

var knownZones = sync.OnceValue(func() map[string]bool {
	zones := map[string]bool{}
	for _, name := range strings.Fields(zoneNames) {
		zones[name] = true
	}
	return zones
})

// ValidTimeZone reports whether zone matches an IANA name exactly.
func ValidTimeZone(zone string) bool { return knownZones()[zone] }
