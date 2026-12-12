package server

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/server/ops/auth"
)

// The code host assigns repairs to the selected workspace's active agents,
// read again each time it asks, never to inactive agents or humans.
func TestTheCodeHostRosterIsTheSelectedWorkspacesActiveAgentsReadEachTime(t *testing.T) {
	t.Parallel()
	opts := options(t, freePort(t))
	opts.WorkspaceRoot = filepath.Join(t.TempDir(), "acme")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	team := filepath.Join(".guildbotics", "config", "team")
	write(filepath.Join(opts.WorkspaceRoot, team, "project.yml"), "name: Acme\nlanguage: en\n")
	member := func(id, name, kind string, active bool) {
		state := "false"
		if active {
			state = "true"
		}
		write(filepath.Join(opts.WorkspaceRoot, team, "members", id, "member.yml"), "is_active: "+state+"\n")
		write(filepath.Join(opts.IdentityRoot, team, "members", id, "identity.yml"),
			"person_id: "+id+"\nname: "+name+"\nperson_type: "+kind+"\n")
	}
	member("mira", "Mira Sato", "agent", true)
	member("noah", "Noah Ito", "agent", false)
	member("ruth", "Ruth Abe", "human", true)
	rosters := make(chan Roster, 1)
	opts.CodeHost = &CodeHost{Prepare: func(_ context.Context, _ *auth.Auth, _ string, _ *MemberRuns, roster Roster) (Embedded, error) {
		rosters <- roster
		return &embedded{}, nil
	}}
	s, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	serving := make(chan error, 1)
	go func() {
		held, err := s.Serve()
		if held != nil {
			held.Release()
		}
		serving <- err
	}()
	roster := <-rosters
	expect := func(want map[string]string) {
		t.Helper()
		got, err := roster()
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("roster %v, %v; want %v", got, err, want)
		}
	}
	expect(map[string]string{"mira": "Mira Sato"})
	member("noah", "Noah Ito", "agent", true)
	expect(map[string]string{"mira": "Mira Sato", "noah": "Noah Ito"})
	// A team that cannot be read is no roster, not an empty one.
	write(filepath.Join(opts.WorkspaceRoot, team, "members", "noah", "member.yml"), "is_active: [\n")
	if got, err := roster(); err == nil {
		t.Fatalf("roster %v from an unreadable team", got)
	}
	s.Stop(false)
	if err := <-serving; err != nil {
		t.Fatal(err)
	}
}
