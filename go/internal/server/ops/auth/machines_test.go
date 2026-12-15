package auth

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/protocol"
)

func publicKey(n byte) string {
	return base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat(string([]byte{n}), 32)))
}

func TestMachineApprovalAndRevocation(t *testing.T) {
	c := newClock()
	root := t.TempDir()
	a := open(t, root, c.Now)
	key := publicKey(1)
	line := func() string { return a.AuthorizedKey(key, "/apply", "8765") }
	if !strings.HasPrefix(line(), `restrict,command="`) {
		t.Fatal("unknown key can forward")
	}
	code, result, err := a.Apply(key, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(code, []Role{Owner, Member}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line(), `permitopen="127.0.0.1:8765"`) {
		t.Fatal("approved key cannot forward")
	}
	grant := <-result
	m, _, err := a.Redeem(grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Redeem(grant); err == nil {
		t.Fatal("grant replay")
	}
	link := func() string { _, code, _ := strings.Cut(a.entryLink("/", m.Generation).URL, "#"); return code }
	cookie, _, ok, err := a.StartSession(link())
	if !ok || err != nil {
		t.Fatal("session")
	}
	outstanding := link()
	h := headers("Cookie", a.CookieName()+"="+cookie)
	if _, ok := a.SessionCSRF(h); !ok {
		t.Fatal("session not live")
	}
	code, result, err = a.Apply(key, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(code, []Role{Runner}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.SessionCSRF(h); ok {
		t.Fatal("session survived owner removal")
	}
	if _, _, ok, _ := a.StartSession(outstanding); ok {
		t.Fatal("link survived owner removal")
	}
	grant = <-result
	moved := t.TempDir()
	if err := CopyRegistrations(root, moved, 8765); err != nil {
		t.Fatal(err)
	}
	copy := open(t, moved, c.Now)
	hosts, _ := copy.Machines()
	if len(hosts) != 1 || hosts[0].Roles[0] != Runner {
		t.Fatal("lost machine on transfer")
	}
	if err := a.Detach(m.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Redeem(grant); err == nil {
		t.Fatal("detached grant")
	}
	a = open(t, root, c.Now)
	if line() != "" {
		t.Fatal("detached key accepted")
	}
	if _, _, err := a.Apply(key, "laptop"); err == nil {
		t.Fatal("detached key reapplied")
	}
}

func TestApplicationLimits(t *testing.T) {
	c := newClock()
	a := open(t, t.TempDir(), c.Now)
	for _, name := range []string{"", "x\n", ";id", strings.Repeat("a", 129)} {
		if _, _, err := a.Apply(publicKey(0), name); err == nil {
			t.Fatal("invalid name")
		}
	}
	code, r, err := a.Apply(publicKey(1), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(code, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-r; ok {
		t.Fatal("rejected application granted")
	}
	for i := range maxApplications {
		code, r, err = a.Apply(publicKey(byte(i)), "test")
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := a.Apply(publicKey(100), "test"); err == nil {
		t.Fatal("limit")
	}
	c.Advance(approvalLifetime)
	if a.Decide(code, []Role{Owner}) == nil {
		t.Fatal("expired")
	}
	if _, ok := <-r; ok {
		t.Fatal("expired application granted")
	}
}

func TestBackupRequiresExplicitResume(t *testing.T) {
	c := newClock()
	root, backup, restored := t.TempDir(), t.TempDir(), t.TempDir()
	a := open(t, root, c.Now)
	key := publicKey(9)
	code, result, err := a.Apply(key, "studio")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(code, []Role{Owner}); err != nil {
		t.Fatal(err)
	}
	m, token, err := a.Redeem(<-result)
	if err != nil {
		t.Fatal(err)
	}
	h := headers("Authorization", "Bearer "+token)
	if err := BackupRegistrations(root, backup, 8765, c.Now()); err != nil {
		t.Fatal(err)
	}
	if err := RestoreRegistrations(backup, restored, 8766); err != nil {
		t.Fatal(err)
	}
	c.Advance(365 * 24 * time.Hour)
	copy, err := Open(restored, 8766, c.Now)
	if err != nil {
		t.Fatal(err)
	}
	machines, _ := copy.Machines()
	if len(machines) != 1 || machines[0].PausedAt == "" || copy.Authenticate("GET", h, false) == 0 || strings.Contains(copy.AuthorizedKey(key, "/apply", "8766"), "permitopen") {
		t.Fatal("restored machine was not paused")
	}
	if err := copy.Resume(m.ID); err != nil {
		t.Fatal(err)
	}
	if copy.Authenticate("GET", h, false) != 0 {
		t.Fatal("machine not resumed")
	}
	if err := copy.Detach(m.ID); err != nil {
		t.Fatal(err)
	}
	if copy.Resume(m.ID) == nil {
		t.Fatal("detachment undone")
	}
}

func TestBackupCatchesUpOnce(t *testing.T) {
	now := time.Date(2026, 1, 1, 19, 0, 0, 0, time.UTC)
	root := t.TempDir()
	clock := func() time.Time { return now }
	a := open(t, root, clock)
	code, result, err := a.Apply(publicKey(4), "store")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Decide(code, []Role{Backup}); err != nil {
		t.Fatal(err)
	}
	m, _, err := a.Redeem(<-result)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.SetSchedule(Schedule{30, "20:00"}); err != nil {
		t.Fatal(err)
	}
	pull := func(want string) {
		q := protocol.BackupRequest{Destination: protocol.BackupDestination{Path: "/local", Light: 2, Full: 2}}
		got, err := a.Transfer(m.Generation, q)
		if err != nil || got != want {
			t.Fatal(got, want, err)
		}
		if got != "" {
			if _, err = a.Transfer(m.Generation, protocol.BackupRequest{Kind: got, Result: "ok"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	pull("light")
	pull("")
	a = open(t, root, clock)
	now = now.Add(30 * time.Minute)
	pull("light")
	pull("")
	now = now.Add(30 * time.Minute)
	pull("full")
	pull("light")
	pull("")
	now = now.Add(73 * time.Hour)
	pull("full")
	pull("light")
	pull("")
}

func TestBackupFailureWaitsForItsOwnSchedule(t *testing.T) {
	for _, result := range []string{"create", "stream", "write", ""} {
		t.Run("report-"+result, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 20, 0, 0, 0, time.UTC)
			root := t.TempDir()
			clock := func() time.Time { return now }
			a := open(t, root, clock)
			code, r, err := a.Apply(publicKey(5), "archive")
			if err != nil {
				t.Fatal(err)
			}
			if err = a.Decide(code, []Role{Backup}); err != nil {
				t.Fatal(err)
			}
			m, _, err := a.Redeem(<-r)
			if err != nil {
				t.Fatal(err)
			}
			poll := func(after time.Duration, want, report string) {
				t.Helper()
				now = now.Add(after)
				got, err := a.Transfer(m.Generation, protocol.BackupRequest{Destination: protocol.BackupDestination{Path: "/copies", Light: 24, Full: 7}})
				if err != nil || got != want {
					t.Fatalf("%v: got %q, want %q (%v)", now, got, want, err)
				}
				if report != "" {
					if _, err = a.Transfer(m.Generation, protocol.BackupRequest{Kind: got, Result: report}); err != nil {
						t.Fatal(err)
					}
				}
			}
			poll(0, "light", "ok")
			poll(time.Hour, "full", result)
			a = open(t, root, clock)
			poll(time.Minute, "light", result)
			poll(time.Minute, "", "")
			machines, _ := a.Machines()
			state := machines[0].BackupState
			if !state.Full.IsZero() || state.Light.Hour() != 20 || state.Reason == "" {
				t.Fatal("lost failure or changed success")
			}
			poll(59*time.Minute, "light", "ok")
			poll(22*time.Hour+58*time.Minute, "light", "ok")
			poll(time.Minute, "full", "ok")
			poll(time.Minute, "", "")
		})
	}
}
