// Package membergit carries member Git between the code host and the
// checkouts of a member. History crosses the host/guest boundary as bundles,
// never as a repository; the host's own Git runs apart from the system's and
// the user's Git configuration, credential helpers and GIT_* variables.
package membergit

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
)

const (
	maxOutput = 1 << 24
	published = "refs/guildbotics/published/"
)

var checkCommits = []string{"cat-file", "--batch-check=%(objecttype)"}

// Output is how a Git process ended.
type Output struct {
	Code           int
	Stdout, Stderr []byte
}

// Text is stdout as text without its surrounding blanks.
func (o Output) Text() string { return strings.TrimSpace(base.UTF8Lossy(o.Stdout)) }

func (o Output) checked() (Output, error) { return o.checkedText(false) }

// checkedBundle never lets a failed bundle's binary output into a diagnostic.
func (o Output) checkedBundle() (Output, error) {
	if o.Code != 0 {
		o.Stdout = nil
	}
	return o.checked()
}

// checkedText refuses a failed process with its diagnostic: stderr, or
// stdout without one, or both when combine. An oversized stream is dropped
// as a whole: a credential is never split across a cutoff before the
// response's redactor can recognize it.
func (o Output) checkedText(combine bool) (Output, error) {
	if o.Code == 0 {
		return o, nil
	}
	text := func(b []byte) string {
		if len(b) > 4096 {
			return ""
		}
		return base.UTF8Lossy(b)
	}
	reason := text(o.Stderr)
	switch {
	case combine:
		reason = text(o.Stdout) + "\n" + text(o.Stderr)
	case len(o.Stderr) == 0:
		reason = text(o.Stdout)
	}
	return o, capability.Refusal("capabilities.member_git.git_failed_reason", "reason", strings.TrimSpace(reason))
}

func failure(key string) error {
	return capability.Refusal(map[string]string{
		"git_failed": "capabilities.member_git.git_failed",
		"timeout":    "capabilities.member_git.operation_timeout",
		"redirect":   "capabilities.member_git.redirect",
		"unprepared": "capabilities.member_git.checkout_required",
		"detached":   "capabilities.member_git.detached",
		"bundle":     "capabilities.member_git.invalid_bundle",
		"path":       "capabilities.member_git.invalid_path",
		"work":       "capabilities.member_git.work_required",
		"assignment": "capabilities.member_git.checkout_reassigned",
	}[key])
}

func lockError(err error) error {
	if _, ok := errors.AsType[*base.LockTimeoutError](err); ok {
		return capability.Refusal("capabilities.member_git.lock_timeout")
	}
	return failure("git_failed")
}

func branchError(key, branch string) error { return capability.Refusal(key, "branch", branch) }

func remaining(deadline time.Time) (time.Duration, error) {
	left := time.Until(deadline)
	if left <= 0 {
		return 0, failure("timeout")
	}
	return left, nil
}

func hold(path string, deadline time.Time) (*base.FileLock, error) {
	wait, err := remaining(deadline)
	if err != nil {
		return nil, err
	}
	lock, err := base.HoldLock(path, wait)
	if err != nil {
		return nil, lockError(err)
	}
	return lock, nil
}

// object accepts only a full lowercase object name.
func object(name string) error {
	if !protocol.GitObject(name) {
		return failure("bundle")
	}
	return nil
}

func lines(names []string) []byte { return []byte(strings.Join(names, "\n") + "\n") }

// existingCommits are the names among names whose commit the repository
// git reads holds, asked of one Git: a tag counts by its commit.
func existingCommits(names []string, git func(input []byte) (Output, error)) (map[string]bool, error) {
	candidates := []string{}
	seen := map[string]bool{}
	bound := 0
	for _, name := range names {
		if err := object(name); err != nil {
			return nil, err
		}
		if !seen[name] {
			seen[name] = true
			candidates = append(candidates, name)
			// Git echoes the entire expression for a missing commit.
			bound += len(name) + len("^{commit} missing\n")
			if bound > maxOutput {
				return nil, failure("bundle")
			}
		}
	}
	present := map[string]bool{}
	if len(candidates) == 0 {
		return present, nil
	}
	slices.Sort(candidates)
	var input []byte
	for _, name := range candidates {
		input = append(input, name+"^{commit}\n"...)
	}
	output, err := git(input)
	if err == nil {
		output, err = output.checked()
	}
	if err != nil {
		return nil, err
	}
	text, ok := strings.CutSuffix(string(output.Stdout), "\n")
	answers := strings.Split(text, "\n")
	if !ok || len(answers) != len(candidates) {
		return nil, failure("git_failed")
	}
	for i, name := range candidates {
		switch answers[i] {
		case "commit":
			present[name] = true
		case name + "^{commit} missing":
		default:
			return nil, failure("git_failed")
		}
	}
	return present, nil
}

