//go:build !windows

package environment

import "os"

// OSTimeZone is the zone the OS is set to: what /etc/localtime links to
// under a zoneinfo directory; "" when it cannot be read.
func OSTimeZone() string {
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	return zoneOfLink(target)
}
