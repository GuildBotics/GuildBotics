package member

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// The entry contracts of `member git`: each command goes in as the
// workflow guest's member argv, or as a Hub request; the embedded Branvil is
// the code host behind it, and gitVM answers the processes the host sends
// to the command's microVM.

const (
	gitRepo = "acme/demo"
	// gitFork is a repository of another workspace: readable, outside the
	// write scope.
	gitFork = "fork/repo"
)

// longPaths lets the fixture's Git on Windows open what a test's long
// directory holds, as any Git in a microVM can.
var longPaths = []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.longPaths", "GIT_CONFIG_VALUE_0=true"}

// hostGit runs the fixture's Git on the host, without the system's or the
// user's configuration.
func hostGit(t *testing.T, dir string, input []byte, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(branviltest.GitPath(t), args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}, longPaths...)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &stdout, &stderr
	err := cmd.Run()
	return strings.TrimSpace(stdout.String()), stderr.String(), err
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, stderr, err := hostGit(t, dir, nil, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr)
	}
	return out
}

func gitInput(t *testing.T, dir string, input []byte, args ...string) string {
	t.Helper()
	out, stderr, err := hostGit(t, dir, input, args...)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr)
	}
	return out
}

func stage(t *testing.T, dir, value string) {
	t.Helper()
	memberFile(t, filepath.Join(dir, "readme"), value)
	gitIn(t, dir, "add", "readme")
}

// vmFault is a failure of the command's microVM.
type vmFault struct {
	// fail: a process with this argument does not run.
	fail string
	// partialRM: rm removes the clone's .git, then the microVM fails.
	partialRM bool
	// exit: the next times processes with an argument containing exit
	// end with code without running.
	exit        string
	code, times int
}

// launch is a process the host asked of the microVM.
type launch struct {
	cwd  string
	argv []string
	env  map[string]string
}

// onHost is the directory of the host that is at guest in the microVM: on
// Unix the same path, on Windows the drive's.
func onHost(guest string) string {
	if runtime.GOOS != "windows" {
		return guest
	}
	return guest[1:2] + ":" + guest[2:]
}

// gitVM is the command's microVM. Its clone disk is the host's directory,
// and it runs every process without the host's environment.
type gitVM struct {
	mu       sync.Mutex
	launched []launch
	fault    *vmFault
}

func (v *gitVM) fail(fault *vmFault) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fault = fault
}

// launches are the processes the host asked for since the last call.
func (v *gitVM) launches() []launch {
	v.mu.Lock()
	defer v.mu.Unlock()
	launched := v.launched
	v.launched = nil
	return launched
}

func (v *gitVM) run(p vm.GuestProcess) (vm.Output, error) {
	v.mu.Lock()
	v.launched = append(v.launched, launch{p.Cwd, p.Argv, p.Env})
	fault := v.fault
	if fault != nil && fault.exit != "" && slices.ContainsFunc(p.Argv, func(a string) bool { return strings.Contains(a, fault.exit) }) {
		if fault.times--; fault.times == 0 {
			v.fault = nil
		}
		v.mu.Unlock()
		return vm.Output{Code: fault.code}, nil
	}
	v.mu.Unlock()
	switch {
	case fault != nil && fault.partialRM && p.Argv[0] == "rm":
		if err := os.RemoveAll(filepath.Join(p.Cwd, p.Argv[len(p.Argv)-1], ".git")); err != nil {
			return vm.Output{}, err
		}
		return vm.Output{}, errors.New("partial removal")
	case fault != nil && fault.fail != "" && slices.Contains(p.Argv, fault.fail):
		return vm.Output{}, errors.New("injected failure")
	}
	cmd := exec.Command(p.Argv[0], p.Argv[1:]...)
	cmd.Dir = onHost(p.Cwd)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GUILDBOTICS_TEST_GUEST=1",
		"TMPDIR=" + filepath.ToSlash(os.TempDir())}, longPaths...)
	for k, value := range p.Env {
		cmd.Env = append(cmd.Env, k+"="+value)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(p.Stdin), &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exit.ExitCode()
	} else if err != nil {
		return vm.Output{}, &vm.Failure{Key: "capabilities.member_git.guest_start_failed", Params: []string{"reason", err.Error()}}
	}
	if runtime.GOOS == "windows" && slices.Contains(p.Argv, "--git-common-dir") {
		// The microVM's Git names the clone's path there, not the drive's.
		stdout.Reset()
		stdout.WriteString(p.Cwd + "/.git\n")
	}
	if stdout.Len() > p.Limit {
		return vm.Output{}, &vm.Failure{Key: "capabilities.member_git.guest_stdout_limit", Params: []string{"reason", "limit"}}
	}
	return vm.Output{Code: code, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
}

