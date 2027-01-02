package branviltest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/runner/ci"
)

// The CI of the in-process service: its configuration, its stop (SIGTERM
// drains CI while the server keeps serving; SIGINT skips the wait), its
// supervised Hub runner, and a scripted runner over the runner API, which
// decides each attempt's conclusion.

// RunnerImage is the image the scripted runner holds, and RunnerDigest
// the configuration digest it reports for it.
const (
	RunnerImage  = "docker.io/library/alpine:3.22"
	RunnerDigest = "sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8"
)

// Pipeline is a `.guildbotics-ci.toml` with one job per name, each echoing
// its name in RunnerImage.
func Pipeline(jobs ...string) string {
	var b strings.Builder
	for _, j := range jobs {
		fmt.Fprintf(&b, "[[jobs]]\nname = %q\nimage = %q\ncommands = [\"echo %s\"]\n\n", j, RunnerImage, j)
	}
	return b.String()
}

// SetCIConfig sets `[ci]` values in the configuration of the data
// directory data; the service reads them when it starts.
func SetCIConfig(t testing.TB, data string, values map[string]any) {
	t.Helper()
	path := branvil.Layout(data).ConfigFile()
	text, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	doc := map[string]any{}
	if err := toml.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	section, _ := doc["ci"].(map[string]any)
	if section == nil {
		section = map[string]any{}
	}
	for k, v := range values {
		section[k] = v
	}
	doc["ci"] = section
	out, err := toml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Shutdown is a stop of the server under way.
type Shutdown struct {
	s         *Server
	interrupt context.CancelFunc
	done      chan struct{}
	cut       int
	err       error
}

// Terminate stops the server as SIGTERM does: CI gives out no job and
// waits for the running ones (at most `ci.stop_wait_secs`) while the server
// keeps serving the runners and everyone else; Wait then closes it.
func (s *Server) Terminate() *Shutdown {
	ctx, interrupt := context.WithCancel(context.Background())
	sh := &Shutdown{s: s, interrupt: interrupt, done: make(chan struct{})}
	go func() {
		defer close(sh.done)
		sh.cut, sh.err = s.Service.Drain(ctx)
	}()
	return sh
}

// Interrupt is SIGINT during the wait: it ends it at once.
func (sh *Shutdown) Interrupt() { sh.interrupt() }

// Wait waits for the drain, closes the server, and returns the exit status
// the server would: 3 when the stop interrupted running CI jobs, else 0.
func (sh *Shutdown) Wait() int {
	sh.s.t.Helper()
	<-sh.done
	sh.interrupt()
	if sh.err != nil && sh.err != context.Canceled {
		sh.s.t.Errorf("drain: %v", sh.err)
	}
	sh.s.Stop()
	if sh.cut > 0 {
		return 3
	}
	return 0
}

// Interrupt stops the server as SIGINT does, without waiting for CI jobs;
// it returns the exit status, 0.
func (s *Server) Interrupt() int {
	sh := s.Terminate()
	sh.Interrupt()
	return sh.Wait()
}

// SuperviseHubRunner runs the Hub's own runner, as hub (its program and
// executor) says, against the server until it stops.
func (s *Server) SuperviseHubRunner(hub branvil.HubRunner) {
	s.Service.SetHubRunner(hub)
	s.Service.SuperviseHubRunner(s.URL)
}

// Eventually polls f every 20 ms for up to 30 seconds.
func Eventually(t testing.TB, what string, f func() bool) {
	t.Helper()
	Every(t, 20*time.Millisecond, what, f)
}

// Every polls f at interval for up to 30 seconds.
func Every(t testing.TB, interval time.Duration, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(interval)
	}
}

// Runner is a scripted runner talking to the runner API.
type Runner struct {
	t          testing.TB
	URL, Token string
	client     *http.Client
	maxJobs    uint32
}

// NewRunner creates the runner member name in w and a runner with its
// token.
func NewRunner(w *World, name string) *Runner {
	w.T.Helper()
	r := RunnerAt(w.T, w.URL, w.Member(w.Owner, name, "runner"))
	r.client.Transport = w.Transport()
	return r
}

// NewParallelRunner can hold two live attempts, even without a machine report.
func NewParallelRunner(w *World, name string) *Runner {
	w.T.Helper()
	runner := NewRunner(w, name)
	limits := w.CISettings().At("limits").V.(map[string]any)
	limits["max_jobs"] = 2
	w.Want(http.StatusOK, "PUT", "/admin/ci/runners/"+name+"/limits", w.Owner, limits)
	runner.maxJobs = 2
	return runner
}

// RunnerAt is a runner of the service at url with token.
func RunnerAt(t testing.TB, url, token string) *Runner {
	return &Runner{t: t, URL: url, Token: token, client: &http.Client{Timeout: 10 * time.Second}}
}

// RunnerReport is what the scripted runner reports with every claim: one
// slot of this build on arm64, holding RunnerImage.
func RunnerReport() ci.RunnerReport {
	return ci.RunnerReport{Executor: "test", ExecutorState: ci.ExecutorReady, Version: base.BuildVersion(),
		MaxJobs: 1, Accept: true, Architecture: "arm64",
		Images: []ci.Image{{Reference: RunnerImage, Architecture: "arm64", Digest: RunnerDigest}}}
}

