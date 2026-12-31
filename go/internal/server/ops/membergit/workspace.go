package membergit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/vm"
)

const runnerCheckouts = "runner-checkouts"

// RunnerCheckoutKey names the records of the checkouts a runner's slot
// holds.
func RunnerCheckoutKey(runner, slot string) string { return Digest(runner, slot) }

// Commit is the receipt of a commit.
type Commit struct {
	RepoPath   string  `json:"repo_path"`
	Branch     string  `json:"branch"`
	CommitSHA  *string `json:"commit_sha"`
	HasChanges bool    `json:"has_changes"`
	Status     string  `json:"status"`
}

// Workspace is what the host decides of one member invocation's Git: the
// requester chooses neither its work nor its guest.
type Workspace struct {
	// Program is the host's Git; HostRoot its private root for the member.
	Program, HostRoot string
	// Area is the workspace's managed directory, which HostRoot is in.
	Area base.Area
	// Clones is the member's clone disk, which the command's microVM
	// mounts; Cwd is where relative paths start. Both are host paths; a
	// clone is named to and by the requester at its path in the microVM.
	Clones, Cwd string
	// Work is the kind and identity of the work the command runs for.
	Work       *[2]string
	Claim      func(repo, branch string) ([2]string, error)
	BeforePush func(repo, branch string) error
	// Processes run in the command's microVM.
	Processes *environment.GuestProcesses
	// Code and Tickets are the code host and the ticket service.
	Code, Tickets func() (*branvil.Agent, error)
	// Guard refuses a write once newer input has arrived.
	Guard       func() error
	Name, Email string
	Language    string
	Deadline    time.Time
	RenderError func(error) string
}

// Resolve is the path in the microVM a caller's path names.
func (w *Workspace) Resolve(p string) (string, error) {
	if !path.IsAbs(p) {
		cwd, err := environment.GuestPath(w.Cwd)
		if err != nil {
			return "", failure("path")
		}
		p = cwd + "/" + p
	}
	if strings.IndexByte(p, 0) >= 0 || slices.Contains(strings.Split(p, "/"), "..") {
		return "", failure("path")
	}
	return path.Clean(p), nil
}

func (w *Workspace) code() (*branvil.Agent, error) { return w.Code() }

// run runs argv in the microVM, in its directory cwd.
func (w *Workspace) run(ctx context.Context, cwd string, argv []string, env map[string]string, input []byte, limit int) (Output, error) {
	if w.Processes == nil {
		return Output{}, failure("work")
	}
	out, err := w.Processes.ExecuteUntil(ctx, vm.GuestProcess{Argv: argv, Cwd: cwd, Env: env, Stdin: input, Limit: limit}, w.Deadline)
	if err != nil {
		reason := err.Error()
		if failed, ok := errors.AsType[*vm.Failure](err); ok {
			reason = failed.Text(w.Language)
		}
		return Output{}, capability.Refusal("capabilities.member_git.git_failed_reason", "reason", reason)
	}
	return Output{Code: out.Code, Stdout: out.Stdout, Stderr: out.Stderr}, nil
}

func (w *Workspace) gitRun(ctx context.Context, cwd string, input []byte, limit int, args ...string) (Output, error) {
	return w.run(ctx, cwd, append([]string{"git"}, args...), map[string]string{"GIT_TERMINAL_PROMPT": "0"}, input, limit)
}

func (w *Workspace) git(ctx context.Context, cwd string, input []byte, args ...string) (Output, error) {
	out, err := w.gitRun(ctx, cwd, input, maxOutput, args...)
	if err != nil {
		return out, err
	}
	return out.checked()
}

func (w *Workspace) existingCommits(ctx context.Context, cwd string, names []string) (map[string]bool, error) {
	return existingCommits(names, func(input []byte) (Output, error) { return w.git(ctx, cwd, input, checkCommits...) })
}

// location is the runner and slot the microVM's clones belong to.
func (w *Workspace) location() (string, string, bool) {
	if w.Processes == nil {
		return "", "", false
	}
	return w.Processes.Location()
}

func (w *Workspace) checkoutRecords() string {
	if runner, slot, ok := w.location(); ok {
		return filepath.Join(w.HostRoot, runnerCheckouts, RunnerCheckoutKey(runner, slot))
	}
	return filepath.Join(w.HostRoot, "checkouts")
}

func (w *Workspace) recordPath(slot string) string {
	return filepath.Join(w.checkoutRecords(), slot+".json")
}

