package client

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config/keychain"
)

type cleanupKeychainItem struct {
	keychain.Item
	remove func() error
}

func (item cleanupKeychainItem) Delete() error { return item.remove() }

func TestInstallOnlyDeletesListedDesktopCopiesAfterConfirmation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install on Windows also changes the user's registry")
	}
	for _, tc := range []struct {
		name, stdin   string
		keychainError error
	}{
		{name: "EOF"},
		{name: "locked keychain", stdin: "DELETE\n", keychainError: keychain.ErrLocked},
		{name: "confirmed", stdin: "DELETE\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := basetest.NewEnv(t)
			home, err := filepath.EvalSymlinks(env.Home)
			if err != nil {
				t.Fatal(err)
			}
			machine := filepath.Join(home, "custom")
			entry := base.ManagedCLI(filepath.Join(home, ".guildbotics"))
			other := base.ManagedCLI(filepath.Join(home, "unmounted"))
			if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, entry); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(home, "work")
			identity := filepath.Join(machine, "identity")
			copies := filepath.Join(work, ".guildbotics")
			device := filepath.Join(machine, "data", "device.json")
			notes := filepath.Join(work, "notes.txt")
			userCLI := filepath.Join(home, ".local", "bin", "guildbotics")
			binary := filepath.Join(home, "relocated-guildbotics")
			registered, err := json.Marshal([]string{work})
			if err != nil {
				t.Fatal(err)
			}
			for path, content := range map[string]string{
				filepath.Join(machine, "data", "workspaces.json"):                string(registered),
				filepath.Join(copies, "config", "fixture.yml"):                   "",
				filepath.Join(identity, ".guildbotics", "local", "secrets.json"): `{"store_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
				filepath.Join(identity, ".guildbotics", "config", "secrets.yml"): "keys: [EXAMPLE_TOKEN]\n",
				userCLI: "user executable", device: "keep", notes: "mine", binary: "installed executable",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			env = env.With("HOME", home, "GUILDBOTICS_HOME", machine, "GUILDBOTICS_IDENTITY_ROOT", identity,
				"GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"), "GIT_CONFIG_NOSYSTEM", "1", "LANGUAGE", "en")
			var output bytes.Buffer
			var deleted []string
			m := Machine{
				Env: Environment{Entries: env.List(), Cwd: home, Lookup: func(name string) (string, bool) {
					value, found := env.Vars[name]
					return value, found
				}},
				Executable: binary, Stdout: &output, LookPath: exec.LookPath,
				Keychain: func(service, account string) keychain.Item {
					return cleanupKeychainItem{remove: func() error {
						deleted = append(deleted, service+"/"+account)
						return tc.keychainError
					}}
				},
			}
			if err := Install(t.Context(), m, strings.NewReader(tc.stdin), true); !errors.Is(err, tc.keychainError) {
				t.Fatalf("install: %v", err)
			}
			if target, err := os.Readlink(entry); err != nil || target != other {
				t.Fatal("replaced another installation", err)
			}
			if data, err := os.ReadFile(userCLI); err != nil || string(data) != "user executable" {
				t.Fatal("replaced user executable", err)
			}
			first := "GuildBotics/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/EXAMPLE_TOKEN"
			second := "GuildBotics/agent-environment-credentials"
			for _, listed := range []string{copies, identity, first, second, "DELETE"} {
				if !strings.Contains(output.String(), listed) {
					t.Errorf("missing %q in %s", listed, &output)
				}
			}
			var wantDeleted []string
			switch {
			case tc.keychainError != nil:
				wantDeleted = []string{first}
			case tc.stdin != "":
				wantDeleted = []string{first, second}
			}
			if !slices.Equal(deleted, wantDeleted) {
				t.Errorf("deleted keychain items %v, want %v", deleted, wantDeleted)
			}
			for _, path := range []string{copies, identity} {
				_, err := os.Stat(path)
				if tc.name == "confirmed" && !os.IsNotExist(err) || tc.name != "confirmed" && err != nil {
					t.Errorf("unexpected state for %s: %v", path, err)
				}
			}
			for path, want := range map[string]string{device: "keep", notes: "mine", base.ManagedCLI(machine): "installed executable"} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("%s: got %q, %v, want %q", path, got, err, want)
				}
			}
		})
	}
}

// The keychain items and directories to delete are found through the records
// of this machine's own copies, never those a link leads to.
func TestInstallRefusesCleanupThroughRecordsLinkedElsewhere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install on Windows also changes the user's registry")
	}
	for _, name := range []string{"local", "local/secrets.json", "config/secrets.yml"} {
		t.Run(name, func(t *testing.T) {
			env := basetest.NewEnv(t)
			home, err := filepath.EvalSymlinks(env.Home)
			if err != nil {
				t.Fatal(err)
			}
			machine := filepath.Join(home, ".guildbotics")
			identity := filepath.Join(machine, "identity")
			binary := filepath.Join(home, "relocated-guildbotics")
			another := filepath.Join(home, "another", ".guildbotics")
			files := map[string]string{binary: "installed executable"}
			for _, records := range []string{another, filepath.Join(identity, ".guildbotics")} {
				files[filepath.Join(records, "local", "secrets.json")] = `{"store_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
				files[filepath.Join(records, "config", "secrets.yml")] = "keys: [EXAMPLE_TOKEN]\n"
			}
			for path, content := range files {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(identity, ".guildbotics", name)
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(another, name), link); err != nil {
				t.Fatal(err)
			}
			env = env.With("HOME", home, "GUILDBOTICS_HOME", machine, "GUILDBOTICS_IDENTITY_ROOT", identity,
				"GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"), "GIT_CONFIG_NOSYSTEM", "1", "LANGUAGE", "en")
			var output bytes.Buffer
			m := Machine{
				Env: Environment{Entries: env.List(), Cwd: home, Lookup: func(name string) (string, bool) {
					value, found := env.Vars[name]
					return value, found
				}},
				Executable: binary, Stdout: &output, LookPath: exec.LookPath,
				Keychain: func(service, account string) keychain.Item {
					return cleanupKeychainItem{remove: func() error {
						t.Errorf("deleted the keychain item %s/%s", service, account)
						return nil
					}}
				},
			}
			if err := Install(t.Context(), m, strings.NewReader("DELETE\n"), true); err == nil {
				t.Error("the cleanup was not refused")
			}
			for _, path := range []string{link, filepath.Join(another, "local", "secrets.json"), filepath.Join(another, "config", "secrets.yml")} {
				if _, err := os.Lstat(path); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestRetryFinishesAnInterruptedManagedSkillInstall(t *testing.T) {
	directory := t.TempDir()
	skill, sidecar := filepath.Join(directory, "SKILL.md"), filepath.Join(directory, skillMetadata)
	if err := os.Mkdir(sidecar, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := installSkill(directory, []byte("new")); err == nil {
		t.Fatal("the skill was written without its metadata")
	}
	if _, err := os.Lstat(skill); err == nil {
		t.Fatal("the skill was written")
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	for _, existing := range []string{"old", "new"} {
		if err := os.WriteFile(skill, []byte(existing), 0o600); err != nil {
			t.Fatal(err)
		}
		pending, _ := json.Marshal(map[string]string{
			"content_hash": contentHash([]byte("old")), "pending_content_hash": contentHash([]byte("new")),
		})
		if err := os.WriteFile(sidecar, pending, 0o600); err != nil {
			t.Fatal(err)
		}
		if installed, err := installSkill(directory, []byte("new")); !installed || err != nil {
			t.Fatal(installed, err)
		}
		var finished map[string]any
		data, _ := os.ReadFile(sidecar)
		if err := json.Unmarshal(data, &finished); err != nil {
			t.Fatal(err)
		}
		if _, left := finished["pending_content_hash"]; finished["content_hash"] != contentHash([]byte("new")) || left {
			t.Fatal(finished)
		}
	}
	if data, _ := os.ReadFile(skill); string(data) != "new" {
		t.Fatal(string(data))
	}
}

func TestEveryToolInTheProvisionCatalogNamesItsUserSkillsDirectory(t *testing.T) {
	var tools []map[string]any
	if err := json.Unmarshal(asset("guildbotics/templates/environment/cli_provision.json"), &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, tool := range tools {
		provision, _ := tool["provision"].(map[string]any)
		if skills, _ := provision["user_skills"].(string); skills == "" {
			t.Errorf("%v does not declare a user skills directory", tool["name"])
		}
	}
}

func TestTheContentHashIsFNV1a64(t *testing.T) {
	if got := contentHash(nil); got != "cbf29ce484222325" {
		t.Fatal(got)
	}
	if got := contentHash([]byte("a")); got != "af63dc4c8601ec8c" {
		t.Fatal(got)
	}
}

func TestWindowsPathPreservesEntriesAndIsIdempotent(t *testing.T) {
	const bin = `C:\Users\Person\.guildbotics\bin`
	for _, c := range []struct {
		current, want string
		changed       bool
	}{
		{"", bin, true},
		{`%SystemRoot%\bin;D:\Tools;`, `%SystemRoot%\bin;D:\Tools;` + bin, true},
		{`D:\Tools;C:/USERS/Person/.guildbotics/bin/`, "", false},
		{`"` + bin + `"`, "", false},
	} {
		if got, changed := userPath(c.current, bin); got != c.want || changed != c.changed {
			t.Errorf("%q: %q %v", c.current, got, changed)
		}
	}
}

func TestFirstExecutableOnPathIsReportedOnlyWhenItShadowsManaged(t *testing.T) {
	temp := t.TempDir()
	executable := "guildbotics"
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	old, bin := filepath.Join(temp, "old"), filepath.Join(temp, "bin")
	for _, path := range []string{old, bin} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, executable), []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	managed, err := base.Canonicalize(filepath.Join(bin, executable))
	if err != nil {
		t.Fatal(err)
	}
	separator := string(os.PathListSeparator)
	// PATHEXT may spell the same Windows file with an uppercase extension.
	for _, pathext := range []string{".COM;.EXE;.BAT;.CMD", ".com;.exe;.bat;.cmd"} {
		shadow := shadowing(old+separator+bin, managed, pathext)
		if !strings.EqualFold(shadow, filepath.Join(old, executable)) {
			t.Fatal(shadow)
		}
		if shadow := shadowing(bin+separator+old, managed, pathext); shadow != "" {
			t.Fatal(shadow)
		}
	}
}

func TestLeaveClearsMachineKeysAndRunnerCacheOffline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Scheduled tasks are exercised by the Windows script tests")
	}
	env := basetest.NewEnv(t)
	root := filepath.Join(env.Home, ".guildbotics")
	env = env.With("GUILDBOTICS_HOME", root, "GUILDBOTICS_SERVER_PORT", "7878")
	cache := filepath.Join(root, "runner")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	var removed []string
	// The Linux service manager has nothing registered here, so a Mac running
	// this test leaves its own launchd alone.
	linux := targetFor("linux/amd64")
	m := Machine{runnerTarget: &linux, Env: Environment{Lookup: func(k string) (string, bool) { v, ok := env.Vars[k]; return v, ok }}, Keychain: func(service, account string) keychain.Item {
		return cleanupKeychainItem{remove: func() error { removed = append(removed, service); return nil }}
	}}
	if err := Leave(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) || !slices.Equal(removed, []string{serverService, gitKeychain}) {
		t.Fatal("incomplete cleanup")
	}
}
