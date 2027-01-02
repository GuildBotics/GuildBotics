package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Runner-side staging of member runs and the microVM lifecycle they share
// with CI.

// checkEvery is how long a finished preparation stands before the next
// inventory checks again.
const checkEvery = 20 * time.Second

// Worker runs the member runs an enrolled runner claims, in microVMs of the
// runtime CI uses, with its files under root.
type Worker struct {
	root, vmHome string
	// runtime is the runtime CI uses, nil when it cannot run here (why is
	// unavailable).
	runtime     MemberRuntime
	unavailable error
	images      MemberImages
	guest       environment.Guest
	transport   http.RoundTripper
	log         *slog.Logger
	// active is held shared by every run, and taken whole by a preparation
	// only to remove what no run may use.
	active  sync.RWMutex
	mu      sync.Mutex
	state   workerState
	started []string
}

// MemberRuntime is the microVM runtime as the worker keeps its disks and
// snapshots with it: *vm.Runtime, or a test's stand-in.
type MemberRuntime interface {
	Home() string
	VolumeKeys(ctx context.Context, prefix string) ([]string, error)
	RemoveVolume(ctx context.Context, name string) error
	BuildSnapshot(ctx context.Context, b vm.Build) (string, error)
	RemoveSnapshot(ctx context.Context, path string) error
	CheckSnapshotImage(ctx context.Context, path string) error
}

// MemberImages finds the image the runner holds under a reference: its
// image cache (*executor.Microsandbox), or a test's stand-in.
type MemberImages interface {
	Inspect(ctx context.Context, reference string) (*executor.ImageInfo, error)
}

// WorkerOptions are what a worker runs with.
type WorkerOptions struct {
	// Root holds the worker's files; VMHome is the runtime home CI uses,
	// whose snapshots the member runs boot.
	Root, VMHome string
	// Runtime is the runtime CI uses; nil when it cannot run here, which
	// Unavailable says why.
	Runtime     MemberRuntime
	Unavailable error
	// Images is the runner's image cache, and Guest boots a member's
	// entry: a microVM of Runtime, or a test's stand-in.
	Images MemberImages
	Guest  environment.Guest
	// Transport carries the requests to the Hub; nil is the default one.
	Transport http.RoundTripper
	Log       *slog.Logger
}

type workerState struct {
	updating bool
	// nextCheck is when the next inventory checks; zero before the first.
	nextCheck   time.Time
	snapshots   []string
	pruneDue    bool
	preparation *ci.PreparationState
}

// NewWorker is the member-run worker of o.
func NewWorker(o WorkerOptions) *Worker {
	return &Worker{
		root: o.Root, vmHome: o.VMHome, runtime: o.Runtime, unavailable: o.Unavailable, images: o.Images,
		guest: o.Guest, transport: o.Transport, log: o.Log,
	}
}

func (w *Worker) finish(preparation *ci.PreparationState, snapshots []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state.preparation, w.state.snapshots = preparation, snapshots
	w.state.updating = false
	w.state.nextCheck = time.Now().Add(checkEvery)
}

func (w *Worker) setPreparing() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state.preparation = &ci.PreparationState{State: ci.PreparationPreparing}
}

// Inventory is what the worker holds; it starts a preparation in the
// background when one is due, reporting the last one's state meanwhile.
func (w *Worker) Inventory(ctx context.Context, api *runner.API) ci.MemberInventory {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.state.updating && !time.Now().Before(w.state.nextCheck) {
		if w.state.nextCheck.IsZero() {
			if err := os.RemoveAll(filepath.Join(w.root, "runs")); err != nil {
				w.log.Warn("cannot remove abandoned member run files: " + err.Error())
			}
		}
		w.state.updating = true
		go func() {
			stage := ci.FailureCheck
			var snapshots []string
			result, err := w.prepare(ctx, api, &stage, &snapshots)
			if err != nil {
				w.log.Warn("cannot prepare member VM: "+err.Error(), "stage", stage)
				result = &ci.PreparationState{State: ci.PreparationFailed, Reason: stage}
				// What was prepared before is still here.
				w.mu.Lock()
				snapshots = slices.Clone(w.state.snapshots)
				w.mu.Unlock()
			}
			slices.Sort(snapshots)
			w.finish(result, snapshots)
		}()
	}
	var preparation *ci.PreparationState
	if w.state.preparation != nil {
		copied := *w.state.preparation
		preparation = &copied
	}
	return ci.MemberInventory{
		Darwin:      runtime.GOOS == "darwin",
		Snapshots:   slices.Clone(w.state.snapshots),
		Checkouts:   slots(filepath.Join(w.root, "work")),
		Preparation: preparation,
		Claude:      w.claudeLogin(),
	}
}