// Origin is a bare repository the host created under its private root for
// one repository of the code host. No constructor takes a clone's Git
// directory or configuration.
type Origin struct {
	program, root, dir, url string
	deadline                time.Time
}

// temporary is a new private directory under the host's root.
func (o *Origin) temporary(name string) (string, error) {
	parent := filepath.Join(o.root, "tmp")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", failure("git_failed")
	}
	dir, err := os.MkdirTemp(parent, name+"-")
	if err != nil {
		return "", failure("git_failed")
	}
	return dir, nil
}

// OpenOrigin opens, or first creates, root's repository of repository whose
// remote is url, for operations that end by deadline.
func OpenOrigin(ctx context.Context, program, root, repository, url string, deadline time.Time) (*Origin, error) {
	if strings.HasPrefix(repository, "/") || slices.ContainsFunc(strings.Split(repository, "/"), func(v string) bool {
		return v == "" || v == "." || v == ".." || strings.ContainsAny(v, "\\\x00:")
	}) {
		return nil, failure("path")
	}
	if err := repositoryPath(repository); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "repositories", filepath.FromSlash(repository)+".git")
	parent := filepath.Dir(dir)
	for _, path := range []string{root, parent} {
		if _, err := base.HostDirectory(path, true); err != nil {
			return nil, failure("git_failed")
		}
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, failure("git_failed")
	}
	o := &Origin{program: program, root: root, dir: dir, url: url, deadline: deadline}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		out, err := o.commandAt(ctx, parent, []string{"init", "--bare", "-q", "--", filepath.Base(dir)}, nil, nil, maxOutput)
		if err == nil {
			_, err = out.checked()
		}
		if err != nil {
			return nil, err
		}
	}
	if _, err := base.HostDirectory(dir, false); err != nil {
		return nil, failure("git_failed")
	}
	if _, err := o.Git(ctx, nil, "config", "--replace-all", "remote.origin.url", url); err != nil {
		return nil, err
	}
	return o, nil
}

func repositoryPath(repository string) error {
	if !branvil.ValidAgentRepository(repository) {
		return capability.Refusal("capabilities.member_git.invalid_repository", "repository", repository)
	}
	return nil
}

// exitError is a process that ended with an exit code.
type exitError interface {
	error
	ExitCode() int
}

