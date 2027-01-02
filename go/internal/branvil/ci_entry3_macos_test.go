package branvil_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor/executortest"
	"guildbotics/go/internal/runner/native"
)

// The real runner loop against the service's runner API, with macOS jobs run
// by a stand-in for Tart.

// tartScript stands in for tart: a VM is a directory, which is also the home
// directory of its user, and a command in it runs on this machine with the
// transfer directory at its place. It records its calls, and a command's flushes.
const tartScript = `#!/bin/sh
echo "tart $*" >>"$TART_HOME/calls"
vms=$TART_HOME/vms
case $1 in
list) ls "$vms" ;;
clone) cp -R "$vms/$2" "$vms/$3" ;;
set | stop) ;;
delete) rm -r "$vms/$2" ;;
run)
    for a; do
        case $a in --dir=io:*:ro) io=${a#--dir=io:} ;; esac
        name=$a
    done
    trap 'echo "stopped $name" >>"$TART_HOME/calls"; exit 0' INT
    echo "${io%:ro}" >"$vms/$name.io"
    while :; do sleep 0.05; done
    ;;
exec)
    name=$2
    io=$(cat "$vms/$name.io") || exit 1
    shift 2
    for a; do
        shift
        set -- "$@" "$(printf '%s' "$a" | sed "s|/Volumes/My Shared Files/io|$io|g")"
    done
    exec env HOME="$vms/$name" PATH="$TART_HOME/bin:/usr/bin:/bin" "$@"
    ;;
esac
`

// macImage is also the name of the Linux image the fake executor holds: a
// job's OS alone decides where it runs.
const macImage, macDigest = "alpine", "abababababababababababababababababababababababababababababababab"