func (w *Workspace) save(slot string, record checkout) error {
	record.SchemaVersion = base.LocalRecordSchemaVersion
	data, err := json.Marshal(record)
	if err == nil {
		err = w.Area.Write(w.recordPath(slot), data)
	}
	if err != nil {
		return failure("git_failed")
	}
	return nil
}

func (w *Workspace) readCheckout(path string, data []byte) (checkout, error) {
	record, err := readCheckout(data)
	if err != nil {
		return record, capability.Refusal(base.RecordDecodeKey, "source", path, "reason", base.DecodeReason(w.Language, err))
	}
	return record, nil
}

func (w *Workspace) records() (map[string]checkout, error) {
	root := w.checkoutRecords()
	if err := w.Area.MkdirAll(root, 0o700); err != nil {
		return nil, failure("git_failed")
	}
	entries, err := w.Area.ReadDir(root)
	if err != nil {
		return nil, failure("git_failed")
	}
	records := map[string]checkout{}
	for _, entry := range entries {
		slot, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		if err := object(slot[:min(len(slot), 40)]); err != nil {
			return nil, err
		}
		path := filepath.Join(root, entry.Name())
		data, err := w.Area.Read(path)
		if err != nil {
			return nil, failure("git_failed")
		}
		if records[slot], err = w.readCheckout(path, data); err != nil {
			return nil, err
		}
	}
	return records, nil
}

func (w *Workspace) origin(ctx context.Context, root, repository string) (*Origin, error) {
	code, err := w.code()
	if err != nil {
		return nil, err
	}
	url, err := code.CloneURL(repository)
	if err != nil {
		return nil, err
	}
	return OpenOrigin(ctx, w.Program, root, repository, url, w.Deadline)
}

func (w *Workspace) credential(ctx context.Context) (*base.GitCredential, error) {
	code, err := w.code()
	if err != nil {
		return nil, err
	}
	credential, err := code.GitCredential(ctx)
	return &credential, err
}

func (w *Workspace) owner() (string, error) {
	if w.Work == nil {
		return "", failure("work")
	}
	return Digest(w.Work[0], w.Work[1]), nil
}

// target is the work's ticket or pull request, as the kind the service
// knows it by: a conversation keeps its identity whatever the kind.
func (w *Workspace) target(ctx context.Context) *[2]string {
	if w.Work == nil || w.Work[0] != "ticket" && w.Work[0] != "pull_request" {
		return nil
	}
	kind := w.Work[0]
	if known, _, err := w.state(ctx, kind, w.Work[1]); err == nil {
		kind = known
	}
	return &[2]string{kind, w.Work[1]}
}

func (w *Workspace) state(ctx context.Context, kind, url string) (string, bool, error) {
	open, err := w.readState(ctx, kind, url)
	if err == nil {
		return kind, open, nil
	}
	other := map[string]string{"ticket": "pull_request", "pull_request": "ticket"}[kind]
	open, err = w.readState(ctx, other, url)
	return other, open, err
}

func (w *Workspace) readState(ctx context.Context, kind, url string) (bool, error) {
	if kind == "ticket" {
		tickets, err := w.Tickets()
		if err != nil {
			return false, err
		}
		t, err := tickets.TicketView(ctx, url)
		return err == nil && t.State == "open", err
	}
	code, err := w.code()
	if err != nil {
		return false, err
	}
	p, err := code.PullView(ctx, url)
	return err == nil && p.State == "open" && !p.Merged, err
}

// active is whether the record's work is still open; an unknown state
// keeps the checkout without blocking other work.
func (w *Workspace) active(ctx context.Context, record checkout) bool {
	if record.Target == nil {
		return false
	}
	_, open, err := w.state(ctx, record.Target[0], record.Target[1])
	return err != nil || open
}