// capped keeps the first limit bytes written to it and drains the rest, so
// the process never blocks on a full pipe.
type capped struct {
	bytes.Buffer
	limit int
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - c.Len(); room < len(p) {
		c.over = true
		c.Buffer.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return c.Buffer.Write(p)
}

// commandAt runs the host's Git in cwd with input, isolated from every Git
// configuration but the repository's own and from the caller's GIT_*.
func (o *Origin) commandAt(ctx context.Context, cwd string, args, env []string, input []byte, limit int) (Output, error) {
	wait, err := remaining(o.deadline)
	if err != nil {
		return Output{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	cmd := base.Command(ctx, o.program, append([]string{"-c", "fetch.fsckObjects=true"}, args...),
		runner.GitEnv(os.DevNull, env), cwd)
	stdout, stderr := &capped{limit: limit}, &capped{limit: maxOutput}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), stdout, stderr
	err = cmd.Run()
	switch exit, exited := errors.AsType[exitError](err); {
	case ctx.Err() != nil:
		return Output{}, failure("timeout")
	case stdout.over || stderr.over:
		return Output{}, failure("bundle")
	case err == nil:
		return Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
	case exited:
		code := exit.ExitCode()
		if code < 0 {
			code = 1
		}
		return Output{Code: code, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
	default:
		return Output{}, failure("git_failed")
	}
}

func (o *Origin) run(ctx context.Context, input []byte, args ...string) (Output, error) {
	return o.commandAt(ctx, o.dir, args, nil, input, maxOutput)
}

// Git runs args in the repository and refuses a failure.
func (o *Origin) Git(ctx context.Context, input []byte, args ...string) (Output, error) {
	out, err := o.run(ctx, input, args...)
	if err != nil {
		return out, err
	}
	return out.checked()
}

func (o *Origin) existingCommits(ctx context.Context, names []string) (map[string]bool, error) {
	return existingCommits(names, func(input []byte) (Output, error) { return o.Git(ctx, input, checkCommits...) })
}

// branch refuses a name Git would not take for a branch.
func (o *Origin) branch(ctx context.Context, branch string) error {
	out, err := o.run(ctx, nil, "check-ref-format", "--branch", branch)
	if err != nil {
		return err
	}
	if out.Code != 0 || strings.HasPrefix(branch, "-") || out.Text() != branch {
		return branchError("capabilities.member_git.invalid_branch", branch)
	}
	return nil
}

// authenticated runs args against the remote the repository was opened
// for, with the credential, if any, through a private askpass program:
// never in a URL or an argument. A redirect (insteadOf, pushurl) is refused
// before the credential is handed to Git.
func (o *Origin) authenticated(ctx context.Context, credential *base.GitCredential, input []byte, args ...string) (Output, error) {
	for _, check := range [][]string{{"remote", "get-url", "--all", "origin"}, {"remote", "get-url", "--push", "--all", "origin"}} {
		out, err := o.Git(ctx, nil, check...)
		if err != nil {
			return out, err
		}
		if out.Text() != o.url {
			return Output{}, failure("redirect")
		}
	}
	var env []string
	if credential != nil {
		temporary, err := o.temporary("askpass")
		if err != nil {
			return Output{}, err
		}
		// The script and the credential live until the process settles.
		defer os.RemoveAll(temporary)
		script := filepath.Join(temporary, "askpass.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$1\" in\n*Username*) printf '%s\\n' \"$GIT_USERNAME\" ;;\n*Password*) printf '%s\\n' \"$GIT_PASSWORD\" ;;\nesac\n"), 0o700); err != nil {
			return Output{}, failure("git_failed")
		}
		env = []string{"GIT_ASKPASS=" + script, "GIT_USERNAME=" + credential.Username(), "GIT_PASSWORD=" + credential.Password()}
	}
	// The repository's own configuration may not add a credential helper.
	out, err := o.commandAt(ctx, o.dir, append([]string{"-c", "credential.helper="}, args...), env, input, maxOutput)
	if err != nil {
		return out, err
	}
	return out.checkedText(args[0] == "push")
}

// Fetch updates the repository's tracking refs and tags from the remote
// and remembers their commits.
func (o *Origin) Fetch(ctx context.Context, credential *base.GitCredential) error {
	if _, err := o.authenticated(ctx, credential, nil, "fetch", "-q", "--prune", "origin",
		"+refs/heads/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*"); err != nil {
		return err
	}
	refs, err := o.Refs(ctx, "refs/remotes/origin/", "refs/tags/")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(refs))
	for _, name := range refs {
		names = append(names, name)
	}
	return o.remember(ctx, names)
}

// CompleteHistory combines the fetched objects with a client's history in
// a disposable repository and bundles the history of the client's refs and
// head. Only the client's refs select the bundle; fetched refs never escape.
// The caller holds the member Git lock through the export.
func (o *Origin) CompleteHistory(ctx context.Context, incoming []byte, others []*Origin, refs map[string]string, head string) ([]byte, error) {
	temporary, err := o.temporary("history")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temporary)
	assembled, err := OpenOrigin(ctx, o.program, temporary, "copy/repository", "", o.deadline)
	if err != nil {
		return nil, err
	}
	// Borrow only private objects; never import fetched refs or expose
	// alternates to guests.
	var alternates strings.Builder
	for _, origin := range append([]*Origin{o}, others...) {
		objects, err := filepath.EvalSymlinks(filepath.Join(origin.dir, "objects"))
		if err != nil || !filepath.IsAbs(objects) {
			return nil, failure("git_failed")
		}
		if strings.ContainsAny(objects, "\n\r") {
			return nil, failure("path")
		}
		alternates.WriteString(objects + "\n")
	}
	if err := os.WriteFile(filepath.Join(assembled.dir, "objects", "info", "alternates"), []byte(alternates.String()), 0o600); err != nil {
		return nil, failure("git_failed")
	}
	if len(incoming) > 0 {
		path := filepath.Join(temporary, "delta.bundle")
		if err := os.WriteFile(path, incoming, 0o600); err != nil {
			return nil, failure("git_failed")
		}
		for _, args := range [][]string{{"bundle", "verify", path}, {"bundle", "unbundle", path}} {
			if _, err := assembled.Git(ctx, nil, args...); err != nil {
				return nil, err
			}
		}
	}
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	slices.Sort(names)
	var revisions []string
	for _, name := range names {
		if !strings.HasPrefix(name, "refs/heads/") && !strings.HasPrefix(name, "refs/remotes/") && !strings.HasPrefix(name, "refs/tags/") {
			return nil, failure("bundle")
		}
		if err := object(refs[name]); err != nil {
			return nil, err
		}
		if _, err := assembled.Git(ctx, nil, "update-ref", name, refs[name]); err != nil {
			return nil, err
		}
		revisions = append(revisions, name)
	}
	if !strings.HasPrefix(head, "refs/heads/") {
		if err := object(head); err != nil {
			return nil, err
		}
		if _, err := assembled.Git(ctx, nil, "update-ref", "refs/guildbotics/detached", head); err != nil {
			return nil, err
		}
		revisions = append(revisions, "refs/guildbotics/detached")
	}
	if len(revisions) == 0 {
		return []byte{}, nil
	}
	out, err := assembled.commandAt(ctx, assembled.dir, []string{"bundle", "create", "-", "--stdin"}, nil, lines(revisions), protocol.MaxMemberBundle)
	if err == nil {
		out, err = out.checkedBundle()
	}
	return out.Stdout, err
}