// RetainCheckouts removes the checkouts not in keys: a checkout's directory marks its
// checkout folder, and goes after it.
func (w *Worker) RetainCheckouts(keys []string) {
	work := filepath.Join(w.root, "work")
	var gone []string
	for _, key := range slots(work) {
		if !slices.Contains(keys, key) {
			gone = append(gone, key)
		}
	}
	if len(gone) == 0 {
		return
	}
	go func() {
		for _, key := range gone {
			if err := w.removeFolder(context.Background(), environment.CheckoutFolder(key)); err != nil {
				w.log.Warn("cannot remove unused member clones: " + err.Error())
				continue
			}
			w.removeStorage(filepath.Join(work, key))
		}
	}()
}

// StartedRuns lists claims that have joined a live microVM.
func (w *Worker) StartedRuns() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

// Run runs a claimed member run.
func (w *Worker) Run(ctx context.Context, api *runner.API, claim ci.MemberClaim) error {
	w.active.RLock()
	defer w.active.RUnlock()
	return w.runClaim(ctx, api, claim)
}

func (w *Worker) removeFolder(ctx context.Context, name string) error {
	if w.runtime == nil {
		return w.unavailable
	}
	return environment.RemoveMemberFolder(ctx, w.runtime, name)
}

// slots are the checkout keys with a directory under root.
func slots(root string) []string {
	entries, _ := os.ReadDir(root)
	keys := []string{}
	for _, entry := range entries {
		if validKey(entry.Name()) {
			keys = append(keys, entry.Name())
		}
	}
	return keys
}

func (w *Worker) removeStorage(path string) {
	if err := os.RemoveAll(path); err != nil {
		w.log.Warn("cannot remove unused member storage: " + err.Error())
	}
}

func validKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for _, b := range []byte(key) {
		if !('0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F') {
			return false
		}
	}
	return true
}

// memberGet is the member-run API's reply to GET path, which succeeded.
func memberGet(ctx context.Context, api *runner.API, path string) (*http.Response, error) {
	req, err := api.MemberRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := api.Do(req)
	if err != nil {
		return nil, err
	}
	return runner.MemberResponse(resp)
}

// packageAt is where the member VM's package of this build is kept.
func packageAt(root string) string { return filepath.Join(root, "package", base.BuildVersion()) }

