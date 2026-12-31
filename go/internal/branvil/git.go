package branvil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner"
)

// Git child processes. Every command is an argv array, runs in the isolated
// environment of runner.GitEnv with an empty stdin, and is bounded in time,
// output, and concurrency. The service's run in their own process group
// (git_unix.go): a terminal's Ctrl-C, or a supervisor that kills the
// service's group, never reaches Git in the middle of a ref update (killed
// there, it leaves lock files that refuse every later update of the ref).

// maxOutput is the largest stdout a service-side command may produce (diffs
// are the big ones).
const maxOutput = 64 << 20

// maxStderr is how much of a command's stderr is kept.
const maxStderr = 64 << 10

// termGrace is how long a command stopped at its time limit gets to remove
// its lock files before it is killed.
const termGrace = 2 * time.Second

// Git runs the service's Git commands.
type Git struct {
	layout  Layout
	lock    *os.File
	mu      sync.Mutex
	active  map[string]*gitActivity
	program string
	permits chan struct{}
	timeout time.Duration
}

// Output is a finished command's result.
type Output struct {
	Status int
	Stdout []byte
	Stderr string
	// Truncated is whether stdout was longer than the cap and was cut.
	Truncated bool
}

func (o *Output) ok() bool { return o.Status == 0 }

func (o *Output) text() string { return base.UTF8Lossy(o.Stdout) }

// newGit runs gitPath (absolute) at most concurrency at a time, each command
// for at most timeout.
func newGit(layout Layout, gitPath string, concurrency int, timeout time.Duration) *Git {
	return &Git{layout: layout, program: gitPath, permits: make(chan struct{}, max(concurrency, 1)), timeout: timeout}
}

// capped keeps the first limit bytes written to it and drains the rest, so
// the child never blocks on a full pipe.
type capped struct {
	buf   []byte
	limit int
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	keep := min(len(p), c.limit-len(c.buf))
	c.buf = append(c.buf, p[:keep]...)
	c.over = c.over || keep < len(p)
	return len(p), nil
}

// A request can end between the last successful Git operation or
// permit acquisition and Start. Only a live request needs a diagnostic.
func gitStartError(ctx context.Context, command string, err error) *AppError {
	if ctx.Err() != nil {
		return errUnavailable("Git is shutting down.")
	}
	return errInternal(fmt.Sprintf("cannot start %s: %v", command, err))
}

func (g *Git) command(ctx context.Context, args, env []string) *base.Cmd {
	return runner.HubGitCommand(ctx, g.program, string(g.layout), g.layout.GitConfig(), args, env)
}

// run runs git with args, on the repository dir unless it is empty.
func (g *Git) run(ctx context.Context, dir string, args ...string) (*Output, error) {
	return g.runEnv(ctx, dir, nil, args...)
}

// runEnv is run with extra environment variables (KEY=VALUE) for the child
// only (external sync passes its askpass settings this way, never through
// argv).
func (g *Git) runEnv(ctx context.Context, dir string, env []string, args ...string) (*Output, error) {
	return g.runInput(ctx, dir, env, nil, args...)
}

func (g *Git) runInput(ctx context.Context, dir string, env []string, input io.Reader, args ...string) (*Output, error) {
	select {
	case g.permits <- struct{}{}:
	case <-ctx.Done():
		return nil, errUnavailable("Git is shutting down.")
	}
	defer func() { <-g.permits }()
	argv := args
	if dir != "" {
		argv = append([]string{"--git-dir", base.GitPath(dir)}, args...)
	}
	runCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	cmd := g.command(runCtx, argv, env)
	stdout, stderr := &capped{limit: maxOutput}, &capped{limit: maxStderr}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, stdout, stderr
	// At its time limit, SIGTERM to its group (Git and the hooks it started)
	// lets Git remove its lock files; it is killed only when it has not
	// ended a moment later.
	cmd.SysProcAttr, cmd.ExtraFiles = groupAttr(), g.extraFiles()
	cmd.Cancel = func() error { return stopGroup(cmd.Process) }
	cmd.WaitDelay = termGrace
	finish, err := g.start(cmd, dir)
	if err != nil {
		return nil, gitStartError(ctx, "git", err)
	}
	err = cmd.Wait()
	finish(runCtx.Err() != nil)
	if err != nil && runCtx.Err() != nil {
		if ctx.Err() != nil {
			return nil, errUnavailable("Git is shutting down.")
		}
		first := ""
		if len(args) > 0 {
			first = args[0]
		}
		return nil, errUnavailable("git %s timed out.", first)
	}
	var exit interface{ ExitCode() int }
	if err != nil && !errors.As(err, &exit) {
		return nil, errInternal(fmt.Sprintf("git i/o: %v", err))
	}
	return &Output{
		Status:    cmd.ProcessState.ExitCode(),
		Stdout:    stdout.buf,
		Stderr:    base.UTF8Lossy(stderr.buf),
		Truncated: stdout.over,
	}, nil
}

