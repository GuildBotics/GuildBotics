package branvil

import (
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// ValidWorkspaceName reports whether a name belongs to the code host namespace.
func ValidWorkspaceName(name string) bool { return validName(name) }

// BindExecutionRoots binds the legacy execution paths in an offline store.
// Repeating the upgrade preserves any path already assigned there.
func BindExecutionRoots(dataDir string, roots map[string]string) error {
	if len(roots) == 0 {
		return nil
	}
	db, found, err := openOffline(dataDir, io.Discard, store.OpenExisting)
	if err != nil || !found {
		return err
	}
	defer db.Close()
	return db.Write(func(w *store.Writer) error {
		workspaces, err := store.PrefixAll[Workspace](&w.Reader, store.Workspaces, nil)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(roots)) {
			// Windows can hold one directory in two cases.
			if !slices.ContainsFunc(workspaces, func(w Workspace) bool {
				return w.ExecutionRoot != nil && base.SamePath(*w.ExecutionRoot, roots[name])
			}) {
				if err := registerExecutionRoot(w, roots[name], name, true); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// LegacyItemURL rewrites a structured link to this machine's old item page.
func LegacyItemURL(value string) (string, bool) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" || u.User != nil ||
		!slices.Contains([]string{"127.0.0.1", "::1", "localhost"}, strings.ToLower(u.Hostname())) {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) != 5 || !validName(parts[0]) || !validName(parts[1]) || parts[2] != "-" || parts[4] == "" ||
		!slices.Contains([]string{"tickets", "pulls", "commits", "jobs"}, parts[3]) {
		return "", false
	}
	u.RawPath = "/workspaces/" + parts[0] + "/repos/" + parts[1] + "/" + parts[3] + "/" + parts[4]
	u.Path, _ = url.PathUnescape(u.RawPath)
	return u.String(), true
}