// prepare makes ready what the Hub asks the runner to hold for member runs:
// the package of this build, the default snapshot and those of the images
// it names. It names the stage that failed, and the snapshots it holds.
func (w *Worker) prepare(ctx context.Context, api *runner.API, stage *ci.PreparationFailure, snapshots *[]string) (*ci.PreparationState, error) {
	// A cache made after this listing belongs to a member the status may not name yet.
	var existing []string
	listed := w.unavailable
	if w.runtime != nil {
		existing, listed = environment.MemberFolderKeys(w.runtime, environment.CacheFolderPrefix)
	}
	resp, err := memberGet(ctx, api, "preparation")
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	var status ci.MemberPreparation
	if err := base.DecodeJSON(data, &status); err != nil {
		return nil, err
	}
	if status.Version != base.BuildVersion() {
		return nil, errors.New("member VM package version differs from runner")
	}
	if w.active.TryLock() {
		switch {
		case status.BuildCaches != nil && listed == nil:
			for _, key := range existing {
				if !slices.Contains(*status.BuildCaches, key) {
					if err := environment.RemoveMemberFolder(ctx, w.runtime, environment.CacheFolder(key)); err != nil {
						w.log.Warn("cannot remove unused member build cache: " + err.Error())
					}
				}
			}
		case status.BuildCaches != nil:
			w.log.Warn("cannot list member build caches: " + listed.Error())
		}
		if w.runtime != nil {
			if err := environment.RetireMemberDisks(ctx, w.runtime); err != nil {
				w.log.Warn("cannot retire member disks", "error", err)
			}
		}
		// The build caches from before they moved to disks.
		w.removeStorage(filepath.Join(w.root, "build-cache"))
		w.active.Unlock()
	}
	if err := keepClaudeChoice(w.root, status.Claude); err != nil {
		return nil, err
	}
	claude := status.Claude != nil && status.Claude.Here
	if !status.Enabled {
		// Signing in to Claude Code needs the package alone, and so does ending
		// a login that is kept once the machine is no longer chosen.
		needed := claude
		if !needed && w.runtime != nil {
			if needed, err = environment.ClaudeKept(ctx, w.runtime); err != nil {
				return nil, err
			}
		}
		if !needed {
			return nil, nil
		}
		*stage = ci.FailurePackage
		return nil, w.placePackage(ctx, api)
	}
	if status.Snapshot == nil {
		return nil, errors.New("hub did not provide a member snapshot recipe")
	}
	name := *status.Snapshot
	*stage = ci.FailureRuntime
	if w.runtime == nil {
		return nil, w.unavailable
	}
	*stage = ci.FailurePackage
	if !packaged(w.root) {
		w.setPreparing()
	}
	if err := w.placePackage(ctx, api); err != nil {
		return nil, err
	}
	pkg := packageAt(w.root)
	if claude && status.ReadClaudeUsage {
		runtime, _ := w.runtime.(environment.ClaudeRuntime)
		local := environment.LocalClaude{Home: w.vmHome, Package: pkg, Contract: status.Claude.Contract, Runtime: runtime, Log: w.log}
		go local.ReadUsage(ctx)
	}
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"), status.Tools)
	if err != nil {
		return nil, err
	}
	if recipe.Name("") != name {
		return nil, errors.New("member snapshot recipe differs from Hub")
	}
	var failure ci.PreparationFailure
	fail := func(reason ci.PreparationFailure) {
		if failure == "" {
			failure = reason
		}
	}
	// Different tags with the same config share a snapshot. Check the image
	// recorded at capture, including partial recipes, before advertising it.
	advertise := func(dir string, names []string) {
		for _, n := range names {
			if err := w.runtime.CheckSnapshotImage(ctx, filepath.Join(dir, n)); err != nil {
				w.log.Warn("cannot use member snapshot: "+err.Error(), "snapshot", n)
				fail(ci.FailureSnapshot)
				continue
			}
			*snapshots = append(*snapshots, n)
		}
	}
	built, names, err := w.prepareSnapshot(ctx, recipe, recipe.Image, "")
	if err != nil {
		w.log.Warn("cannot prepare the default member snapshot: " + err.Error())
		fail(ci.FailureSnapshot)
	}
	advertise(environment.SnapshotsDir(w.vmHome), names)
	cpu := ci.Architecture()
	keep := []string{name}
	claudeImages := []environment.ClaudeImage{{}}
	for _, image := range status.Images {
		if image.Architecture != cpu {
			continue
		}
		keep = append(keep, recipe.Name(image.Digest))
		info, err := w.images.Inspect(ctx, image.Reference)
		held, reason := w.matchingImage(info, err, cpu, image.Digest)
		if reason != "" {
			w.log.Warn("member image is unavailable", "reference", image.Reference, "cpu", cpu, "reason", reason)
			fail(reason)
			continue
		}
		created, names, err := w.prepareSnapshot(ctx, recipe, held.Reference, image.Digest)
		if err != nil {
			w.log.Warn("cannot prepare member snapshot: "+err.Error(), "reference", image.Reference)
			fail(ci.FailureSnapshot)
		}
		advertise(environment.SnapshotsDir(w.vmHome), names)
		built = built || created
		claudeImages = append(claudeImages, environment.ClaudeImage{Reference: held.Reference, Digest: image.Digest})
	}
	if claude {
		// The other work does not wait for this environment.
		w.mu.Lock()
		for _, name := range *snapshots {
			if !slices.Contains(w.state.snapshots, name) {
				w.state.snapshots = append(w.state.snapshots, name)
			}
		}
		w.mu.Unlock()
		names, err := w.prepareClaude(ctx, filepath.Join(pkg, "templates"), claudeImages)
		if err != nil {
			w.log.Warn("cannot prepare the environment of Claude Code: " + err.Error())
			fail(ci.FailureSnapshot)
		}
		advertise(environment.ClaudeSnapshotsDir(w.vmHome), names)
	}
	for _, image := range status.Images {
		if !slices.ContainsFunc(status.Images, func(candidate ci.Image) bool {
			return candidate.Reference == image.Reference && candidate.Architecture == cpu
		}) {
			fail(ci.FailureImageArchitecture)
			break
		}
	}
	w.mu.Lock()
	w.state.pruneDue = w.state.pruneDue || built
	pruneDue := w.state.pruneDue
	// Keep the snapshots still being advertised until this refresh publishes
	// its results. They can be pruned on the next refresh.
	deferred := slices.ContainsFunc(w.state.snapshots, func(name string) bool { return !slices.Contains(keep, name) })
	keep = append(append(keep, *snapshots...), w.state.snapshots...)
	w.mu.Unlock()
	if pruneDue && w.active.TryLock() {
		if _, err := environment.ReadySnapshot(w.vmHome, name); err == nil {
			_, err := environment.PruneSnapshots(w.vmHome, name, func(recipe string) bool {
				return slices.Contains(keep, recipe)
			}, func(path string) (bool, error) { return true, w.runtime.RemoveSnapshot(ctx, path) })
			if err != nil {
				w.log.Warn("cannot prune member snapshots: " + err.Error())
				fail(ci.FailureSnapshot)
			} else {
				w.mu.Lock()
				w.state.pruneDue = deferred
				w.mu.Unlock()
			}
		}
		w.active.Unlock()
	}
	if failure != "" {
		return &ci.PreparationState{State: ci.PreparationFailed, Reason: failure}, nil
	}
	return &ci.PreparationState{State: ci.PreparationReady}, nil
}