// serve answers the processes of one command until it ends.
func (v *gitVM) serve(t *testing.T) (*environment.GuestProcesses, func()) {
	processes := environment.NewGuestProcesses()
	jobs, err := processes.Take()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case job := <-jobs.Jobs():
				out, err := v.run(job.Process)
				job.Reply <- environment.GuestResult{Output: out, Err: err}
			case <-done:
				return
			}
		}
	}()
	return processes, func() {
		close(done)
		<-finished
		jobs.Close()
		jobs.Done()
	}
}

type gitEntry struct {
	t      *testing.T
	root   string
	s      Service
	server *branviltest.Server
	// bare is the service's own repository of acme/demo; seed another
	// pusher's clone, which writes to the service's disk without its hooks.
	bare, seed string
	// clones is the member's clone disk, which the command's microVM mounts.
	clones string
	vm     *gitVM
}

// newGitEntry is acme/demo, whose main has one commit with a readme.
func newGitEntry(t *testing.T) *gitEntry {
	t.Helper()
	e := newEmptyGitEntry(t)
	gitIn(t, e.seed, "push", "-q", "origin", "main")
	gitIn(t, e.bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return e
}

// newEmptyGitEntry leaves the seed's first commit local.
func newEmptyGitEntry(t *testing.T) *gitEntry {
	t.Helper()
	s, server := memberServer(t, true)
	memberFile(t, filepath.Join(s.IdentityRoot, ".guildbotics/config/team/members/alex/identity.yml"),
		"person_id: alex\nname: Alex\nperson_type: agent\naccount_info: {git_user: Fixture Member, git_email: fixture@example.invalid}\n")
	root := filepath.Dir(s.Workspace)
	e := &gitEntry{t: t, root: root, s: s, server: server, bare: s.Branvil.Layout.RepoDir(gitRepo),
		seed: filepath.Join(root, "seed"), clones: filepath.Join(s.Workspace, ".guildbotics/local/clones/alex"), vm: &gitVM{}}
	if err := os.MkdirAll(e.seed, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, e.seed, "init", "-qb", "main")
	receive := "git -c core.hooksPath=" + filepath.Join(root, "no-hooks") + " receive-pack"
	for _, remote := range [][2]string{{"origin", gitRepo}, {"fork", gitFork}} {
		gitIn(t, e.seed, "remote", "add", remote[0], s.Branvil.Layout.RepoDir(remote[1]))
		gitIn(t, e.seed, "config", "remote."+remote[0]+".receivepack", receive)
	}
	stage(t, e.seed, "first\n")
	gitIn(t, e.seed, "commit", "-qm", "first")
	if err := os.MkdirAll(e.clones, 0o700); err != nil {
		t.Fatal(err)
	}
	return e
}

// fork is the member's workspace fork/repo, from the same first commit.
func (e *gitEntry) fork() {
	e.t.Helper()
	if status, reply := e.server.Post("/workspaces", branviltest.OwnerToken, map[string]any{"name": "fork"}); status != 201 {
		e.t.Fatalf("fork workspace: %d %v", status, reply)
	}
	if status, reply := e.server.Post("/repos", branviltest.OwnerToken, map[string]any{"path": gitFork}); status != 201 {
		e.t.Fatalf("fork repository: %d %v", status, reply)
	}
	gitIn(e.t, e.seed, "push", "-q", "fork", "main")
	gitIn(e.t, e.s.Branvil.Layout.RepoDir(gitFork), "symbolic-ref", "HEAD", "refs/heads/main")
}

// advance pushes a commit of the seed's main to the service.
func (e *gitEntry) advance(value string) string {
	e.t.Helper()
	stage(e.t, e.seed, value)
	gitIn(e.t, e.seed, "commit", "-qm", "remote")
	gitIn(e.t, e.seed, "push", "-q", "origin", "main")
	return gitIn(e.t, e.seed, "rev-parse", "HEAD")
}

// branch pushes a new branch of the service's main with one commit of file.
func (e *gitEntry) branch(branch, file, body string) string {
	e.t.Helper()
	gitIn(e.t, e.seed, "fetch", "-q", "origin")
	gitIn(e.t, e.seed, "checkout", "-qB", branch, "origin/main")
	memberFile(e.t, filepath.Join(e.seed, file), body)
	gitIn(e.t, e.seed, "add", file)
	gitIn(e.t, e.seed, "commit", "-qm", branch)
	gitIn(e.t, e.seed, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	head := gitIn(e.t, e.seed, "rev-parse", "HEAD")
	gitIn(e.t, e.seed, "checkout", "-q", "main")
	return head
}

// work is the kind and identity of the work a command runs for.
type work [2]string

func manual(identity string) work { return work{"manual", identity} }

// member is the guest of w running `member <args>`.
func (e *gitEntry) member(w work, stdin string, args ...string) host.MemberResult {
	e.t.Helper()
	inv := host.Invocation{PersonID: "alex", WorkKind: w[0], WorkIdentity: w[1], Cwd: e.clones, Access: wire.CommandAccess{}}
	processes, stop := e.vm.serve(e.t)
	defer stop()
	return e.s.Guest(e.t.Context(), args, stdin, inv, processes)
}

// command is `member git <command> --person alex <options>`.
func (e *gitEntry) command(w work, command, stdin string, options ...string) host.MemberResult {
	e.t.Helper()
	return e.member(w, stdin, append([]string{"git", command, "--person", "alex"}, options...)...)
}

func (e *gitEntry) prepareFor(w work, repo, branch string) host.MemberResult {
	e.t.Helper()
	return e.command(w, "prepare", "", "--repo", repo, "--branch", branch)
}

// prepare is the clone a manual work prepares for branch of acme/demo.
func (e *gitEntry) prepare(identity, branch string) string {
	e.t.Helper()
	return repoPath(e.t, e.prepareFor(manual(identity), gitRepo, branch))
}

func (e *gitEntry) commit(identity, path, message string) host.MemberResult {
	e.t.Helper()
	return e.command(manual(identity), "commit", message, "--repo-path", path, "--content-stdin")
}

func (e *gitEntry) push(identity, path string) host.MemberResult {
	e.t.Helper()
	return e.command(manual(identity), "push", "", "--repo-path", path)
}

func (e *gitEntry) publish(identity, path, message string) host.MemberResult {
	e.t.Helper()
	return e.command(manual(identity), "publish", message, "--repo-path", path, "--content-stdin")
}

// showOf is `member git show` of repository's default branch.
func (e *gitEntry) showOf(repository string, paths ...string) host.MemberResult {
	e.t.Helper()
	options := []string{"--repo", repository}
	for _, p := range paths {
		options = append(options, "--path="+p)
	}
	return e.command(manual("show"), "show", "", options...)
}

// exchange is one phase of an interactive client's current-workspace
// `git push` (`git commit` for its record phase) as a Hub request, with the
// bundle it sends and the one it receives.
func (e *gitEntry) exchange(phase protocol.MemberPhase, data map[string]any, incoming []byte) (protocol.MemberResult, []byte) {
	e.t.Helper()
	command := "push"
	if phase == protocol.MemberRecord || phase == protocol.MemberIdentity {
		command = "commit"
	}
	request := protocol.MemberRequest{
		Arguments: []string{"git", command, "--person", "alex", "--repo-path", "/never-open-on-host", "--workspace-mode", "current"},
		Phase:     &phase, Data: data,
	}
	var reader *bytes.Reader
	if incoming != nil {
		reader = bytes.NewReader(incoming)
	}
	var response Response
	if reader != nil {
		response = e.s.Execute(e.t.Context(), request, false, reader, nil)
	} else {
		response = e.s.Execute(e.t.Context(), request, false, nil, nil)
	}
	return response.Result, response.Payload
}

func repoPath(t *testing.T, result host.MemberResult) string {
	t.Helper()
	return textAt(okGit(t, result), "repo_path")
}

func okGit(t *testing.T, result host.MemberResult) map[string]any {
	t.Helper()
	return memberObject(t, result.ExitCode, result.Stdout, result.Stderr)
}

// refusedGit is a refusal the entry renders from key in English, with
// nothing on stdout.
func refusedGit(t *testing.T, result host.MemberResult, key string, args ...string) {
	t.Helper()
	if result.ExitCode == 0 || result.Stdout != "" || result.Stderr != "Error: "+base.T("en", key, args...)+"\n" {
		t.Fatalf("want %s %v, got %#v", key, args, result)
	}
}

// outOfScope is what an entry prints of a write outside the configured scope.
func outOfScope() string { return "Error: " + base.T("en", base.ErrServiceOutOfScope.Key()) + "\n" }

func gitCount(launches []launch) int {
	n := 0
	for _, l := range launches {
		if l.argv[0] == "git" {
			n++
		}
	}
	return n
}
