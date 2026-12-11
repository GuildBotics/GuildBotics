package environment

import (
	"context"
	_ "embed"
	"encoding/json/v2"
	"io/fs"
	"runtime"
	"strings"
	"sync"
	"time"

	"guildbotics"
	"guildbotics/go/internal/base"
)

// The language the host's operating system shows its user interface in, as
// a command's microVM is told it afresh: LANGUAGE in gettext's form (ja_JP),
// as the Python version tells it (guildbotics/utils/os_language.py).
//
// The Python version reads the OS's tag with langcodes, which replaces
// deprecated and macro codes in ways that depend on the whole tag. This reads
// the plain shape every OS gives -- a language, perhaps a script, perhaps a
// region -- and names no language for anything else, nor for a code
// langcodes would replace (language_aliases.json): an environment told no
// language says so, where one told another would speak it.

// languageAliases are the codes langcodes reads as other ones, and the whole
// tags it replaces.
var languageAliases = sync.OnceValue(func() map[string]map[string]bool {
	data, err := fs.ReadFile(guildbotics.Assets, "crates/gb-environment/src/language_aliases.json")
	var table map[string][]string
	if err == nil {
		err = json.Unmarshal(data, &table)
	}
	if err != nil {
		panic(err)
	}
	sets := map[string]map[string]bool{}
	for kind, codes := range table {
		sets[kind] = map[string]bool{}
		for _, code := range codes {
			sets[kind][code] = true
		}
	}
	return sets
})

// defaultsTimeout is how long macOS may take to say its languages.
const defaultsTimeout = 2 * time.Second

// UILanguage is the OS's UI language as gettext names it, read afresh; ""
// when the OS names none this reads. Env is the process's environment,
// which names it on Linux.
func UILanguage(ctx context.Context, env base.LookupEnv) string {
	var tag string
	var ok bool
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(ctx, defaultsTimeout)
		defer cancel()
		output, err := base.Command(ctx, "/usr/bin/defaults", []string{"read", "-g", "AppleLanguages"}, []string{}, "/").Output()
		if err == nil {
			tag, ok = macOSTag(base.UTF8Lossy(output))
		}
	case "windows":
		// Windows keeps the language in its own settings, not read yet:
		// the environment is told none rather than another.
	default:
		tag, ok = PosixTag(env)
	}
	if !ok {
		return ""
	}
	return gettextName(tag)
}

// macOSTag is the first tag of the languages macOS lists (defaults read -g
// AppleLanguages).
func macOSTag(stdout string) (string, bool) {
	for line := range strings.Lines(stdout) {
		candidate := strings.Trim(strings.TrimRight(line, "\r\n"), " \t\",();")
		if looksLikeTag(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// looksLikeTag is [A-Za-z]{2,3}(?:[-_][A-Za-z0-9]+)*, as the Python version
// matches it.
func looksLikeTag(candidate string) bool {
	parts := strings.Split(strings.ReplaceAll(candidate, "_", "-"), "-")
	if len(parts[0]) < 2 || len(parts[0]) > 3 || !allBytes(parts[0], isASCIILetter) {
		return false
	}
	for _, part := range parts[1:] {
		if part == "" || !allBytes(part, func(b byte) bool { return isASCIILetter(b) || isDigit(b) }) {
			return false
		}
	}
	return true
}

// PosixTag is the first of the gettext variables that names a language.
func PosixTag(env base.LookupEnv) (string, bool) {
	for _, name := range []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		if value, ok := env(name); ok && value != "" {
			first, _, _ := strings.Cut(value, ":")
			return first, true
		}
	}
	return "", false
}

// gettextName is the language tag names, as gettext names it (ja_JP); ""
// for a tag that names none, or one this does not read as the Python
// version does.
func gettextName(tag string) string {
	tag, _, _ = strings.Cut(tag, ".")
	tag, _, _ = strings.Cut(tag, "@")
	subtags := strings.Split(strings.ReplaceAll(tag, "_", "-"), "-")
	language := asciiLower(subtags[0])
	aliases := languageAliases()
	if len(language) < 2 || len(language) > 3 || !allBytes(language, isASCIILetter) || language == "und" ||
		aliases["languages"][language] {
		return ""
	}
	subtags = subtags[1:]
	if len(subtags) > 0 && len(subtags[0]) == 4 && allBytes(subtags[0], isASCIILetter) {
		subtags = subtags[1:]
	}
	switch {
	case len(subtags) == 0:
		return language
	case len(subtags) > 1:
		return ""
	}
	region := subtags[0]
	switch {
	case len(region) == 2 && allBytes(region, isASCIILetter):
		region = strings.Map(func(r rune) rune { return r &^ 0x20 }, region)
	case len(region) == 3 && allBytes(region, isDigit):
	default:
		return ""
	}
	if aliases["regions"][region] || aliases["tags"][language+"-"+asciiLower(region)] {
		return ""
	}
	return language + "_" + region
}

func allBytes(s string, f func(byte) bool) bool {
	for i := range len(s) {
		if !f(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// asciiLower lowers ASCII letters only, as Rust's to_ascii_lowercase does.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// zoneNames are the IANA time zone names, links included, as chrono-tz has
// them: Go's lib/time/zoneinfo.zip without "Factory".
//
//go:embed language_zones.txt
var zoneNames string

var knownZones = sync.OnceValue(func() map[string]bool {
	zones := map[string]bool{}
	for _, name := range strings.Fields(zoneNames) {
		zones[name] = true
	}
	return zones
})

// validZone is a name of the IANA database, spelled as it is there.
func validZone(zone string) bool { return knownZones()[zone] }

// TimeZone is the zone TZ names in env, else the zone the OS is set to
// (osZone, read afresh); UTC when the one that decides is no IANA name.
func TimeZone(env base.LookupEnv, osZone func() string) string {
	if configured, ok := env("TZ"); ok {
		if validZone(configured) {
			return configured
		}
		return "UTC"
	}
	if zone := osZone(); validZone(zone) {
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