// packaged is whether the package of this build is there.
func packaged(root string) bool {
	info, err := os.Stat(packageAt(root))
	return err == nil && info.IsDir()
}

// placePackage has the package of this build there.
func (w *Worker) placePackage(ctx context.Context, api *runner.API) error {
	if packaged(w.root) {
		return nil
	}
	if err := os.MkdirAll(w.root, 0o755); err != nil {
		return err
	}
	return w.fetchPackage(ctx, api, packageAt(w.root))
}

// fetchPackage places the Hub's member VM package of this build at pkg.
func (w *Worker) fetchPackage(ctx context.Context, api *runner.API, pkg string) error {
	resp, err := memberGet(ctx, api, "package")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.Header.Get("x-guildbotics-version") != base.BuildVersion() {
		return errors.New("member VM package version changed during preparation")
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp(w.root, ".package-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	if err := memberrun.Unpack(data, temp, 128<<20); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(pkg), 0o755); err != nil {
		return err
	}
	return os.Rename(temp, pkg)
}

// matchingImage is the image held for a member image of digest on cpu, or
// why there is none to build on.
func (w *Worker) matchingImage(held *executor.ImageInfo, err error, cpu, digest string) (*executor.ImageInfo, ci.PreparationFailure) {
	switch {
	case err != nil:
		w.log.Warn("cannot inspect the cached member image: " + err.Error())
		return nil, ci.FailureCheck
	case held == nil:
		return nil, ci.FailureImageMissing
	case held.Architecture != cpu || held.ConfigDigest != digest:
		return nil, ci.FailureImageMismatch
	}
	return held, ""
}

// prepareSnapshot builds the snapshot of recipe on the image reference (of
// configuration digest, or pulled when ""), unless it is ready or waits for
// its retry: whether it built it, and the snapshots that member runs may
// boot. While that one is not ready, they are the ready ones without some of
// its AI CLI tools.
func (w *Worker) prepareSnapshot(ctx context.Context, recipe environment.Recipe, reference, digest string) (bool, []string, error) {
	name := recipe.Name(digest)
	status, err := environment.ReadSnapshotStatus(w.vmHome, name)
	if err != nil {
		return false, nil, err
	}
	if status.State == environment.SnapshotReady {
		return false, []string{name}, nil
	}
	if status.NeedsBuild(time.Now()) {
		err = recipe.Build(w.vmHome, digest, func(recipe environment.Recipe) error { return w.buildSnapshot(ctx, recipe, reference, digest) },
			func(tool string) {
				w.log.Warn("cannot install an AI CLI tool; preparing the member snapshot without it", "tool", tool)
			})
	} else {
		err = errors.New("member snapshot is waiting for a rebuild")
	}
	if err == nil {
		return true, []string{name}, nil
	}
	var names []string
	for _, part := range recipe.Parts(w.vmHome, digest) {
		names = append(names, part.Recipe.Name(digest))
	}
	return false, names, err
}

// buildSnapshot builds the snapshot of recipe for prepareSnapshot.
func (w *Worker) buildSnapshot(ctx context.Context, recipe environment.Recipe, reference, digest string) error {
	resources, name := config.DefaultResources(), recipe.Name(digest)
	if _, err := environment.BuildSnapshot(ctx, w.vmHome, name, "en", func(ctx context.Context, dir string) (string, error) {
		w.setPreparing()
		return w.runtime.BuildSnapshot(ctx, vm.Build{
			Dir: dir, Steps: recipe.Steps, Name: recipe.Name, Image: reference, Digest: digest, Pull: digest == "",
			MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Home: environment.GuestHome, Output: func(string) {}, Log: w.log,
		})
	}); err != nil {
		return err
	}
	_, err := environment.ReadySnapshot(w.vmHome, name)
	return err
}

// heartbeatEvery is how often a claimed member run's lease is renewed.
const heartbeatEvery = 10 * time.Second

// runClaim joins the Hub's relay of the claimed run, renewing its lease,
// and runs the run the Hub offers there.
func (w *Worker) runClaim(ctx context.Context, api *runner.API, claim ci.MemberClaim) error {
	req, err := api.MemberRequest(ctx, http.MethodGet, claim.ID+"/stream", nil)
	if err != nil {
		return err
	}
	address := *req.URL
	switch address.Scheme {
	case "https":
		address.Scheme = "wss"
	default:
		address.Scheme = "ws"
	}
	header := http.Header{}
	header.Set("Authorization", req.Header.Get("Authorization"))
	header.Set(ci.LeaseHeader, claim.Lease)
	conn, _, err := websocket.Dial(ctx, address.String(), &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: w.transport}, HTTPHeader: header,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return err
	}
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	relay := memberrun.NewRelay(runCtx, nil)
	incoming := make(chan []byte, 2)
	connected, beating := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(connected)
		relay.Connect(conn, incoming)
	}()
	go func() {
		defer close(beating)
		defer relay.Stop()
		w.heartbeat(runCtx, api, claim)
	}()
	ended := make(chan struct{})
	go func() {
		<-connected
		<-beating
		close(ended)
	}()
	vmCtx, stopVM := context.WithCancel(runCtx)
	defer stopVM()
	result := make(chan error, 1)
	go func() { result <- w.offered(vmCtx, claim.ID, relay, incoming) }()
	select {
	case err = <-result:
	case <-ended:
		stopVM()
		<-result
		err = errors.New("member assignment ended while connecting")
	}
	stopRun()
	relay.Stop()
	<-connected
	<-beating
	return err
}

