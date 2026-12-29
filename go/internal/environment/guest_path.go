package environment

import (
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/vm"
)

const (
	// CodeRoot is where the code every microVM mounts is inside it.
	CodeRoot = "/opt/guildbotics/code/guildbotics"
	// GuestHome is the home of every microVM: its own, at a path no host
	// has, so a path under it is never taken for the host's.
	GuestHome = "/opt/guildbotics/home"
	// GoCacheDir is where a member's Go build cache is mounted. A host path
	// may hold a ":", at which Go splits GOPATH.
	GoCacheDir = "/opt/guildbotics/go-cache"
	// resolvedDir holds the resolved guest the entry reads.
	resolvedDir = "/run/guildbotics/resolved"
)

// reserved are the paths the microVM keeps for itself, which no host path
// may overlap.
var reserved = []string{"/opt/guildbotics", "/run/guildbotics"}

// EntryArgv starts the guest entry.
var EntryArgv = GuestArgv("guildbotics.guest.entry")

// GuestArgv keeps the working checkout from shadowing the mounted guest package.
func GuestArgv(module string, args ...string) []string {
	return append([]string{"/opt/guildbotics/venv/bin/python", "-B", "-P", "-m", module}, args...)
}

// GuestPath is where the host path is inside a microVM: a POSIX path as it
// is spelled, a Windows drive's as /c/....
func GuestPath(path string) (string, error) {
	refused := func(name string, params ...string) error {
		return &vm.Failure{Key: "intelligences.agent_environment.runtime." + name, Params: params}
	}
	if !utf8.ValidString(path) {
		return "", refused("unnamed_path", "path", strings.ToValidUTF8(path, "\uFFFD"))
	}
	if strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
		return "", refused("network_path", "path", path)
	}
	if len(path) >= 3 && isASCIILetter(path[0]) && path[1] == ':' && (path[2] == '/' || path[2] == '\\') {
		guest := "/" + strings.ToLower(path[:1])
		for _, part := range strings.FieldsFunc(path[3:], func(r rune) bool { return r == '/' || r == '\\' }) {
			if part != "." {
				guest += "/" + part
			}
		}
		return guest, nil
	}
	if !strings.HasPrefix(path, "/") {
		return "", refused("not_absolute_path", "path", path)
	}
	// Containing a reserved path or contained by one alike, by components.
	names := components(path)
	for _, kept := range reserved {
		keptNames := components(kept)
		n := min(len(names), len(keptNames))
		if slices.Equal(names[:n], keptNames[:n]) {
			return "", refused("reserved_path", "path", path, "reserved", kept)
		}
	}
	return path, nil
}

// components are the names of a POSIX path, as Rust's Path reads them.
func components(path string) []string {
	return slices.DeleteFunc(strings.Split(path, "/"), func(name string) bool { return name == "" || name == "." })
}

func isASCIILetter(b byte) bool { return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' }
