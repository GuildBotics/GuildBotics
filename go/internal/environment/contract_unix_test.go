//go:build unix

package environment

import (
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/workspace"
)

func symlinkAt(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestUntraversableProtectedTargetsCloseNamesWithoutStoppingOtherWork(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".ssh", ".config/gh", ".local/share/keyrings"} {
		for _, file := range []bool{false, true} {
			for _, tail := range []string{"../ordinary", "child"} {
				dir := t.TempDir()
				protected := filepath.Join(dir, "home", name)
				mkdirs(t, filepath.Dir(protected))
				obstacle := filepath.Join(dir, "obstacle")
				if file {
					if err := os.WriteFile(obstacle, []byte("not a directory"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				// The link's destination is spelled as written: ".." after
				// the obstacle is not resolved first.
				symlinkAt(t, obstacle+"/"+tail, protected)
				ordinary := filepath.Join(dir, "ordinary")
				mkdirs(t, ordinary)
				denied := protectedNames(protected)
				if _, err := ValidateMountSource(ordinary, denied); err != nil {
					t.Errorf("%s %v %s: %v %v", name, file, tail, denied, err)
				}
				for _, blocked := range []string{filepath.Dir(protected), obstacle} {
					if _, err := ValidateMountSource(blocked, denied); err == nil {
						t.Errorf("%s %v %s: %s passed %v", name, file, tail, blocked, denied)
					}
				}
			}
		}
	}
}

func TestProtectedRootsIncludeCredentialAliasesAndRegisteredWorkspaces(t *testing.T) {
	root := hostRoot(t)
	home, other := filepath.Join(root, "home"), filepath.Join(root, "other")
	target := filepath.Join(root, "destination")
	mkdirs(t, home, target, other)
	symlinkAt(t, target, filepath.Join(home, ".ssh"))
	data := t.TempDir()
	if err := workspace.Register(data, other); err != nil {
		t.Fatal(err)
	}
	deniedRoots := func() []string {
		registered, err := workspace.Registered(data)
		if err != nil {
			t.Fatal(err)
		}
		return protectedDirectories(home, filepath.Join(root, "workspace"), registered)
	}
	denied := deniedRoots()
	for _, path := range []string{home, target, other} {
		if _, err := ValidateMountSource(path, denied); !refused(err) {
			t.Errorf("unprotected %s: %v", path, err)
		}
	}
	if _, err := workspace.Unregister(data, other); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateMountSource(other, deniedRoots()); err != nil {
		t.Fatal(err)
	}
}