// heartbeat renews the lease until a renewal is refused or none succeeded
// within the lease, or ctx ends.
func (w *Worker) heartbeat(ctx context.Context, api *runner.API, claim ci.MemberClaim) {
	lease := time.Duration(claim.LeaseSecs) * time.Second
	last := time.Now()
	for {
		renewal, cancel := context.WithDeadline(ctx, last.Add(lease))
		sentAt, status := w.renew(renewal, api, claim)
		cancel()
		switch {
		case renewal.Err() != nil && status == 0:
			return
		case status >= 200 && status < 300:
			last = sentAt
		case status >= 400 && status < 500:
			return
		}
	}
}

// renew waits, then renews the lease: when it was sent and the reply's
// status, 0 without one.
func (w *Worker) renew(ctx context.Context, api *runner.API, claim ci.MemberClaim) (time.Time, int) {
	timer := time.NewTimer(heartbeatEvery)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return time.Time{}, 0
	case <-timer.C:
	}
	sentAt := time.Now()
	limited, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := api.MemberRequest(limited, http.MethodPost, claim.ID+"/heartbeat", nil)
	if err != nil {
		return sentAt, 0
	}
	req.Header.Set(ci.LeaseHeader, claim.Lease)
	resp, err := api.Do(req)
	if err != nil {
		return sentAt, 0
	}
	resp.Body.Close()
	return sentAt, resp.StatusCode
}

// offered runs the run the Hub offers on the relay. A run that could not be
// set up, or whose files could not be exchanged, is answered as the
// runtime's failure, which the Hub acknowledges.
func (w *Worker) offered(ctx context.Context, id string, relay *memberrun.Relay, incoming <-chan []byte) error {
	packet, ok := <-incoming
	if !ok {
		return errors.New("member relay closed")
	}
	control, files, err := memberrun.Decode(packet)
	if err != nil {
		return err
	}
	if control.Kind != memberrun.ControlStart {
		return errors.New("member relay did not offer a run")
	}
	language := runLanguage(control.Start.Env)
	err = w.execute(ctx, id, control.Start, files, relay, incoming)
	if err == nil {
		return nil
	}
	w.log.Warn("member VM setup or state transfer failed: " + err.Error())
	failure := &memberrun.RemoteFailure{Runtime: true, Text: base.T(language, "cli.server.member_runner_transfer_failed")}
	packet, err = memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish,
		Finish: memberrun.Finish{Reply: memberrun.MemberReply{Failure: failure}}}, nil)
	if err == nil {
		err = relay.SendControl(packet)
	}
	if err != nil {
		return err
	}
	if packet, ok = <-incoming; !ok {
		return errors.New("member result was not acknowledged")
	}
	control, payload, err := memberrun.Decode(packet)
	if err != nil {
		return base.ResponseDecodeError(language, "Hub member result acknowledgement", err)
	}
	if control.Kind != memberrun.ControlFinished || len(payload) > 0 {
		return errors.New("member result was not acknowledged")
	}
	return nil
}

