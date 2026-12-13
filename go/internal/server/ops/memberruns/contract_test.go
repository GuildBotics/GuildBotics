package memberruns

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// codeHost stands in for the code host the upkeep reads: the work items
// closed meanwhile and the runners it has.
type codeHost struct {
	closed     map[string]bool
	registered map[string]bool
	roots      []string
}

func (c codeHost) MemberSubjectClosed(_ context.Context, url string) bool { return c.closed[url] }
func (c codeHost) ExecutionRoots() ([]string, error)                      { return c.roots, nil }
func (c codeHost) MemberRunnerRegistry() (map[string]bool, func(), error) {
	return c.registered, func() {}, nil
}

// What changed while the Hub was down is collected as soon as it starts
// again with its code host: the checkout of a ticket closed meanwhile is
// closed, and the placements of a runner the code host no longer has go.
func TestAStartingHubCollectsWhatChangedWhileItWasDown(t *testing.T) {
	file := filepath.Join(t.TempDir(), PlacementsFile)
	ticket := "http://127.0.0.1:7878/acme/demo/tickets/1"
	saved := `{"ticket":{"runner":"fixture-runner","slot":"slot","repository":"acme/demo","subject":"` + ticket + `","closed":false},` +
		`"gone":{"runner":"gone-runner","slot":"slot","repository":"acme/demo","subject":null,"closed":false}}`
	if err := os.WriteFile(file, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	h.Upkeep(ctx, codeHost{closed: map[string]bool{ticket: true}, registered: map[string]bool{"fixture-runner": true}},
		func() string { return "" }, nil, "")
	reopened, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	place, kept := reopened.locations["ticket"]
	if _, gone := reopened.locations["gone"]; gone || kept && !place.Closed {
		t.Fatalf("not collected: %+v", reopened.locations)
	}
}
