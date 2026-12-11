package memberruns

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/wire"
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
		func() string { return "" }, nil)
	reopened, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	place, kept := reopened.locations["ticket"]
	if _, gone := reopened.locations["gone"]; gone || kept && !place.Closed {
		t.Fatalf("not collected: %+v", reopened.locations)
	}
}

// A runner's result whose archive names a path outside the run's files is
// refused whole: nothing is written outside, and the run fails.
func TestARunnersResultCannotWriteOutsideTheRunsFiles(t *testing.T) {
	root := t.TempDir()
	data, files := filepath.Join(root, "data"), filepath.Join(root, "files")
	for _, dir := range []string{filepath.Join(data, "run"), files} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	writer := tar.NewWriter(zipped)
	if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "../escaped", Mode: 0o644, Size: 4, Format: tar.FormatGNU}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	reply, err := json.Marshal(wire.CommandReplyJson{})
	if err != nil {
		t.Fatal(err)
	}
	packet, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
		Reply: memberrun.MemberReply{Reply: reply}}}, archive.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	lease := NewLease("run", "fixture-runner", "slot", "recipe")
	defer lease.Revoke()
	g := newRemote(nil, lease, staging{data: data}, slog.New(slog.DiscardHandler))
	err = g.acceptResult(packet, []output{{index: 0, path: files}}, &RestoredFiles{}, nil)
	if err == nil {
		t.Fatal("the result was taken")
	}
	for _, dir := range []string{root, data, filepath.Join(data, "run"), filepath.Dir(files)} {
		if _, err := os.Lstat(filepath.Join(dir, "escaped")); err == nil {
			t.Fatalf("written outside the run's files, in %s", dir)
		}
	}
	if entries, err := os.ReadDir(files); err != nil || len(entries) != 0 {
		t.Fatalf("the run's files changed: %v", entries)
	}
}

// A run whose member may read the Hub machine's files never goes to a
// runner on another machine.
func TestARunGrantedTheHubsFilesIsNotGivenToAnotherMachine(t *testing.T) {
	root := t.TempDir()
	host := environment.Host{Data: filepath.Join(root, "data"), Home: filepath.Join(root, "home"), Package: packageDir(t)}
	workspace := filepath.Join(root, "workspace")
	config := filepath.Join(workspace, ".guildbotics", "config")
	for _, dir := range []string{filepath.Join(host.Home, "Documents", "reference"), filepath.Join(config, "intelligences"), host.Data} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := environment.Command{Workspace: workspace, PersonID: "aiko", WorkKind: "ticket", WorkIdentity: "ticket"}
	device := environment.ReadDevice(t.Context(), host, workspace, environment.Machine{StandIn: true})
	if _, remote, err := remoteSnapshot(host, command, device); err != nil || !remote {
		t.Fatalf("a ticket's run without grants stays on the Hub: %v", err)
	}
	grants := filepath.Join(config, "intelligences", environment.GrantsFile)
	if err := os.WriteFile(grants, []byte("documents:\n  - path: Documents/reference\n    access: read\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, remote, err := remoteSnapshot(host, command, device); err != nil || remote {
		t.Fatalf("a run granted the Hub's files may go to another machine: %v", err)
	}
	// Nor does a run that only reads, works in a client's copy, or works on
	// something else than a ticket or pull request.
	if err := os.Remove(grants); err != nil {
		t.Fatal(err)
	}
	for _, other := range []func(*environment.Command){
		func(c *environment.Command) { c.Access.ReadOnly = true },
		func(c *environment.Command) { c.ClientCopy = true },
		func(c *environment.Command) { c.WorkKind = "chat" },
	} {
		c := command
		other(&c)
		if _, remote, err := remoteSnapshot(host, c, device); err != nil || remote {
			t.Fatalf("%+v may go to another machine: %v", c, err)
		}
	}
}