// execute stages the run's files, boots the member's microVM on them and
// serves the Hub's commands until the Hub has the result.
func (w *Worker) execute(ctx context.Context, id string, plan memberrun.Plan, archive []byte, relay *memberrun.Relay, incoming <-chan []byte) error {
	files, err := receiveMemberRunFiles(w.root, archive)
	if err != nil {
		return err
	}
	defer files.Close()
	persistent := filepath.Join(w.root, "work", plan.Key)
	var mounts []vm.Mount
	var generated [][2]string
	sessionDirs := map[uint64]string{}
	for index, mount := range plan.Mounts {
		src := filepath.Join(files.Staged, strconv.Itoa(index))
		capture := filepath.Join(files.Returned, strconv.Itoa(index))
		var path, folder string
		readonly := false
		switch mount.Source {
		case memberrun.SourceCode:
			path, readonly = packageAt(w.root), true
		case memberrun.SourceCheckout:
			// The checkout's directory marks its checkout folder.
			if err := os.MkdirAll(persistent, 0o755); err != nil {
				return err
			}
			folder = environment.CheckoutFolder(plan.Key)
		case memberrun.SourceBuildCache:
			folder = environment.CacheFolder(plan.BuildCache)
		case memberrun.SourceArtifacts, memberrun.SourceSessionDir, memberrun.SourceSessionFile:
			if _, err := os.Lstat(src); err == nil {
				if err := os.Rename(src, capture); err != nil {
					return err
				}
			}
			switch mount.Source {
			case memberrun.SourceSessionDir:
				sessionDirs[uint64(index)] = capture
			case memberrun.SourceArtifacts:
				files.Artifacts = strconv.Itoa(index)
			}
			path = capture
		case memberrun.SourcePrivate:
			// The guest's empty working directory has no host source.
		case memberrun.SourceReadOnly:
			path, readonly = src, true
		case memberrun.SourceStandIn:
			path = src
		}
		if path != "" {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				if err := os.MkdirAll(path, 0o755); err != nil {
					return err
				}
			}
		}
		for _, state := range mount.Generated {
			if path == "" {
				return errors.New("generated tool state outside a directory")
			}
			generated = append(generated, [2]string{filepath.Join(path, state.Leaf),
				filepath.Join(files.Returned, strconv.FormatUint(state.Index, 10))})
		}
		quota := uint32(0)
		if mount.QuotaMiB != nil {
			quota = *mount.QuotaMiB
		}
		mounts = append(mounts, vm.Mount{Guest: mount.At, Host: path, Readonly: readonly, QuotaMiB: quota, Folder: folder})
	}
	var relayPorts []uint16
	for _, port := range plan.ConnectionPorts {
		ln, err := relayListener(0)
		if err != nil {
			return err
		}
		defer ln.Close()
		relayPorts = append(relayPorts, uint16(ln.Addr().(*net.TCPAddr).Port))
		go func() { _ = relay.Listen(ln, port) }()
	}
	snapshot, claude, err := w.booted(plan)
	if err != nil {
		return err
	}
	env := make(map[string]string, len(plan.Env))
	for _, pair := range plan.Env {
		env[pair[0]] = pair[1]
	}
	language := runLanguage(plan.Env)
	commands := environment.NewGuestProcesses()
	stop := NewMemberStop(relay.Context())
	defer stop.Cancel()
	acknowledged := make(chan bool, 1)
	go ServeUntilFinished(commands, relay, incoming, stop, language, acknowledged, sessionDirs, files.Dir)
	var usage sampling.Usage
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.started = slices.DeleteFunc(w.started, func(run string) bool { return run == id })
	}()
	_, err = w.guest.Run(ctx, environment.Entry{
		Started: func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.started = append(w.started, id)
		},
		WorkspaceKey: plan.WorkspaceKey, AreaSize: environment.AreaSize{Slots: plan.Slots, LogicalCPUs: plan.LogicalCPUs},
		ReadOnly: plan.ReadOnly, Usage: &usage, Claude: claude, RelayPorts: relayPorts,
		Boot: vm.Boot{Snapshot: snapshot, MemoryMiB: plan.MemoryMiB, CPUs: plan.CPUs, Mounts: mounts,
			Network: vm.Network{Unrestricted: plan.Unrestricted, Domains: plan.Domains,
				HostPorts: plan.ConnectionPorts, LocalNetwork: plan.LocalNetwork, Nameservers: plan.Nameservers}},
		Process:   vm.Process{Argv: environment.EntryArgv, Cwd: plan.Cwd, Env: env, Stdin: plan.Request},
		Stop:      stop.VM(),
		Processes: commands,
		Settle: func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
			// The Hub has the reply, a failure included, once it acknowledged it.
			if files.sendResult(generated, reply, err, &usage, language, relay, acknowledged) != nil {
				return wire.CommandReplyJson{}, &vm.Failure{Key: "cli.server.member_runner_interrupted", Runtime: true}
			}
			return reply, nil
		},
	})
	return err
}