// Request sends method to the runner API path (relative to
// /api/v1/runner) with the runner's token, header (none when empty) and
// body as it is (none when nil). It returns the status and the body.
func (r *Runner) Request(method, path string, header http.Header, body []byte) (int, []byte) {
	r.t.Helper()
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, r.URL+branvil.APIPrefix+"/runner"+path, payload)
	if err != nil {
		r.t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return resp.StatusCode, data
}

// call sends body as JSON and reads the JSON response (null when there is
// none).
func (r *Runner) call(path string, body any) (int, J) {
	r.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	status, out := r.Request("POST", path, http.Header{"Content-Type": {"application/json"}}, data)
	var v any
	_ = json.Unmarshal(out, &v)
	return status, J{v}
}

// Claim asks for work with RunnerReport; nil when there is none (204).
func (r *Runner) Claim() *J {
	report := RunnerReport()
	report.MaxJobs = max(report.MaxJobs, r.maxJobs)
	return r.ClaimWith(report)
}

// ClaimWith asks for work with report; nil when there is none (204).
func (r *Runner) ClaimWith(report ci.RunnerReport) *J {
	r.t.Helper()
	status, claim := r.call("/claim", report)
	switch status {
	case http.StatusNoContent:
		return nil
	case http.StatusOK:
		return &claim
	}
	r.t.Fatalf("claim: %d %v", status, claim)
	return nil
}

// NextClaim waits for asynchronously registered work (an empty queue is
// not the end) for up to 15 seconds.
func (r *Runner) NextClaim() J {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if claim := r.Claim(); claim != nil {
			return *claim
		}
		if time.Now().After(deadline) {
			r.t.Fatal("no queued job appeared")
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// Post sends body as JSON to what (heartbeat, finish, …) of the claimed
// attempt c.
func (r *Runner) Post(c J, what string, body any) (int, J) {
	r.t.Helper()
	return r.call(fmt.Sprintf("/attempts/%s/%s", c.S("attempt_id"), what), body)
}

// Heartbeat renews c's lease.
func (r *Runner) Heartbeat(c J) (int, J) {
	r.t.Helper()
	return r.Post(c, "heartbeat", map[string]any{"lease": c.S("lease")})
}

// Finish concludes c with conclusion, details "scripted <conclusion>" and
// RunnerDigest.
func (r *Runner) Finish(c J, conclusion string) (int, J) {
	r.t.Helper()
	return r.Post(c, "finish", map[string]any{"lease": c.S("lease"), "conclusion": conclusion,
		"details": "scripted " + conclusion, "image_digest": RunnerDigest})
}

// Raw sends body to path of the claimed attempt c with c's lease in the
// X-Branvil-Lease header (log chunks, artifacts, the source).
func (r *Runner) Raw(method string, c J, path string, body []byte) (int, []byte) {
	r.t.Helper()
	return r.Request(method, fmt.Sprintf("/attempts/%s/%s", c.S("attempt_id"), path),
		http.Header{http.CanonicalHeaderKey(ci.LeaseHeader): {c.S("lease")}}, body)
}

// ClaimHead finishes other queued work with success while it waits for an
// attempt of head, which it returns claimed.
func (r *Runner) ClaimHead(head string) J {
	r.t.Helper()
	for range 100 {
		attempt := r.NextClaim()
		if attempt.S("sha") == head {
			return attempt
		}
		if status, v := r.Finish(attempt, "success"); status != http.StatusOK {
			r.t.Fatalf("finish: %d %v", status, v)
		}
	}
	r.t.Fatalf("%s was never claimed", head)
	return J{}
}

// Drain claims every queued attempt and finishes it with conclusion; it
// returns how many.
func (r *Runner) Drain(conclusion string) int {
	r.t.Helper()
	n := 0
	for c := r.Claim(); c != nil; c = r.Claim() {
		if status, v := r.Finish(*c, conclusion); status != http.StatusOK {
			r.t.Fatalf("finish: %d %v", status, v)
		}
		n++
	}
	return n
}

// Checks are the checks of pull request n, as rowan reads them.
func (w *World) Checks(n uint64) J {
	w.T.Helper()
	return w.OK(fmt.Sprintf("%s/pulls/%d/checks", w.RepoPath(), n), w.Rowan)
}

// Check is the check named name of checks (Checks or a commit's).
func Check(t testing.TB, checks J, name string) J {
	t.Helper()
	for _, c := range checks.Items("checks") {
		if c.S("name") == name {
			return c
		}
	}
	t.Fatalf("no check %s in %v", name, checks)
	return J{}
}

// SyncMain brings the work clone's main to the service's main.
func (w *World) SyncMain() {
	w.T.Helper()
	w.ownerGit("fetch", "-q", w.URL+"/git/"+Repo+".git", "main")
	w.Git("checkout", "-q", "-B", "main", "FETCH_HEAD")
}

// File is a file of a change: its path and content.
type File struct{ Path, Content string }

// Land lands files on main through a merged pull request of branch,
// running its CI with runner when there is one, and returns the head.
func (w *World) Land(branch string, files []File, runner *Runner) string {
	w.T.Helper()
	w.SyncMain()
	for _, f := range files[:len(files)-1] {
		w.write(f.Path, f.Content)
		w.Git("add", f.Path)
	}
	last := files[len(files)-1]
	head := w.PushChange(branch, last.Path, last.Content)
	p := w.OpenPull(branch, []any{})
	if runner != nil {
		runner.Drain("success")
	}
	w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/pulls/%d/merge", w.RepoPath(), int(p.N("number"))), w.Owner,
		map[string]any{"expected_head": head, "expected_base": p.S("base_sha")})
	w.SyncMain()
	return head
}