// standInTart is a prepared Mac's Tart; privileged is Softnet's permission.
func standInTart(t *testing.T, privileged bool) *native.Tart {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	dir := t.TempDir()
	tart := native.New(native.Options{
		Home: dir, UserHome: dir, Language: "en", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Tart: filepath.Join(dir, "bin", "tart"), Softnet: filepath.Join(dir, "bin", "softnet"),
		Caffeinate: filepath.Join(dir, "bin", "caffeinate"), Privileged: func(string) bool { return privileged },
	})
	for path, text := range map[string]string{
		tart.Tart:    tartScript,
		tart.Softnet: "",
		tart.Caffeinate: "#!/bin/sh\necho \"caffeinate $*\" >>" +
			"'" + filepath.Join(tart.TartHome(), "calls") + "'\n",
		filepath.Join(tart.TartHome(), "bin", "sync"):                           "#!/bin/sh\necho flushed >>'" + filepath.Join(tart.TartHome(), "calls") + "'\n",
		filepath.Join(dir, "images.json"):                                       `{"docker.io/library/alpine:latest": "sha256:` + macDigest + `"}`,
		filepath.Join(tart.TartHome(), "vms", "image-"+macDigest, "from-image"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tart
}

// calls are the recorded calls that start with prefix.
func calls(t *testing.T, tart *native.Tart, prefix string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(tart.TartHome(), "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for line := range strings.Lines(string(data)) {
		if strings.HasPrefix(line, prefix) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found
}

// onlyTheImageIsLeft checks that every job's VM stopped and is gone.
func onlyTheImageIsLeft(t *testing.T, tart *native.Tart) {
	t.Helper()
	vms, err := filepath.Glob(filepath.Join(tart.TartHome(), "vms", "*", ""))
	if err != nil {
		t.Fatal(err)
	}
	vms = slices.DeleteFunc(vms, func(path string) bool { return strings.HasSuffix(path, ".io") })
	if len(vms) != 1 || !strings.HasSuffix(vms[0], "image-"+macDigest) {
		t.Errorf("VMs left: %v", vms)
	}
	if started, stopped := calls(t, tart, "tart run"), calls(t, tart, "stopped"); len(started) != len(stopped) {
		t.Errorf("%d VMs started and %d stopped", len(started), len(stopped))
	}
}

func macJob(name, rest string, commands ...string) string {
	return fmt.Sprintf("[[jobs]]\nname = %q\nos = \"macos\"\nimage = %q\ncommands = ['''%s''']\n%s\n\n", name, macImage, strings.Join(commands, "''', '''"), rest)
}

func TestAMacOSJobRunsInAVMOfItsOwn(t *testing.T) {
	t.Parallel()
	tart := standInTart(t, true)
	w := newRunnerWorld(t, macJob("build", "artifacts = [{name = \"report\", paths = [\"out\"]}]\ncache = {paths = [\"kept\"], key_files = [\".guildbotics-ci.toml\"]}",
		"echo 'two  words' kept", "ls \"$HOME/from-image\" && cat .guildbotics-ci.toml | head -1 && echo $GB_CI_SHA",
		"cat kept/value || echo no cache", "mkdir -p out kept; echo made >out/report.txt; echo from an earlier job >kept/value"), 10, nil)
	w.limit(map[string]any{"max_cpus": 3, "max_memory_mib": 6144})
	both := runner.WithNative(executortest.NewFake(), tart)
	run := func() (check branviltest.J, log string) {
		t.Helper()
		branviltest.Eventually(t, "the job ends", func() bool {
			w.once(both)
			check = w.check("build")
			return check.S("status") == "completed"
		})
		log = w.log(check.S("attempt_id"))
		if check.S("conclusion") != "success" {
			t.Fatalf("%v: %s", check, log)
		}
		onlyTheImageIsLeft(t, tart)
		return check, log
	}

	check, log := run()
	if got := w.Job(check.S("attempt_id")).S("image_digest"); got != "sha256:"+macDigest {
		t.Errorf("image digest %s", got)
	}
	for _, want := range []string{"\n$ echo 'two  words' kept\ntwo  words kept\n", "/from-image\n[[jobs]]\n" + w.head + "\n", "no cache"} {
		if !strings.Contains(log, want) {
			t.Errorf("%q not in %s", want, log)
		}
	}
	status, data := w.Artifact(w.head, "report", w.Mira)
	if status != http.StatusOK {
		t.Fatalf("artifact: %d %s", status, data)
	}
	files, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	// Reading a file to its end checks its CRC too.
	if report, err := fs.ReadFile(files, "out/report.txt"); err != nil || string(report) != "made\n" {
		t.Errorf("artifact %q %v", report, err)
	}
	for _, file := range files.File {
		// Bit 11 says that the name is UTF-8.
		if file.Mode() != 0o644 || file.Flags&(1<<11) == 0 {
			t.Errorf("%s has the mode %v and the flags %#x", file.Name, file.Mode(), file.Flags)
		}
	}
	// What the commands wrote is on the disk before the VM stops.
	if flushed := calls(t, tart, "flushed"); len(flushed) != 1 {
		t.Errorf("flushed %d times", len(flushed))
	}

	// The VM has the runner's size, reaches nothing without the network and
	// only public addresses with it, and keeps the Mac awake.
	name := "job-" + strings.ToLower(check.S("attempt_id"))
	if set := calls(t, tart, "tart set"); !slices.Equal(set, []string{"tart set " + name + " --cpu 3 --memory 6144"}) {
		t.Errorf("set: %v", set)
	}
	if started := calls(t, tart, "tart run")[0]; !strings.HasSuffix(started, ":ro --net-softnet-block=0.0.0.0/0,@host "+name) {
		t.Errorf("without the network: %s", started)
	}
	if awake := calls(t, tart, "caffeinate -i -w "); len(awake) != 1 {
		t.Errorf("caffeinate: %v", awake)
	}
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(http.StatusOK, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "ci_network": true})

	// A job after the merge finds what this one kept.
	pull := w.OK(w.RepoPath()+"/pulls/1", w.Owner)
	w.Want(http.StatusOK, "POST", w.RepoPath()+"/pulls/1/merge", w.Owner,
		map[string]any{"expected_head": w.head, "expected_base": pull.S("base_sha")})
	w.SyncMain()
	w.head = w.PushChange("next", "f.txt", "next")
	w.OpenPull("next", []any{})
	if _, log = run(); !strings.Contains(log, "\nfrom an earlier job\n") || strings.Contains(log, "\nno cache\n") {
		t.Errorf("without the cache: %s", log)
	}
	if started := calls(t, tart, "tart run")[1]; !strings.Contains(started,
		" --net-softnet-block=@host --net-softnet-allow=out proto udp @host port 53,out proto tcp @host port 53 job-") {
		t.Errorf("with the network: %s", started)
	}
}

// However a job ends, its VM goes, and so does one a killed runner left.
func TestAMacOSJobsVMGoesWithTheJob(t *testing.T) {
	t.Parallel()
	const forever = "exec >&- 2>&-; while [ -d \"$HOME\" ]; do sleep 0.05; done"
	tart := standInTart(t, true)
	w := newRunnerWorld(t, macJob("fails", "", "exit 7", "echo went on")+macJob("slow", "timeout_secs = 2", forever)+macJob("gone", "", "rm \"$HOME.io\"; exit 1")+macJob("stopped", "", forever), 3, nil)
	both := runner.WithNative(executortest.NewFake(), tart)
	for range 3 {
		w.once(both)
	}
	if c := w.check("fails"); c.S("conclusion") != "failure" || !strings.Contains(c.S("details"), "7") {
		t.Errorf("fails: %v", c)
	} else if log := w.log(c.S("attempt_id")); !strings.Contains(log, "$ exit 7") || strings.Contains(log, "went on") {
		t.Errorf("a command ran after the one that failed: %s", log)
	}
	if c := w.check("slow"); c.S("conclusion") != "timed_out" {
		t.Errorf("slow: %v", c)
	}
	if c := w.check("gone"); c.S("conclusion") != "startup_failure" {
		t.Errorf("a VM that went during the job: %v", c)
	}
	onlyTheImageIsLeft(t, tart)

	left := filepath.Join(tart.TartHome(), "vms", "job-left")
	if err := os.Mkdir(left, 0o755); err != nil {
		t.Fatal(err)
	}
	served := w.serve(both)
	branviltest.Eventually(t, "the job runs in its VM", func() bool {
		return strings.Contains(w.log(w.check("stopped").S("attempt_id")), "macOS VM prepared")
	})
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the leftover VM: %v", err)
	}
	id := w.check("stopped").S("attempt_id")
	w.Want(http.StatusOK, "POST", fmt.Sprintf("%s/jobs/%s/cancel", w.RepoPath(), id), w.Owner, nil)
	w.revoke()
	_ = ended(t, served)
	onlyTheImageIsLeft(t, tart)
}

// aMachine is the fake executor on a machine of known capacity, which member
// runs need.
type aMachine struct{ *executortest.Fake }

func (aMachine) Machine() *ci.Machine {
	return &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384}
}