// MemberStop stops a member's command on the runner: cancelled at once
// (also when the relay stops), or interrupted so that a later run resumes it.
type MemberStop struct {
	cancelled, interrupted    context.Context
	cancelFunc, interruptFunc context.CancelFunc
}

// NewMemberStop is a stop cancelled when relay ends.
func NewMemberStop(relay context.Context) *MemberStop {
	cancelled, cancel := context.WithCancel(relay)
	interrupted, interrupt := context.WithCancel(context.Background())
	return &MemberStop{cancelled, interrupted, cancel, interrupt}
}

// Cancel cancels the command.
func (s *MemberStop) Cancel() { s.cancelFunc() }

// Interrupt asks the entry to interrupt its turn.
func (s *MemberStop) Interrupt() { s.interruptFunc() }

// Cancelled is whether the command was cancelled.
func (s *MemberStop) Cancelled() bool { return s.cancelled.Err() != nil }

// VM is the stop as the microVM's entry waits on it.
func (s *MemberStop) VM() vm.Stop {
	return vm.Stop{Cancelled: s.cancelled.Done(), Interrupted: s.interrupted.Done()}
}

// memberRunFiles are a member run's files on the runner: those the Hub
// staged (Staged) and those returned with the result (Returned), under Dir,
// which Close removes. Artifacts names the run's artifacts in Returned, empty
// for a run without any.
type memberRunFiles struct {
	Dir, Staged, Returned, Artifacts string
}