// remember keeps the commits as published history: their objects stay
// whatever the remote later deletes.
func (o *Origin) remember(ctx context.Context, names []string) error {
	names = slices.Clone(names)
	slices.Sort(names)
	var input strings.Builder
	for _, name := range slices.Compact(names) {
		if err := object(name); err != nil {
			return err
		}
		input.WriteString("update " + published + name + " " + name + "\n")
	}
	_, err := o.Git(ctx, []byte(input.String()), "update-ref", "--stdin")
	return err
}

// Refs are the repository's refs under prefixes, all of them for none.
func (o *Origin) Refs(ctx context.Context, prefixes ...string) (map[string]string, error) {
	out, err := o.Git(ctx, nil, append([]string{"for-each-ref", "--format=%(refname) %(objectname)"}, prefixes...)...)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(out.Text()) {
		name, sha, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok {
			return nil, failure("bundle")
		}
		if err := object(sha); err != nil {
			return nil, err
		}
		refs[name] = sha
	}
	return refs, nil
}

// receive sets branch to head, from incoming when the repository lacks it;
// false when the repository still cannot reach head.
func (o *Origin) receive(ctx context.Context, branch, head string, incoming []byte, bundled bool) (bool, error) {
	if err := o.branch(ctx, branch); err != nil {
		return false, err
	}
	if err := object(head); err != nil {
		return false, err
	}
	reference := "refs/heads/" + branch
	if !bundled {
		present, err := o.run(ctx, nil, "cat-file", "-e", head+"^{commit}")
		if err != nil || present.Code != 0 {
			return false, err
		}
		_, err = o.Git(ctx, nil, "update-ref", reference, head)
		return err == nil, err
	}
	if len(incoming) > protocol.MaxMemberBundle {
		return false, failure("bundle")
	}
	temporary, err := o.temporary("bundle")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(temporary)
	path := filepath.Join(temporary, "in.bundle")
	if err := os.WriteFile(path, incoming, 0o600); err != nil {
		return false, failure("git_failed")
	}
	verified, err := o.run(ctx, nil, "bundle", "verify", path)
	if err != nil || verified.Code != 0 {
		return false, err
	}
	if _, err := o.Git(ctx, nil, "fetch", "-q", "--no-tags", "--", path, "+"+reference+":"+reference); err != nil {
		return false, err
	}
	resolved, err := o.Git(ctx, nil, "rev-parse", "--verify", reference)
	if err != nil {
		return false, err
	}
	if resolved.Text() != head {
		return false, failure("bundle")
	}
	return true, nil
}

// push pushes branch to the remote; false when the remote already has it.
func (o *Origin) push(ctx context.Context, branch string, credential *base.GitCredential) (bool, error) {
	if err := o.branch(ctx, branch); err != nil {
		return false, err
	}
	reference, remote := "refs/heads/"+branch, "refs/remotes/origin/"+branch
	refs, err := o.Refs(ctx, reference, remote)
	if err != nil {
		return false, err
	}
	head, ok := refs[reference]
	if !ok {
		return false, branchError("capabilities.member_git.branch_empty", branch)
	}
	if refs[remote] == head {
		return false, nil
	}
	if _, err := o.authenticated(ctx, credential, nil, "push", "--porcelain", "--no-follow-tags", "origin", reference+":"+reference); err != nil {
		if failed, ok := errors.AsType[*capability.Error](err); ok && failed.Key == "capabilities.member_git.git_failed_reason" {
			return false, capability.Refusal("capabilities.member_git.push_failed", append([]string{"branch", branch}, failed.Params...)...)
		}
		return false, err
	}
	if err := o.remember(ctx, []string{head}); err != nil {
		return false, err
	}
	_, err = o.Git(ctx, nil, "update-ref", remote, head)
	return err == nil, err
}

// log lists the commits of branch the remote's tracking refs lack.
func (o *Origin) log(ctx context.Context, branch string) ([][2]string, error) {
	out, err := o.Git(ctx, nil, "log", "--format=%H%x00%s", "refs/heads/"+branch, "--not", "--remotes=origin", "--")
	if err != nil {
		return nil, err
	}
	var commits [][2]string
	for line := range strings.Lines(out.Text()) {
		if sha, subject, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\x00"); ok {
			commits = append(commits, [2]string{sha, subject})
		}
	}
	return commits, nil
}
