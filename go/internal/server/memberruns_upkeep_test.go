package server

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/memberruns"
)

// What the Hub left behind while it was down is collected as soon as its
// code host is attached: the placements of a runner the code host no
// longer has go.
func TestAStartingHubCollectsItsLeftoversOnceTheCodeHostIsAttached(t *testing.T) {
	t.Parallel()
	opts := options(t, freePort(t))
	if err := os.MkdirAll(opts.Data, 0o700); err != nil {
		t.Fatal(err)
	}
	placements := filepath.Join(opts.Data, memberruns.PlacementsFile)
	gone := `{"gone":{"runner":"gone-runner","slot":"slot","repository":"acme/demo","subject":null,"closed":false}}`
	if err := os.WriteFile(placements, []byte(gone), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := func() map[string]any {
		var places map[string]any
		data, err := os.ReadFile(placements)
		if err == nil {
			err = json.Unmarshal(data, &places)
		}
		if err != nil {
			t.Fatal(err)
		}
		return places
	}
	codeHost := filepath.Join(t.TempDir(), "code-host")
	branviltest.Initialize(t, codeHost, "owner")
	attach := make(chan struct{})
	embedded := Branvil(codeHost, branviltest.GitPath(t), &branvil.MemoryVault{}, nil, nil)
	opts.CodeHost = &CodeHost{HookPaths: embedded.HookPaths,
		Prepare: func(ctx context.Context, credentials *auth.Auth, data string, runs *MemberRuns, roster Roster) (Embedded, error) {
			<-attach
			return embedded.Prepare(ctx, credentials, data, runs, roster)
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
	// Until the code host is attached, nothing is collected.
	time.Sleep(200 * time.Millisecond)
	if _, ok := saved()["gone"]; !ok {
		t.Fatal("collected before the code host was attached")
	}
	close(attach)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := saved()["gone"]; !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the gone runner's placement stays")
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.Stop(true)
	if err := <-serving; err != nil {
		t.Fatal(err)
	}
}
