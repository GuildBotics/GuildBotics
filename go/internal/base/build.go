// Package base ports gb-base: where the machine's records are, host paths,
// file locks, shared writes and the build's version.
package base

// scripts/go-build.sh sets both at link time.
var (
	buildVersion = "0.1.0+unknown"
	sourceRoot   = ""
)

// BuildVersion is 0.1.0+<commit>, with .dev when tracked files differ from it.
func BuildVersion() string { return buildVersion }

// SourceRoot is the source tree the build was made from, for the files read
// from it at run time; empty in test binaries.
func SourceRoot() string { return sourceRoot }
