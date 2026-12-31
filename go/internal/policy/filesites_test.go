package policy

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// fileCalls are the calls that reach files past base.Area, and so follow the
// links below a .guildbotics, by package.
var fileCalls = map[string][]string{
	"os": {
		"Chmod", "Chtimes", "CopyFS", "Create", "CreateTemp", "DirFS", "Link", "Lstat", "Mkdir", "MkdirAll", "MkdirTemp",
		"Open", "OpenFile", "OpenInRoot", "OpenRoot", "ReadDir", "ReadFile", "Readlink", "Remove", "RemoveAll", "Rename",
		"Stat", "Symlink", "Truncate", "WriteFile",
	},
	"filepath": {"EvalSymlinks", "Glob", "Walk", "WalkDir"},
	"base":     {"AtomicWrite", "AtomicWriteMode", "HoldLock", "OpenDeletable", "PrivateDirectory", "ReadIfPresent", "ReadRegular", "RequestFile", "TryLock"},
}

// fileSite is the file call node makes, or the name of the managed directory
// it spells to make a path of.
func fileSite(node ast.Node) string {
	switch node := node.(type) {
	case *ast.SelectorExpr:
		if from, ok := node.X.(*ast.Ident); ok && slices.Contains(fileCalls[from.Name], node.Sel.Name) {
			return from.Name + "." + node.Sel.Name
		}
	case *ast.BasicLit:
		if node.Kind == token.STRING && strings.Contains(node.Value, ".guildbotics") {
			return "path"
		}
	}
	return ""
}

// TestFilesOfTheManagedDirectoryAreReachedThroughTheirArea finds file calls
// and paths of the managed directory that are new to the inventory.
func TestFilesOfTheManagedDirectoryAreReachedThroughTheirArea(t *testing.T) {
	// These neither know a workspace's settings and records nor are given one.
	apart := []string{"branvil", "policy", "protocol", "runner", "vm", "wire"}
	checkInventory(t, "file-sites.tsv", callSites(t, func(file string) bool {
		name, internal := strings.CutPrefix(file, "go/internal/")
		layer, _, _ := strings.Cut(name, "/")
		return internal && !slices.Contains(apart, layer)
	}, fileSite), "component", "managed", "device", "image", "clone", "transfer", "named", "asset", "fixture")
}
