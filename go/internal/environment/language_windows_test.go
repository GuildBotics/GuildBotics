package environment

import (
	"testing"

	"guildbotics/go/internal/base"
)

// Windows names its zones in its registry; each is told as CLDR maps it,
// a name the zone check accepts.
func TestWindowsZonesAreToldByTheirIANANames(t *testing.T) {
	t.Parallel()
	if windowsZones["Tokyo Standard Time"] != "Asia/Tokyo" || windowsZones["W. Europe Standard Time"] != "Europe/Berlin" {
		t.Error(windowsZones["Tokyo Standard Time"], windowsZones["W. Europe Standard Time"])
	}
	for windows, zone := range windowsZones {
		if !base.ValidTimeZone(zone) {
			t.Errorf("%s: %s", windows, zone)
		}
	}
}