// preparedMembers is a runner's side of member runs, ready for one.
type preparedMembers struct{ runner.MemberRuns }

func (preparedMembers) StartedRuns() []string { return nil }

func (preparedMembers) Inventory(context.Context, *runner.API) ci.MemberInventory {
	return ci.MemberInventory{Snapshots: []string{"prepared"}, Checkouts: []string{}}
}

// A Mac whose Tart cannot run jobs goes on with the Linux jobs and the member
// runs, and says why it takes no macOS job.
func TestAnUnusableTartLeavesTheLinuxJobsAndMemberRuns(t *testing.T) {
	t.Parallel()
	w := newRunnerWorld(t, "[[jobs]]\nname = 'linux'\nimage = 'alpine'\ncommands = ['echo ok']\n\n"+macJob("mac", "", "echo ok"), 3, nil)
	if err := w.Service.App.CISettings().SetMemberRunsEnabled("runner1", true); err != nil {
		t.Fatal(err)
	}
	w.runner.MemberRuns = preparedMembers{}
	both := runner.WithNative(aMachine{executortest.NewFake()}, standInTart(t, false))
	if !w.once(both) || w.check("linux").S("conclusion") != "success" {
		t.Errorf("linux: %v", w.check("linux"))
	}
	if w.once(both) {
		t.Errorf("mac: %v", w.check("mac"))
	}
	capacity, release, err := w.Service.App.MemberRunCapacity()
	if err != nil {
		t.Fatal(err)
	}
	release()
	if len(capacity.Remote) != 1 || capacity.Remote[0].Ready == nil {
		t.Errorf("the Mac takes no member run: %+v", capacity.Remote)
	}
	row := branviltest.RunnerRow(t, w.CISettings(), "runner1")
	if detail := row.S("executor_detail"); row.S("executor_state") != "ready" || !strings.Contains(detail, "is not owned by root with the setuid bit") {
		t.Errorf("runner %v", row)
	}
}
