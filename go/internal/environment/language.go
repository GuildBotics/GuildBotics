package environment

import (
	"context"
	"guildbotics/go/internal/base"
	"strings"
)

// UILanguage returns the host UI language as gettext names it.
func UILanguage(ctx context.Context, env base.LookupEnv) string { return base.UILanguage(ctx, env) }

// PosixTag is the first of the gettext variables that names a language.
func PosixTag(env base.LookupEnv) (string, bool) { return base.PosixTag(env) }

// TimeZone is the zone TZ names in env, else the zone the OS is set to
// (osZone, read afresh); UTC when the one that decides is no IANA name.
func TimeZone(env base.LookupEnv, osZone func() string) string {
	if configured, ok := env("TZ"); ok {
		if base.ValidTimeZone(configured) {
			return configured
		}
		return "UTC"
	}
	if zone := osZone(); base.ValidTimeZone(zone) {
		return zone
	}
	return "UTC"
}

// zoneOfLink is the zone /etc/localtime names by linking to it under a
// zoneinfo directory; "" for none.
func zoneOfLink(target string) string {
	_, zone, _ := strings.Cut(target, "zoneinfo/")
	return zone
}