// assignment is the record of the clone at p, which must be the member's
// own; nil for a clone no prepare registered.
func (w *Workspace) assignment(ctx context.Context, p string) (*checkout, error) {
	clones, err := environment.GuestPath(w.Clones)
	// Only the spelling is checked: a clone's .git may point elsewhere.
	if err != nil || !strings.HasPrefix(p, clones+"/") {
		return nil, failure("path")
	}
	common, err := w.git(ctx, p, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	place := path.Dir(common.Text())
	if path.Base(common.Text()) != ".git" || path.Dir(place) != clones {
		return nil, nil
	}
	recordPath := w.recordPath(path.Base(place))
	data, found, err := w.Area.ReadIfPresent(recordPath)
	if err != nil {
		return nil, failure("git_failed")
	}
	if !found {
		return nil, nil
	}
	record, err := w.readCheckout(recordPath, data)
	if err != nil {
		return nil, err
	}
	if w.Claim != nil {
		current, err := w.git(ctx, p, nil, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return nil, err
		}
		work, err := w.Claim(record.Repository, current.Text())
		if err != nil {
			return nil, err
		}
		if current.Text() != record.Branch {
			original, err := w.Claim(record.Repository, record.Branch)
			if err != nil {
				return nil, err
			}
			work = original
		}
		w.Work = &work
	}
	owner, err := w.owner()
	if err != nil {
		return nil, err
	}
	if record.Discarded || record.Owner != owner {
		return nil, failure("assignment")
	}
	return &record, nil
}

// known are the commits the clone's refs name; none for a shallow clone,
// which may lack their ancestors.
func (w *Workspace) known(ctx context.Context, p string) ([]string, error) {
	shallow, err := w.git(ctx, p, nil, "rev-parse", "--is-shallow-repository")
	if err != nil || shallow.Text() == "true" {
		return nil, err
	}
	listed, err := w.git(ctx, p, nil, "for-each-ref", "--format=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	return commitsOf(listed.Text()), nil
}

func commitsOf(listing string) []string {
	commits := []string{}
	for line := range strings.Lines(listing) {
		if sha, ok := strings.CutSuffix(strings.TrimSuffix(line, "\n"), " commit"); ok {
			commits = append(commits, sha)
		}
	}
	return commits
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// unbundle receives a bundle in the guest's clone; it exits 3 when the
// clone lacks the bundle's prerequisites.
const unbundle = `f=$(mktemp) || exit 1; cat >"$f" || exit 1; git bundle verify "$f" >/dev/null 2>&1 || { rm -f "$f"; exit 3; }; git bundle unbundle "$f" >/dev/null; s=$?; rm -f "$f"; exit $s`

// send gives the clone the objects of refs it lacks, as a bundle of what
// it does not already know, or of the whole history once that fails.
func (w *Workspace) send(ctx context.Context, origin *Origin, p string, refs map[string]string) error {
	present, err := w.existingCommits(ctx, p, slices.Collect(maps.Values(refs)))
	if err != nil {
		return err
	}
	var wanted []string
	for _, name := range sortedKeys(refs) {
		if !present[refs[name]] {
			wanted = append(wanted, name)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	known, err := w.known(ctx, p)
	if err != nil {
		return err
	}
	held, err := origin.existingCommits(ctx, known)
	if err != nil {
		return err
	}
	for attempt, known := range [][]string{sortedKeys(held), nil} {
		header, tips := runner.BundleInput(refs, wanted, known)
		bundle, err := origin.bundle(ctx, header, tips)
		if err != nil {
			return err
		}
		result, err := w.run(ctx, p, []string{"sh", "-c", unbundle}, map[string]string{}, bundle, maxOutput)
		if err != nil {
			return err
		}
		if result.Code == 0 {
			return nil
		}
		if result.Code != 3 || attempt == 1 {
			break
		}
	}
	return failure("bundle")
}

// unfinished exits non-zero while the clone has an operation in progress
// or a lock held.
const unfinished = `paths=$(git rev-parse --git-path MERGE_HEAD --git-path CHERRY_PICK_HEAD \
    --git-path REVERT_HEAD --git-path MERGE_AUTOSTASH --git-path rebase-merge \
    --git-path rebase-apply --git-path sequencer --git-path BISECT_LOG \
    --git-path index.lock --git-path HEAD.lock --git-path packed-refs.lock \
    --git-path config.lock --git-path shallow.lock) || exit 2
while IFS= read -r path; do
    [ ! -e "$path" ] || exit 1
done <<EOF
$paths
EOF`

// reusable is whether the clone at p holds nothing but published history:
// clean, on a branch, without a hidden index entry, an operation, another
// worktree, a stash or an unpublished commit.
func (w *Workspace) reusable(ctx context.Context, origin *Origin, p string, public map[string]string) (bool, error) {
	status, err := w.git(ctx, p, nil, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil || len(status.Stdout) > 0 {
		return false, err
	}
	if head, err := w.gitRun(ctx, p, nil, maxOutput, "symbolic-ref", "-q", "HEAD"); err != nil || head.Code != 0 {
		return false, err
	}
	files, err := w.git(ctx, p, nil, "ls-files", "-v", "-z")
	if err != nil {
		return false, err
	}
	for _, file := range strings.Split(string(files.Stdout), "\x00") {
		if file != "" && file[0] != 'H' {
			return false, nil
		}
	}
	if result, err := w.run(ctx, p, []string{"sh", "-c", unfinished}, map[string]string{}, nil, maxOutput); err != nil || result.Code != 0 {
		return false, err
	}
	worktrees, err := w.git(ctx, p, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	count := 0
	for _, field := range strings.Split(string(worktrees.Stdout), "\x00") {
		if strings.HasPrefix(field, "worktree ") {
			count++
		}
	}
	if count != 1 {
		return false, nil
	}
	listed, err := w.git(ctx, p, nil, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return false, err
	}
	refs := listed.Text()
	revisions := []string{"HEAD"}
	for line := range strings.Lines(refs) {
		name, sha, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok {
			return false, failure("bundle")
		}
		if name == "refs/stash" {
			return false, nil
		}
		if !strings.HasPrefix(name, "refs/remotes/") {
			if err := object(sha); err != nil {
				return false, err
			}
			revisions = append(revisions, sha)
		}
	}
	if err := w.send(ctx, origin, p, public); err != nil {
		return false, err
	}
	for _, sha := range public {
		revisions = append(revisions, "^"+sha)
	}
	unpublished, err := w.git(ctx, p, lines(revisions), "rev-list", "--objects", "--max-count=1", "--stdin")
	return err == nil && len(unpublished.Stdout) == 0, err
}

// Prepare checks out requested of repository, started from base or the
// default branch, in a clone of the member's work: the one it had, an idle
// clean one, or a new one. The caller resolves a ticket or pull request to
// its canonical repository and branch before.
func (w *Workspace) Prepare(ctx context.Context, repository, requested string, startFrom *string) (map[string]any, error) {
	owner, err := w.owner()
	if err != nil {
		return nil, err
	}
	if err := repositoryPath(repository); err != nil {
		return nil, err
	}
	lock, err := hold(filepath.Join(w.HostRoot, "git.lock"), w.Deadline)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	origin, err := w.origin(ctx, w.HostRoot, repository)
	if err != nil {
		return nil, err
	}
	if err := origin.branch(ctx, requested); err != nil {
		return nil, err
	}
	code, err := w.code()
	if err != nil {
		return nil, err
	}
	defaultBranch, err := code.DefaultBranch(ctx, repository)
	if err != nil {
		return nil, err
	}
	start := defaultBranch
	if startFrom != nil {
		start = *startFrom
	}
	if err := origin.branch(ctx, start); err != nil {
		return nil, err
	}
	credential, err := w.credential(ctx)
	if err != nil {
		return nil, err
	}
	if err := origin.Fetch(ctx, credential); err != nil {
		return nil, err
	}
	refs, err := origin.Refs(ctx, "refs/remotes/origin/", "refs/tags/")
	if err != nil {
		return nil, err
	}
	public, err := origin.Refs(ctx, "refs/remotes/origin/", "refs/tags/", published)
	if err != nil {
		return nil, err
	}
	records, err := w.records()
	if err != nil {
		return nil, err
	}
	clones, err := environment.GuestPath(w.Clones)
	if err != nil {
		return nil, failure("path")
	}
	target := w.target(ctx)
	owned := ""
	var idle []string
	for _, slot := range sortedKeys(records) {
		record := records[slot]
		if record.Repository != repository || record.Discarded {
			continue
		}
		if record.Owner == owner && (record.Branch == requested || record.Target != nil && target != nil && record.Target[1] == target[1]) {
			owned = slot
		}
		if !w.active(ctx, record) {
			if ok, _ := w.reusable(ctx, origin, path.Join(clones, slot), public); ok {
				idle = append(idle, slot)
			}
		}
	}
	slot := owned
	if slot == "" && len(idle) > 0 {
		slot = idle[0]
	}
	for n := 0; slot == ""; n++ {
		candidate := Digest(repository, n)
		if runner, place, ok := w.location(); ok {
			candidate = Digest(repository, n, []any{runner, place})
		}
		if _, taken := records[candidate]; !taken {
			slot = candidate
		}
	}
	p := path.Join(clones, slot)
	head, err := w.gitRun(ctx, p, nil, maxOutput, "rev-parse", "-q", "--verify", "HEAD")
	initialized := err == nil && head.Code == 0
	reset := !initialized || slices.Contains(idle, slot)
	record := checkout{Repository: repository, Owner: owner, Target: target, Branch: requested}
	if !initialized {
		if err := w.save(slot, record); err != nil {
			return nil, err
		}
		if _, err := w.git(ctx, clones, nil, "init", "-q", "--", slot); err != nil {
			return nil, err
		}
	}
	if reset {
		for _, kv := range [][2]string{
			{"remote.origin.url", origin.url}, {"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
			{"user.name", w.Name}, {"user.email", w.Email},
		} {
			if _, err := w.git(ctx, p, nil, "config", "--replace-all", kv[0], kv[1]); err != nil {
				return nil, err
			}
		}
	}
	if err := w.send(ctx, origin, p, refs); err != nil {
		return nil, err
	}
	listed, err := w.git(ctx, p, nil, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/", "refs/tags/")
	if err != nil {
		return nil, err
	}
	existing := map[string]bool{}
	for line := range strings.Lines(listed.Text()) {
		existing[strings.TrimSuffix(line, "\n")] = true
	}
	// Release stale names first, so Git can lock replacements that alias
	// them by case on the file system or use their paths as directories.
	var deletes, updates strings.Builder
	for _, name := range sortedKeys(existing) {
		if _, kept := refs[name]; strings.HasPrefix(name, "refs/remotes/origin/") && !kept {
			deletes.WriteString("delete " + name + "\n")
		}
	}
	if deletes.Len() > 0 {
		if _, err := w.git(ctx, p, []byte(deletes.String()), "update-ref", "--no-deref", "--stdin"); err != nil {
			return nil, err
		}
	}
	for _, name := range sortedKeys(refs) {
		if !strings.HasPrefix(name, "refs/tags/") || !existing[name] {
			updates.WriteString("update " + name + " " + refs[name] + "\n")
		}
	}
	if _, err := w.git(ctx, p, []byte(updates.String()), "update-ref", "--no-deref", "--stdin"); err != nil {
		return nil, err
	}
	if reset {
		from := "refs/remotes/origin/" + requested
		if _, ok := refs[from]; !ok {
			from = "refs/remotes/origin/" + start
		}
		if _, err := w.git(ctx, p, nil, "checkout", "-q", "--track=direct", "-B", requested, from, "--"); err != nil {
			return nil, err
		}
	}
	if err := w.save(slot, record); err != nil {
		return nil, err
	}
	warm := ""
	if !slices.Contains(idle, slot) && len(idle) > 0 {
		warm = idle[0]
	}
	for _, other := range idle {
		if other != slot && other != warm {
			retired := records[other]
			retired.Discarded = true
			records[other] = retired
			if err := w.save(other, retired); err != nil {
				return nil, err
			}
		}
	}
	for _, other := range sortedKeys(records) {
		retired := records[other]
		if !retired.Discarded || retired.Removed || retired.Repository != repository {
			continue
		}
		// A discarded slot stays reserved even once deleted. A retried
		// removal never reads Git metadata a failed one left in part.
		removed, err := w.run(ctx, clones, []string{"rm", "-rf", "--", other}, map[string]string{}, nil, maxOutput)
		if err == nil && removed.Code == 0 {
			retired.Removed = true
			if err := w.save(other, retired); err != nil {
				return nil, err
			}
		}
	}
	branch, err := w.gitRun(ctx, p, nil, maxOutput, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	return map[string]any{"repository": repository, "repo_path": p, "branch": branch.Text(), "default_branch": defaultBranch, "base": start}, nil
}

// Commit commits what is staged in the member's clone at p.
func (w *Workspace) Commit(ctx context.Context, p, message string) (Commit, error) {
	lock, err := hold(filepath.Join(w.HostRoot, "git.lock"), w.Deadline)
	if err != nil {
		return Commit{}, err
	}
	defer lock.Release()
	record, err := w.assignment(ctx, p)
	if err != nil {
		return Commit{}, err
	}
	if record == nil && (w.Claim != nil || w.BeforePush != nil) {
		return Commit{}, failure("assignment")
	}
	return w.commit(ctx, p, message, record)
}

func (w *Workspace) commit(ctx context.Context, p, message string, record *checkout) (Commit, error) {
	env := map[string]string{"GIT_AUTHOR_NAME": w.Name, "GIT_AUTHOR_EMAIL": w.Email, "GIT_COMMITTER_NAME": w.Name, "GIT_COMMITTER_EMAIL": w.Email}
	git := func(input []byte, args ...string) (Output, error) {
		return w.run(ctx, p, append([]string{"git"}, args...), env, input, maxOutput)
	}
	head, err := git(nil, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return Commit{}, err
	}
	branch, ok := strings.CutPrefix(head.Text(), "refs/heads/")
	if head.Code != 0 || !ok {
		return Commit{}, failure("detached")
	}
	if checked, err := git(nil, "check-ref-format", "--branch", branch); err != nil || checked.Code != 0 {
		return Commit{}, errors.Join(err, branchError("capabilities.member_git.invalid_branch", branch))
	}
	if w.BeforePush != nil {
		if err := w.BeforePush(record.Repository, branch); err != nil {
			return Commit{}, err
		}
	}
	staged, err := git(nil, "diff", "--cached", "--quiet", "--exit-code")
	if err != nil {
		return Commit{}, err
	}
	if staged.Code != 0 && staged.Code != 1 {
		return Commit{}, failure("git_failed")
	}
	merge, err := git(nil, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	if err != nil {
		return Commit{}, err
	}
	receipt := Commit{RepoPath: p, Branch: branch, Status: "nothing_staged"}
	if staged.Code == 1 || merge.Code == 0 {
		// The grammar requires content, and blank content is refused before.
		made, err := git([]byte(strings.TrimSpace(message)+"\n"), "-c", "user.name="+w.Name, "-c", "user.email="+w.Email, "commit", "--no-gpg-sign", "--file=-")
		if err == nil {
			_, err = made.checked()
		}
		if err != nil {
			return Commit{}, err
		}
		resolved, err := git(nil, "rev-parse", "--verify", "HEAD")
		if err == nil {
			resolved, err = resolved.checked()
		}
		if err != nil {
			return Commit{}, err
		}
		sha := resolved.Text()
		if err := object(sha); err != nil {
			return Commit{}, err
		}
		receipt.CommitSHA, receipt.HasChanges, receipt.Status = &sha, true, "committed"
	}
	return receipt, nil
}

func (w *Workspace) receipt(ctx context.Context, origin *Origin, repository, branch, head string, repoPath any, beforePush func()) (map[string]any, error) {
	code, err := w.code()
	if err != nil {
		return nil, err
	}
	listed, err := origin.log(ctx, branch)
	if err != nil {
		return nil, err
	}
	commits := []any{}
	for _, c := range listed {
		commits = append(commits, map[string]any{"id": c[0], "message": c[1], "url": code.CommitURL(repository, c[0])})
	}
	beforePush()
	credential, err := w.credential(ctx)
	if err != nil {
		return nil, err
	}
	pushed, err := origin.push(ctx, branch, credential)
	if err != nil {
		return nil, err
	}
	if err := origin.remember(ctx, []string{head}); err != nil {
		return nil, err
	}
	status := "up_to_date"
	if pushed {
		status = "pushed"
	}
	result := map[string]any{"repo_path": repoPath, "branch": branch, "pushed": pushed, "status": status, "commits": commits, "pull_requests": []any{}}
	// The checks are reported as they stand, without waiting for them.
	urls, err := code.OpenPullRequests(ctx, repository, branch)
	var pulls []any
	for _, url := range urls {
		var report *branvil.Readiness
		if report, err = code.Readiness(ctx, url, false, branvil.MaxAgentLogTail); err != nil {
			break
		}
		pulls = append(pulls, map[string]any{"url": report.Target.URL, "required_checks": report.RequiredChecks()})
	}
	if err != nil {
		result["pull_requests_error"] = w.RenderError(err)
	} else if pulls != nil {
		result["pull_requests"] = pulls
	}
	return result, nil
}

// Push pushes the branch of the member's prepared clone at p, within the
// code host's write scope.
func (w *Workspace) Push(ctx context.Context, p string) (map[string]any, error) {
	lock, err := hold(filepath.Join(w.HostRoot, "git.lock"), w.Deadline)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	assignment, err := w.assignment(ctx, p)
	if err != nil {
		return nil, err
	}
	if assignment == nil {
		return nil, failure("unprepared")
	}
	code, err := w.code()
	if err != nil {
		return nil, err
	}
	// The scope is checked before any credential reaches Git.
	if err := code.CheckPush(assignment.Repository); err != nil {
		return nil, err
	}
	current, err := w.gitRun(ctx, p, nil, maxOutput, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	if current.Code != 0 {
		return nil, failure("detached")
	}
	branch := current.Text()
	if w.BeforePush != nil {
		if err := w.BeforePush(assignment.Repository, branch); err != nil {
			return nil, err
		}
	}
	origin, err := w.origin(ctx, w.HostRoot, assignment.Repository)
	if err != nil {
		return nil, err
	}
	if err := origin.branch(ctx, branch); err != nil {
		return nil, err
	}
	if err := w.Guard(); err != nil {
		return nil, err
	}
	credential, err := w.credential(ctx)
	if err != nil {
		return nil, err
	}
	if err := origin.Fetch(ctx, credential); err != nil {
		return nil, err
	}
	reference := "refs/heads/" + branch
	resolved, err := w.gitRun(ctx, p, nil, maxOutput, "rev-parse", "--verify", reference+"^{commit}")
	if err != nil {
		return nil, err
	}
	if resolved.Code != 0 {
		return nil, branchError("capabilities.member_git.branch_empty", branch)
	}
	head := resolved.Text()
	if err := object(head); err != nil {
		return nil, err
	}
	all, err := origin.Refs(ctx)
	if err != nil {
		return nil, err
	}
	held, err := w.existingCommits(ctx, p, slices.Collect(maps.Values(all)))
	if err != nil {
		return nil, err
	}
	revisions := []string{reference}
	for _, sha := range sortedKeys(held) {
		revisions = append(revisions, "^"+sha)
	}
	// The host already holds an exact head; then no bundle is needed.
	received, err := origin.receive(ctx, branch, head, nil, false)
	if err != nil {
		return nil, err
	}
	if !received {
		bundle, err := w.gitRun(ctx, p, lines(revisions), protocol.MaxMemberBundle, "bundle", "create", "-q", "-", "--stdin")
		if err == nil {
			bundle, err = bundle.checkedBundle()
		}
		if err != nil {
			return nil, err
		}
		if received, err = origin.receive(ctx, branch, head, bundle.Stdout, true); err != nil {
			return nil, err
		}
		if !received {
			return nil, failure("bundle")
		}
	}
	result, err := w.receipt(ctx, origin, assignment.Repository, branch, head, p, func() {})
	if err != nil {
		return nil, err
	}
	if result["pushed"] == true {
		if _, err := w.git(ctx, p, nil, "update-ref", "refs/remotes/origin/"+branch, head); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// Publish commits what is staged, then pushes the branch.
func (w *Workspace) Publish(ctx context.Context, p, message string) (map[string]any, error) {
	committed, err := w.Commit(ctx, p, message)
	if err != nil {
		return nil, err
	}
	pushed, err := w.Push(ctx, p)
	if err != nil {
		return nil, err
	}
	return PublishedReceipt(pushed, committed.CommitSHA, committed.HasChanges), nil
}

// PublishedReceipt is a push's receipt once the commit before it is known.
func PublishedReceipt(pushed map[string]any, sha *string, changed bool) map[string]any {
	pushed["commit_sha"], pushed["has_changes"], pushed["status"] = sha, changed, "up_to_date"
	if sha != nil || pushed["pushed"] == true {
		pushed["status"] = "published"
	}
	return pushed
}

// Exchange answers a phase of an interactive client's current-workspace
// Git: only history and identity cross, and the host never opens the
// repo_path a receipt names. beforePush runs once the push itself starts.
func (w *Workspace) Exchange(ctx context.Context, phase protocol.MemberPhase, data map[string]any, incoming []byte, beforePush func()) (map[string]any, []byte, error) {
	switch phase {
	case protocol.MemberIdentity:
		if w.Claim == nil && w.BeforePush == nil {
			return map[string]any{"user": w.Name, "email": w.Email}, nil, nil
		}
	case protocol.MemberRecord:
		if err := w.Guard(); err != nil {
			return nil, nil, err
		}
		receipt, err := recorded(data)
		return receipt, nil, err
	}
	remotes, ok := data["remotes"].([]any)
	if !ok || len(remotes) != 1 {
		return nil, nil, failure("path")
	}
	remote, _ := remotes[0].(string)
	code, err := w.code()
	if err != nil {
		return nil, nil, err
	}
	repository, ok := code.RepositoryFromRemote(remote)
	if !ok {
		return nil, nil, failure("path")
	}
	if phase == protocol.MemberPush || phase == protocol.MemberIdentity || phase == protocol.MemberKnown {
		branch, _ := data["branch"].(string)
		if w.Claim != nil {
			if _, err := w.Claim(repository, branch); err != nil {
				return nil, nil, err
			}
		} else if w.BeforePush != nil {
			if err := w.BeforePush(repository, branch); err != nil {
				return nil, nil, err
			}
		}
	}
	if phase == protocol.MemberIdentity {
		return map[string]any{"user": w.Name, "email": w.Email}, nil, nil
	}
	if err := code.CheckPush(repository); err != nil {
		return nil, nil, err
	}
	root := filepath.Join(w.HostRoot, "current")
	lock, err := hold(filepath.Join(root, "git.lock"), w.Deadline)
	if err != nil {
		return nil, nil, err
	}
	defer lock.Release()
	origin, err := w.origin(ctx, root, repository)
	if err != nil {
		return nil, nil, err
	}
	if phase != protocol.MemberTracking {
		credential, err := w.credential(ctx)
		if err != nil {
			return nil, nil, err
		}
		if err := origin.Fetch(ctx, credential); err != nil {
			return nil, nil, err
		}
	}
	switch phase {
	case protocol.MemberKnown:
		listed, err := origin.Git(ctx, nil, "for-each-ref", "--format=%(objectname) %(objecttype)")
		if err != nil {
			return nil, nil, err
		}
		known := commitsOf(listed.Text())
		slices.Sort(known)
		return map[string]any{"known": slices.Compact(known)}, nil, nil
	case protocol.MemberTracking:
		return origin.tracking(ctx, data)
	}
	if err := w.Guard(); err != nil {
		return nil, nil, err
	}
	branch, ok := data["branch"].(string)
	head, headOK := data["head"].(string)
	if !ok || !headOK {
		return nil, nil, failure("bundle")
	}
	if err := object(head); err != nil {
		return nil, nil, err
	}
	received, err := origin.receive(ctx, branch, head, incoming, len(incoming) > 0)
	if err != nil || !received {
		return map[string]any{"retry": true}, nil, err
	}
	result, err := w.receipt(ctx, origin, repository, branch, head, data["repo_path"], beforePush)
	if err != nil {
		return nil, nil, err
	}
	_, err = origin.Git(ctx, nil, "update-ref", "refs/remotes/origin/"+branch, head)
	return result, nil, err
}

// recorded is the receipt of a commit the client made, as it was made.
func recorded(data map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(data)
	var receipt Commit
	for _, key := range []string{"repo_path", "branch", "has_changes", "status"} {
		if _, ok := data[key]; !ok {
			err = failure("bundle")
		}
	}
	if err != nil || base.DecodeJSON(raw, &receipt, json.RejectUnknownMembers(true)) != nil {
		return nil, failure("bundle")
	}
	raw, err = json.Marshal(receipt)
	if err != nil {
		return nil, failure("bundle")
	}
	var value map[string]any
	return value, json.Unmarshal(raw, &value)
}

// tracking answers the remote's tracking refs, with a bundle of the
// history the client does not know of them.
func (o *Origin) tracking(ctx context.Context, data map[string]any) (map[string]any, []byte, error) {
	refs, err := o.Refs(ctx, "refs/remotes/origin/")
	if err != nil {
		return nil, nil, err
	}
	answer := map[string]any{"refs": refs}
	var names []string
	if raw, present := data["known"]; present {
		list, ok := raw.([]any)
		if !ok {
			return nil, nil, failure("bundle")
		}
		for _, item := range list {
			name, ok := item.(string)
			if !ok {
				return nil, nil, failure("bundle")
			}
			names = append(names, name)
		}
	}
	known, err := o.existingCommits(ctx, names)
	if err != nil {
		return nil, nil, err
	}
	var wanted []string
	for _, name := range sortedKeys(refs) {
		if !known[refs[name]] {
			wanted = append(wanted, name)
		}
	}
	if len(wanted) == 0 {
		return answer, nil, nil
	}
	header, tips := runner.BundleInput(refs, wanted, sortedKeys(known))
	missing, err := o.Git(ctx, []byte(tips), "rev-list", "--max-count=1", "--stdin")
	if err != nil || len(missing.Stdout) == 0 {
		return answer, nil, err
	}
	bundle, err := o.bundle(ctx, header, tips)
	return answer, bundle, err
}

func (o *Origin) bundle(ctx context.Context, header, tips string) ([]byte, error) {
	if len(header) >= protocol.MaxMemberBundle {
		return nil, failure("bundle")
	}
	stdout := &capped{data: []byte(header), limit: protocol.MaxMemberBundle}
	pack, err := o.commandAt(ctx, o.dir, []string{"pack-objects", "--revs", "--stdout", "-q"}, nil, []byte(tips), stdout)
	if err != nil {
		return nil, err
	}
	if _, err := pack.checkedBundle(); err != nil {
		return nil, err
	}
	return pack.Stdout, nil
}

// BindBranch hands a checkout prepared before a pull existed to its author work.
func (w *Workspace) BindBranch(repo, branch string, prior, work [2]string) error {
	if prior == work {
		return nil
	}
	lock, err := hold(filepath.Join(w.HostRoot, "git.lock"), w.Deadline)
	if err != nil {
		return err
	}
	defer lock.Release()
	records, err := w.records()
	if err != nil {
		return err
	}
	for slot, r := range records {
		if r.Repository == repo && r.Branch == branch && !r.Discarded && r.Owner == Digest(prior[0], prior[1]) {
			r.Owner, r.Target = Digest(work[0], work[1]), &work
			return w.save(slot, r)
		}
	}
	return nil
}
