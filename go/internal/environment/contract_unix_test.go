//go:build unix

package environment

import (
	"os"
	"path/filepath"
	"testing"
)

func symlinkAt(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestUnresolvedProtectedAliasesCloseNamesWithoutBlockingUnrelatedWork(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"self", "mutual", "broken", "file"} {
		dir := t.TempDir()
		home := filepath.Join(dir, "home")
		mkdirs(t, home)
		target := filepath.Join(dir, "target")
		if shape == "file" {
			if err := os.WriteFile(target, []byte("file"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		destination := target
		if shape == "self" {
			destination = filepath.Join(home, ".ssh")
		}
		symlinkAt(t, destination, filepath.Join(home, ".ssh"))
		if shape == "mutual" {
			symlinkAt(t, filepath.Join(home, ".ssh"), target)
		}
		access, err := Resolve(Exposure{Workspace: filepath.Join(dir, "workspace"), Home: home})
		if err != nil {
			t.Fatal(shape, err)
		}
		work := filepath.Join(dir, "work")
		mkdirs(t, work)
		if _, err := ValidateSource(work, access.Denied, true, false); err != nil {
			t.Error(shape, err)
		}
		if _, err := ValidateSource(home, access.Denied, true, false); !refused(err) {
			t.Error(shape, err)
		}
		// A self-link never names this unrelated absent target.
		if _, err := ValidateSource(target, access.Denied, true, true); (err == nil) != (shape == "self") {
			t.Error(shape, err)
		}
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
				if _, err := ValidateSource(ordinary, denied, true, false); err != nil {
					t.Errorf("%s %v %s: %v %v", name, file, tail, denied, err)
				}
				for _, blocked := range []string{filepath.Dir(protected), obstacle} {
					if _, err := ValidateSource(blocked, denied, true, true); err == nil {
						t.Errorf("%s %v %s: %s passed %v", name, file, tail, blocked, denied)
					}
				}
			}
		}
	}
}

func TestLocalDenyAliasProtectsBothSpellingAndTargetAndCannotDenyHome(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home, private := filepath.Join(dir, "home"), filepath.Join(dir, "private")
	mkdirs(t, home, private)
	symlinkAt(t, private, filepath.Join(home, "deny"))
	workspace := filepath.Join(dir, "workspace")
	put(t, workspace, localGrants, "deny: [deny]")
	access, err := Resolve(Exposure{Workspace: workspace, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{home, private} {
		if _, err := ValidateSource(path, access.Denied, true, false); !refused(err) {
			t.Error(path, err)
		}
	}
	if err := os.Remove(filepath.Join(home, "deny")); err != nil {
		t.Fatal(err)
	}
	symlinkAt(t, home, filepath.Join(home, "deny"))
	if _, err := Resolve(Exposure{Workspace: workspace, Home: home}); keyOf(err) != grantKeys+"deny_too_broad" || !refused(err) {
		t.Error(err)
	}
}

func TestCredentialAliasTargetsRemainProtectedIndependentlyOfSupportedTools(t *testing.T) {
	t.Parallel()
	for _, name := range credentialRoots {
		root := t.TempDir()
		home := filepath.Join(root, "home")
		protected := filepath.Join(home, name)
		target := filepath.Join(root, "credential-store")
		mkdirs(t, filepath.Dir(protected), target)
		symlinkAt(t, target, protected)
		if err := ClientDirectory(target, home, nil); !refused(err) {
			t.Error(name, err)
		}
		_, err := ResolveValues(Exposure{Workspace: filepath.Join(root, "workspace"), Home: home}, SharedGrants{},
			LocalGrants{Paths: []Grant{{Path: target, Access: AccessRead}}}, func(string) error { return nil })
		if key := keyOf(err); key != "safe_paths.protected_credentials" && key != "safe_paths.protected_local" {
			t.Error(name, err)
		}
	}
}

func TestClientProtectsAliasTargetsForSensitiveAndRegisteredRoots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home, workspace := filepath.Join(root, "home"), filepath.Join(root, "workspace")
	mkdirs(t, home, workspace)
	protectedRoots := []string{filepath.Join(workspace, ".guildbotics")}
	for _, name := range sensitive {
		protectedRoots = append(protectedRoots, filepath.Join(home, name))
	}
	target := filepath.Join(root, "target")
	for _, protected := range protectedRoots {
		mkdirs(t, filepath.Dir(protected))
		symlinkAt(t, target, protected)
		if err := ClientDirectory(target, home, []string{workspace}); !refused(err) {
			t.Error(protected, err)
		}
		if err := os.Remove(protected); err != nil {
			t.Fatal(err)
		}
	}
}

func TestASensitiveAliasProtectsTheDestinationToo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	mkdirs(t, filepath.Join(home, "keys"))
	symlinkAt(t, "keys", filepath.Join(home, ".ssh"))
	workspace := filepath.Join(dir, "workspace")
	put(t, workspace, sharedGrants, "documents:\n  - path: keys\n    access: read\n")
	if _, err := Resolve(Exposure{Workspace: workspace, Home: home, Create: true}); !refused(err) {
		t.Error(err)
	}
}
