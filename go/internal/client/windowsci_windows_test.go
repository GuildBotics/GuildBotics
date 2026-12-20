//go:build windows && amd64

package client

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestProtectedInstallRestoresBothFilesIfRegistrationFails(t *testing.T) {
	dir := t.TempDir()
	worker := filepath.Join(dir, "guildbotics.exe")
	supervisor := filepath.Join(dir, "guildbotics-runner.exe")
	check := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s: %q, %v", path, data, err)
		}
	}
	for _, p := range []string{worker, supervisor} {
		if err := os.WriteFile(p, []byte("previous"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	conflict := errors.New("registration conflict")
	err := installPair(dir, []byte("worker"), []byte("supervisor"), func() error {
		check(worker, "worker")
		check(supervisor, "supervisor")
		return conflict
	})
	if !errors.Is(err, conflict) {
		t.Fatal(err)
	}
	check(worker, "previous")
	check(supervisor, "previous")
}

func TestWindowsRunnerRequiresInheritedAdministratorProtection(t *testing.T) {
	for _, tc := range []struct {
		security string
		ok       bool
	}{
		{"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", true},
		{"O:BUD:P(A;OICI;FA;;;BA)", false},
		{"O:BAD:P(A;;FA;;;BA)", false},
		{"O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FW;;;BU)", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.security)
		if err != nil {
			t.Fatal(err)
		}
		if adminOnly(sd) != tc.ok {
			t.Errorf("descriptor %s", tc.security)
		}
	}
}