// receiveMemberRunFiles unpacks the run's staged files under root/runs.
func receiveMemberRunFiles(root string, archive []byte) (*memberRunFiles, error) {
	runs := filepath.Join(root, "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(runs, ".run-")
	if err != nil {
		return nil, err
	}
	f := &memberRunFiles{Dir: dir, Staged: filepath.Join(dir, "inputs"), Returned: filepath.Join(dir, "return")}
	for _, sub := range []string{f.Staged, f.Returned} {
		if err = os.Mkdir(sub, 0o755); err != nil {
			break
		}
	}
	if err == nil {
		err = memberrun.Unpack(archive, f.Staged, 256<<20)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Close removes the run's files.
func (f *memberRunFiles) Close() { _ = os.RemoveAll(f.Dir) }

// sendResult copies each generated tool state (source, target) into the
// returned files and sends the result, without the artifacts when the files
// are over what the Hub takes, then waits for the command reader to report
// whether the Hub acknowledged it.
func (f *memberRunFiles) sendResult(generated [][2]string, reply wire.CommandReplyJson, failed error, usage *sampling.Usage, language string,
	relay *memberrun.Relay, acknowledged <-chan bool) error {
	for _, pair := range generated {
		if err := memberrun.CopyStateFile(pair[0], pair[1]); err != nil {
			return err
		}
	}
	archive, unsaved, err := memberrun.PackReturned(f.Returned, f.Artifacts)
	if err != nil {
		return err
	}
	var result memberrun.MemberReply
	if failed != nil {
		failure := RemoteFailureOf(failed, language)
		result.Failure = &failure
	} else if result.Reply, err = json.Marshal(reply); err != nil {
		return err
	}
	packet, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish,
		Finish: memberrun.Finish{Usage: usage, Reply: result, BootLogs: vm.BootLogs(failed), ArtifactsUnsaved: unsaved}}, archive)
	if err != nil {
		return err
	}
	if err := relay.SendControl(packet); err != nil {
		return err
	}
	// The relay can stop with Finished still queued for the reader.
	if !<-acknowledged {
		return errors.New("member result was not acknowledged")
	}
	return nil
}

// RemoteFailureOf is the failure sent to the Hub for err, in language: the
// runtime's own failure, or the command's.
func RemoteFailureOf(err error, language string) memberrun.RemoteFailure {
	if failure, ok := errors.AsType[*vm.Failure](err); ok {
		return memberrun.RemoteFailure{Runtime: failure.Runtime, Text: failure.Text(language)}
	}
	return memberrun.RemoteFailure{Runtime: true, Text: err.Error()}
}

// relayListener listens for the run's connections to port on IPv4 loopback
// only.
func relayListener(port uint16) (net.Listener, error) {
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
}

// runLanguage is the language the run's LANGUAGE names, English by default.
func runLanguage(env [][2]string) string {
	for _, pair := range env {
		if pair[0] == "LANGUAGE" {
			return base.Language(pair[1])
		}
	}
	return "en"
}

// ServeUntilFinished serves the Hub's commands (ServeMemberCommands); it
// reports whether the Hub acknowledged the result on a buffered channel
// and cancels the command on failure.
func ServeUntilFinished(commands *environment.GuestProcesses, relay *memberrun.Relay, incoming <-chan []byte,
	stop *MemberStop, language string, acknowledged chan<- bool, sessionDirs map[uint64]string, scratch string) {
	err := ServeMemberCommands(commands, relay, incoming, stop, language, sessionDirs, scratch)
	if err != nil {
		stop.Cancel()
	}
	acknowledged <- err == nil
}

// ServeMemberCommands serves the Hub's controls one at a time: the
// processes it runs in the microVM, the session captures (made under
// scratch), the stop and the interrupt, until the Hub acknowledges the
// result (nil) or something else comes.
func ServeMemberCommands(commands *environment.GuestProcesses, relay *memberrun.Relay, incoming <-chan []byte,
	stop *MemberStop, language string, sessionDirs map[uint64]string, scratch string) error {
	type answer struct {
		packet []byte
		err    error
	}
	var pending chan answer
	for {
		var packet []byte
		select {
		case done := <-pending:
			pending = nil
			if done.err != nil {
				return done.err
			}
			if err := relay.SendControl(done.packet); err != nil {
				return err
			}
			continue
		case received, ok := <-incoming:
			if !ok {
				return errors.New("member relay closed")
			}
			packet = received
		}
		control, payload, err := memberrun.Decode(packet)
		if err != nil {
			return err
		}
		idle := pending == nil && !stop.Cancelled()
		switch {
		case control.Kind == memberrun.ControlFinished && len(payload) == 0:
			return nil
		case control.Kind == memberrun.ControlStop && len(payload) == 0:
			stop.Cancel()
		case control.Kind == memberrun.ControlInterrupt && len(payload) == 0:
			// The entry interrupts its turn; the microVM goes on serving the
			// host's processes and session captures until the Hub has the
			// result.
			stop.Interrupt()
		case control.Kind == memberrun.ControlCaptureSession && len(payload) == 0 && idle:
			request := control.CaptureSession
			source, ok := sessionDirs[request.Index]
			if !ok {
				return errors.New("invalid session mount index")
			}
			pending = make(chan answer, 1)
			go func() {
				archive, err := captureSession(commands.LivePath(source), scratch, request.Patterns, request.ID)
				if err != nil {
					slog.Warn("cannot capture member session: " + err.Error())
					archive = nil
				}
				packet, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlSessionCaptured}, archive)
				pending <- answer{packet, err}
			}()
		case control.Kind == memberrun.ControlRun && idle:
			run := control.Run
			env := make(map[string]string, len(run.Environment))
			for _, pair := range run.Environment {
				env[pair[0]] = pair[1]
			}
			process := vm.GuestProcess{Argv: run.Argv, Cwd: run.Cwd, Env: env, Stdin: payload, Limit: int(min(run.Limit, 1<<62))}
			deadline := time.Now().Add(time.Duration(min(run.TimeoutMS, 300_000)) * time.Millisecond)
			done := make(chan answer, 1)
			pending = done
			go func() {
				output, err := commands.ExecuteUntil(context.Background(), process, deadline)
				var packet []byte
				if err != nil {
					packet, err = memberrun.Encode(memberrun.Control{Kind: memberrun.ControlError,
						Error: RemoteFailureOf(err, language)}, nil)
				} else {
					packet, err = memberrun.Encode(memberrun.Control{Kind: memberrun.ControlOutput,
						Output: memberrun.Output{Code: int32(output.Code), StdoutLen: uint64(len(output.Stdout))}},
						append(output.Stdout, output.Stderr...))
				}
				done <- answer{packet, err}
			}()
		default:
			return errors.New("unexpected runner member command")
		}
	}
}

// captureSession is the archive of session id's files under source that
// match patterns, copied under scratch first; none when nothing matched.
func captureSession(source, scratch string, patterns []string, id string) ([]byte, error) {
	captured, err := os.MkdirTemp(scratch, ".session-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(captured)
	copied, err := memberrun.CopySession(source, captured, patterns, id)
	if err != nil || !copied {
		return nil, err
	}
	return memberrun.Pack(captured)
}
