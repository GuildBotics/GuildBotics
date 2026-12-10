package hubcli

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// The host's UI language and time zone, which every command's guest is told
// afresh, as gb-environment's language.rs reads them. Not ported yet: the
// codes langcodes would replace (language_aliases.json), which this names
// as they are, and Windows' own settings, where the language is none and
// the zone UTC.

// hostLocale is the host's UI language as gettext names it ("" when the
// operating system names none) and its IANA time zone.
func hostLocale(ctx context.Context) (string, string) {
	tag, ok := osTag(ctx)
	language := ""
	if ok {
		language = gettextName(tag)
	}
	return language, timeZone(os.LookupEnv, func() string {
		target, err := os.Readlink("/etc/localtime")
		if err != nil {
			return ""
		}
		_, zone, _ := strings.Cut(target, "zoneinfo/")
		return zone
	})
}

// defaultsTimeout is how long macOS may take to say its languages.
const defaultsTimeout = 2 * time.Second

// osTag is the language tag the operating system's UI is in.
func osTag(ctx context.Context) (string, bool) {
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(ctx, defaultsTimeout)
		defer cancel()
		output, err := base.Command(ctx, "/usr/bin/defaults", []string{"read", "-g", "AppleLanguages"}, []string{}, "/").Output()
		if err != nil {
			return "", false
		}
		return macOSTag(string(output))
	case "windows":
		return "", false
	}
	return posixTag(os.LookupEnv)
}

// macOSTag is the first tag of the languages macOS lists.
func macOSTag(stdout string) (string, bool) {
	for line := range strings.Lines(stdout) {
		candidate := strings.Trim(line, " \t\",();\r\n")
		if looksLikeTag(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// looksLikeTag is [A-Za-z]{2,3}(?:[-_][A-Za-z0-9]+)*.
func looksLikeTag(candidate string) bool {
	parts := strings.Split(strings.ReplaceAll(candidate, "_", "-"), "-")
	if len(parts[0]) < 2 || len(parts[0]) > 3 || !all(parts[0], isLetter) {
		return false
	}
	for _, part := range parts[1:] {
		if part == "" || !all(part, func(b byte) bool { return isLetter(b) || isDigit(b) }) {
			return false
		}
	}
	return true
}

// posixTag is the first of the gettext variables that names a language.
func posixTag(env base.LookupEnv) (string, bool) {
	for _, name := range []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if value, ok := env(name); ok && value != "" {
			first, _, _ := strings.Cut(value, ":")
			return first, true
		}
	}
	return "", false
}

// gettextName is the language tag names, as gettext names it (ja_JP); ""
// for a tag that names none.
func gettextName(tag string) string {
	tag, _, _ = strings.Cut(tag, ".")
	tag, _, _ = strings.Cut(tag, "@")
	subtags := strings.Split(strings.ReplaceAll(tag, "-", "_"), "_")
	language := strings.ToLower(subtags[0])
	if len(language) < 2 || len(language) > 3 || !all(language, isLetter) || language == "und" {
		return ""
	}
	subtags = subtags[1:]
	if len(subtags) > 0 && len(subtags[0]) == 4 && all(subtags[0], isLetter) {
		subtags = subtags[1:]
	}
	if len(subtags) == 0 {
		return language
	}
	region := subtags[0]
	switch {
	case len(subtags) > 1:
		return ""
	case len(region) == 2 && all(region, isLetter):
		return language + "_" + strings.ToUpper(region)
	case len(region) == 3 && all(region, isDigit):
		return language + "_" + region
	}
	return ""
}

// timeZone is the zone TZ names, else the host's own; UTC when the one
// that decides is no known IANA name.
func timeZone(env base.LookupEnv, host func() string) string {
	if configured, ok := env("TZ"); ok {
		if validZone(configured) {
			return configured
		}
		return "UTC"
	}
	if zone := host(); validZone(zone) {
		return zone
	}
	return "UTC"
}

// validZone is a zone of the IANA database.
func validZone(zone string) bool {
	if zone == "" || zone == "Local" {
		return false
	}
	_, err := time.LoadLocation(zone)
	return err == nil
}

func all(s string, f func(byte) bool) bool {
	for i := range len(s) {
		if !f(s[i]) {
			return false
		}
	}
	return true
}

func isLetter(b byte) bool { return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' }
func isDigit(b byte) bool  { return '0' <= b && b <= '9' }
