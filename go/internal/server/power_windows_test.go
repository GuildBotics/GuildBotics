package server

import (
	"net/http"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func TestWindowsServerRootsAndSleep(t *testing.T) {
	opts := options(t)
	opts.MachineName = "test-hub"
	home := filepath.Join(filepath.Dir(opts.Data), "machine")
	opts.Data = filepath.Join(home, "data")
	opts.IdentityRoot = filepath.Join(home, "identity")
	original := setExecutionState
	defer func() { setExecutionState = original }()
	for iteration := range 2 {
		host := filepath.Join(home, "code-host")
		ready := make(chan struct{})
		opts.CodeHost = Branvil(host, branviltest.GitPath(t), &branvil.MemoryVault{}, nil, func(*branvil.App) error { close(ready); return nil })
		s, err := Start(opts)
		if err != nil {
			t.Fatal(err)
		}
		var states []uintptr
		setExecutionState = func(args ...uintptr) (uintptr, uintptr, error) {
			states = append(states, args[0])
			return original(args...)
		}
		done := make(chan error, 1)
		go func() {
			held, err := s.Serve()
			held.Release()
			done <- err
		}()
		select {
		case <-ready:
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		}
		if status := call(t, s, http.MethodGet, "/health", ""); status != 200 {
			t.Errorf("health: %d", status)
		}
		s.Stop(false)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(states) != 2 || states[0] != 0x80000001 || states[1]&1 != 0 {
			t.Fatalf("execution states: %x", states)
		}
		for _, dir := range []string{home, opts.IdentityRoot, host} {
			sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := sd.DACL()
			if err != nil || acl == nil || acl.AceCount != 3 {
				t.Fatalf("unexpected permissions on %s: %v", dir, err)
			}
			user, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]bool{"S-1-5-18": true, "S-1-5-32-544": true, user.User.Sid.String(): true}
			for n := uint32(0); n < 3; n++ {
				var ace *windows.ACCESS_ALLOWED_ACE
				if err := windows.GetAce(acl, n, &ace); err != nil {
					t.Fatal(err)
				}
				delete(want, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
			}
			if len(want) != 0 {
				t.Fatalf("missing principals on %s", dir)
			}
			if iteration == 0 {
				// Simulate an existing shared directory on the next startup.
				permissive, err := windows.SecurityDescriptorFromString("D:P(A;;FR;;;WD)(A;;FA;;;" + user.User.Sid.String() + ")")
				if err != nil {
					t.Fatal(err)
				}
				dacl, _, err := permissive.DACL()
				if err != nil {
					t.Fatal(err)
				}
				if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		opts.listener = nil
	}
}