// Keep Git's reason without echoing command arguments or the hook credential.
func gitDiagnostic(stderr string, private ...string) string {
	for _, value := range private {
		if value != "" {
			stderr = strings.ReplaceAll(stderr, value, "***")
		}
	}
	return upstreamGitFailure(&Output{Stderr: stderr}, "")
}

// runOK runs a command that must succeed and returns its trimmed stdout.
func (g *Git) runOK(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.run(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	if !out.ok() {
		return "", errInternal(fmt.Sprintf("git %s failed: %s", args[0], gitDiagnostic(out.Stderr, args...)))
	}
	return strings.TrimSpace(out.text()), nil
}

func (g *Git) version(ctx context.Context) (string, error) {
	return g.runOK(ctx, "", "version")
}

// initBare creates an empty bare repository owned by Branvil.
func (g *Git) initBare(ctx context.Context, dir, defaultBranch string) error {
	if err := base.CheckGitDirectory(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o777); err != nil {
		return errInternal(err)
	}
	if _, err := g.runOK(ctx, "", "init", "--bare", "--quiet", "--initial-branch="+defaultBranch, base.GitPath(dir)); err != nil {
		return err
	}
	if err := g.configure(ctx, dir); err != nil {
		return err
	}
	// Repository-provided hooks never run: the hooks path points at
	// Branvil's directory, so the sample hooks are dead weight.
	_ = os.RemoveAll(filepath.Join(dir, "hooks"))
	return nil
}

// configure (re)applies the configuration every managed repository carries.
func (g *Git) configure(ctx context.Context, dir string) error {
	if err := base.CheckGitDirectory(dir); err != nil {
		return err
	}
	// A stalled upstream host ends a fetch or push even when nothing times
	// it out any more.
	stalled := strconv.FormatInt(int64(g.timeout/time.Second), 10)
	for _, kv := range [][2]string{
		{"core.hooksPath", base.GitPath(g.layout.Hooks())},
		{"http.lowSpeedLimit", "1"},
		{"http.lowSpeedTime", stalled},
		{"core.logAllRefUpdates", "always"},
		{"http.receivepack", "true"},
		{"http.uploadpack", "true"},
		{"receive.fsckObjects", "true"},
		{"receive.denyDeleteCurrent", "true"},
		{"transfer.hideRefs", "refs/branvil"},
		{"uploadpack.allowAnySHA1InWant", "false"},
	} {
		if _, err := g.runOK(ctx, dir, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

func (g *Git) setHead(ctx context.Context, dir, branch string) error {
	_, err := g.runOK(ctx, dir, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	return err
}

// lines is text's lines (text has no trailing newline).
func lines(text string) []string {
	out := strings.Split(text, "\n")
	for i, line := range out {
		out[i] = strings.TrimSuffix(line, "\r")
	}
	return out
}

// allRefs is every ref of the repository (including hidden ones) with its
// object.
func (g *Git) allRefs(ctx context.Context, dir string) (map[string]string, error) {
	return g.listRefs(ctx, dir, false)
}

// Git can skip a broken ref with a warning and still exit successfully.
// A backup must never take that partial listing as its manifest.
func (g *Git) listRefs(ctx context.Context, dir string, snapshot bool) (map[string]string, error) {
	out, err := g.run(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, err
	}
	if !out.ok() || snapshot && out.Stderr != "" {
		return nil, errInternal(gitDiagnostic(out.Stderr))
	}
	if snapshot && (out.Truncated || !utf8.Valid(out.Stdout)) {
		return nil, errInternal("incomplete or invalid Git ref listing")
	}
	refs := map[string]string{}
	for _, line := range lines(strings.TrimSpace(out.text())) {
		if sha, name, ok := strings.Cut(line, " "); ok {
			refs[name] = sha
		}
	}
	return refs, nil
}

// branchTips is branch name → tip of every branch.
func (g *Git) branchTips(ctx context.Context, dir string) (map[string]string, error) {
	refs, err := g.allRefs(ctx, dir)
	if err != nil {
		return nil, err
	}
	return branchTipsOf(refs), nil
}

func branchTipsOf(refs map[string]string) map[string]string {
	tips := map[string]string{}
	for name, sha := range refs {
		if branch, ok := strings.CutPrefix(name, "refs/heads/"); ok {
			tips[branch] = sha
		}
	}
	return tips
}

func (g *Git) commitExists(ctx context.Context, dir, sha string) (bool, error) {
	out, err := g.run(ctx, dir, "cat-file", "-e", sha+"^{commit}")
	if err != nil {
		return false, err
	}
	return out.ok(), nil
}

// CommitInfo is a commit's metadata, including its author email for
// internal identity resolution.
type CommitInfo struct {
	SHA         string
	Author      string
	AuthorEmail string
	AuthoredAt  string
	Parents     []string
	Message     string
}

// commitInfo is the metadata of a commit, nil when there is none.
func (g *Git) commitInfo(ctx context.Context, dir, sha string) (*CommitInfo, error) {
	out, err := g.run(ctx, dir, "show", "-s", "--no-color",
		"--format=%H%x00%an%x00%ae%x00%aI%x00%P%x00%B", sha+"^{commit}", "--")
	if err != nil || !out.ok() {
		return nil, err
	}
	parts := strings.SplitN(out.text(), "\x00", 6)
	next := func() string {
		if len(parts) == 0 {
			return ""
		}
		part := parts[0]
		parts = parts[1:]
		return part
	}
	return &CommitInfo{
		SHA:         next(),
		Author:      next(),
		AuthorEmail: next(),
		AuthoredAt:  next(),
		Parents:     strings.Fields(next()),
		Message:     strings.TrimRightFunc(next(), unicode.IsSpace),
	}, nil
}

// CommitSummary is a commit of a pull request.
type CommitSummary struct {
	SHA         string `json:"sha"`
	Author      string `json:"author"`
	authorEmail string
	// AuthorMember is the member the author email belongs to, if any.
	AuthorMember *string `json:"author_member"`
	CommittedAt  string  `json:"committed_at"`
	Subject      string  `json:"subject"`
}

// commits are the commits of rangeSpec (base..head), oldest first. The
// committer date is in the stored UTC form, so it sorts with the service's
// own times.
func (g *Git) commits(ctx context.Context, dir, rangeSpec string) ([]CommitSummary, error) {
	text, err := g.runOK(ctx, dir, "log", "--reverse", "--no-color",
		"--format=%H%x00%an%x00%ae%x00%cI%x00%s", rangeSpec, "--")
	if err != nil {
		return nil, err
	}
	var out []CommitSummary
	for _, line := range lines(text) {
		parts := strings.SplitN(line, "\x00", 5)
		if len(parts) != 5 {
			continue
		}
		at, err := parseTime(parts[3])
		if err != nil {
			continue
		}
		out = append(out, CommitSummary{SHA: parts[0], Author: parts[1], authorEmail: parts[2], CommittedAt: at, Subject: parts[4]})
	}
	return out, nil
}

// changedPaths are the paths changed in rangeSpec (base...head diffs from
// their merge base).
func (g *Git) changedPaths(ctx context.Context, dir, rangeSpec string) ([]string, error) {
	out, err := g.run(ctx, dir, "diff", "--no-color", "--no-ext-diff", "-M", "--name-only", "-z", rangeSpec, "--")
	if err != nil {
		return nil, err
	}
	if !out.ok() {
		return nil, errInternal(fmt.Sprintf("git diff: %s", strings.TrimSpace(out.Stderr)))
	}
	var paths []string
	for _, part := range bytes.Split(out.Stdout, []byte{0}) {
		if len(part) > 0 {
			paths = append(paths, base.UTF8Lossy(part))
		}
	}
	return paths, nil
}

// FileChange is one file of a diff.
type FileChange struct {
	Path          string  `json:"path"`
	PreviousPath  *string `json:"previous_path"`
	Status        string  `json:"status"`
	Additions     uint64  `json:"additions"`
	Deletions     uint64  `json:"deletions"`
	Patch         *string `json:"patch"`
	PatchComplete bool    `json:"patch_complete"`
	Binary        bool    `json:"-"`
}

// diffFiles is the per-file diff of rangeSpec (base...head diffs from the
// merge base), each patch cut at patchLimit bytes.
func (g *Git) diffFiles(ctx context.Context, dir, rangeSpec string, patchLimit int) ([]FileChange, error) {
	common := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "-M"}
	var outs [3]*Output
	for i, extra := range [][]string{{"--name-status", "-z"}, {"--numstat", "-z"}, nil} {
		out, err := g.run(ctx, dir, slices.Concat(common, extra, []string{rangeSpec, "--"})...)
		if err != nil {
			return nil, err
		}
		outs[i] = out
	}
	for _, out := range outs {
		if !out.ok() {
			return nil, errInternal(fmt.Sprintf("git diff: %s", strings.TrimSpace(out.Stderr)))
		}
	}
	patch := outs[2]
	files := parseNameStatus(outs[0].Stdout)
	stats := parseNumstat(outs[1].Stdout)
	chunks := splitPatch(patch.Stdout)
	for i := range files {
		file := &files[i]
		if i < len(stats) {
			if stats[i].binary {
				file.Binary = true
			} else {
				file.Additions, file.Deletions = stats[i].added, stats[i].deleted
			}
		}
		if file.Binary {
			continue
		}
		if i >= len(chunks) {
			empty := ""
			file.Patch, file.PatchComplete = &empty, !patch.Truncated
			continue
		}
		text := hunksOf(chunks[i])
		if len(text) > patchLimit {
			cut := patchLimit
			for cut > 0 && !utf8.RuneStart(text[cut]) {
				cut--
			}
			text, file.PatchComplete = text[:cut], false
		}
		file.Patch = &text
	}
	return files, nil
}

func parseNameStatus(raw []byte) []FileChange {
	var fields []string
	for _, field := range bytes.Split(raw, []byte{0}) {
		fields = append(fields, base.UTF8Lossy(field))
	}
	field := func(i int) string {
		if i < len(fields) {
			return fields[i]
		}
		return ""
	}
	var out []FileChange
	for i := 0; i < len(fields); {
		code := fields[i]
		if code == "" {
			i++
			continue
		}
		change := FileChange{Status: "modified", Path: field(i + 1), PatchComplete: true}
		step := 2
		switch code[0] {
		case 'R', 'C':
			change.Path, step = field(i+2), 3
			if code[0] == 'R' {
				change.Status = "renamed"
				if i+1 < len(fields) {
					previous := fields[i+1]
					change.PreviousPath = &previous
				}
			} else {
				change.Status = "added"
			}
		case 'A':
			change.Status = "added"
		case 'D':
			change.Status = "removed"
		}
		out = append(out, change)
		i += step
	}
	return out
}

// numstat is one file's line counts, or that it is binary.
type numstat struct {
	added, deleted uint64
	binary         bool
}

func parseNumstat(raw []byte) []numstat {
	fields := bytes.Split(raw, []byte{0})
	var out []numstat
	for i := 0; i < len(fields); {
		field := base.UTF8Lossy(fields[i])
		if field == "" {
			i++
			continue
		}
		parts := strings.SplitN(field, "\t", 3)
		// Missing fields: "-" counts (binary) and an empty path.
		parts = append(parts, []string{"-", "-", ""}[len(parts):]...)
		// A rename has an empty path here followed by the old and new paths.
		if parts[2] == "" {
			i += 3
		} else {
			i++
		}
		added, errA := strconv.ParseUint(parts[0], 10, 64)
		deleted, errD := strconv.ParseUint(parts[1], 10, 64)
		if errA != nil || errD != nil {
			out = append(out, numstat{binary: true})
		} else {
			out = append(out, numstat{added: added, deleted: deleted})
		}
	}
	return out
}

func splitPatch(raw []byte) []string {
	var chunks []string
	for _, line := range strings.SplitAfter(base.UTF8Lossy(raw), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			chunks = append(chunks, "")
		}
		if len(chunks) > 0 {
			chunks[len(chunks)-1] += line
		}
	}
	return chunks
}

// hunksOf is the part of a file's diff from its first @@ line.
func hunksOf(chunk string) string {
	offset := 0
	for _, line := range strings.SplitAfter(chunk, "\n") {
		if strings.HasPrefix(line, "@@") {
			return chunk[offset:]
		}
		offset += len(line)
	}
	return ""
}

// validBranch is a conservative branch-name validation (a subset of
// git check-ref-format).
func validBranch(name string) bool {
	if name == "" || len(name) > 255 || name == "@" ||
		strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") ||
		strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, c := range name {
		if unicode.IsControl(c) || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	return true
}

func (g *Git) extraFiles() []*os.File {
	if g.lock == nil || runtime.GOOS == "windows" {
		return nil
	}
	return []*os.File{g.lock}
}

// A receive hook can itself call Git through the server. Do not block
// nested commands or remove a lock while another command can own it.
type gitActivity struct {
	count       int
	interrupted bool
}

func (g *Git) start(cmd *base.Cmd, dir string) (func(bool), error) {
	track := runtime.GOOS == "windows" && dir != ""
	if track {
		g.mu.Lock()
		if g.active == nil {
			g.active = make(map[string]*gitActivity)
		}
		if g.active[dir] == nil {
			g.active[dir] = new(gitActivity)
		}
		g.active[dir].count++
		g.mu.Unlock()
	}
	cleanup, err := base.StartTree(cmd)
	finish := func(interrupted bool) {
		if cleanup != nil {
			cleanup()
		}
		if !track {
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		a := g.active[dir]
		a.interrupted = a.interrupted || interrupted
		a.count--
		if a.count == 0 {
			delete(g.active, dir)
			if a.interrupted {
				if err := removeStaleLocks(dir); err != nil {
					slog.Error("cleaning interrupted Git locks", "error", err)
				}
			}
		}
	}
	if err != nil {
		finish(false)
		return nil, err
	}
	return finish, nil
}

func removeStaleLocks(dir string) error {
	for _, sub := range []string{"", "refs", "logs", "objects/info", "objects/info/commit-graphs", "objects/pack"} {
		root := filepath.Join(dir, sub)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.IsDir() && path != root && sub != "refs" && sub != "logs" {
				return filepath.SkipDir
			}
			if entry.Type().IsRegular() && strings.HasSuffix(path, ".lock") {
				if err := os.Remove(path); err != nil {
					return err
				}
				slog.Warn("removed stale Git lock", "path", path)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// mergeBase returns an empty SHA only for unrelated histories.
func (g *Git) mergeBase(ctx context.Context, dir, base, head string) (string, error) {
	out, err := g.run(ctx, dir, "merge-base", base, head)
	if err != nil {
		return "", err
	}
	switch out.Status {
	case 0:
		return strings.TrimSpace(out.text()), nil
	case 1:
		return "", nil
	default:
		return "", errInternal(fmt.Sprintf("finding the merge base of %s and %s: %s", head, base, strings.TrimSpace(out.Stderr)))
	}
}
