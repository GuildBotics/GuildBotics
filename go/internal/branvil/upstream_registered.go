package branvil

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// RegisteredCommand is one version of a workspace's command that the owner
// allows to maintain an upstream repository with the operations below. The
// command decides what to do; GuildBotics only checks who asks, for what, and
// that the account is one the owner named for that kind of operation.
type RegisteredCommand struct {
	// Repository is `<owner>/<name>` on the upstream host.
	Repository string `toml:"repository"`
	// Command is run by Person. SHA256 is of its file: any other version, and
	// any command it is run from, has none of the operations.
	Command string `toml:"command"`
	Person  string `toml:"person"`
	SHA256  string `toml:"sha256"`
	// Workflow is the file name in .github/workflows it may read and run.
	Workflow string `toml:"workflow"`
	// ReadAccount, RunAccount and UpdateAccount are the members whose accounts
	// read the upstream, run the workflow, and change alerts. Without one, that
	// kind of operation is refused.
	ReadAccount   string `toml:"read_account"`
	RunAccount    string `toml:"run_account"`
	UpdateAccount string `toml:"update_account"`
	// Settings are the command's own.
	Settings map[string]any `toml:"settings"`
}

var registeredDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validateRegistered(commands []RegisteredCommand) error {
	seen := map[string]bool{}
	for _, c := range commands {
		if !githubRepo.MatchString(c.Repository) || c.Command == "" || c.Person == "" || !registeredDigest.MatchString(c.SHA256) ||
			c.Workflow == "" || filepath.Base(c.Workflow) != c.Workflow {
			return errors.New("[[upstream.registered]] needs repository, command, person, sha256 (64 lower-case hexadecimal digits) and workflow (a file name)")
		}
		if name := fold(c.Repository); seen[name] {
			return fmt.Errorf("[[upstream.registered]] names %s twice", c.Repository)
		} else {
			seen[name] = true
		}
	}
	return nil
}

// RegisteredRun is the run that asks, as the host knows it.
type RegisteredRun struct{ Root, Person, Command, SHA256 string }

// RegisteredError is a refused or failed operation: Kind is "refused",
// "unavailable" (the upstream may or may not have received it), "conflict"
// (something changed since it was read) or "failed".
type RegisteredError struct{ Kind, Message string }

func (e *RegisteredError) Error() string { return e.Message }

func registeredRefusal(key string, pairs ...string) error {
	return &RegisteredError{"refused", base.T("en", key, pairs...)}
}

// registeredRepository is a registration with the repository it is about.
type registeredRepository struct {
	*RegisteredCommand
	repo *Repo
}

// registrations are read from the configuration every time, so that removing
// one stops even a command that is running.
func (a *App) registrations(run RegisteredRun) ([]registeredRepository, error) {
	text, _, err := base.ReadIfPresent(a.Config.File)
	if err != nil {
		return nil, err
	}
	file, err := ParseConfigText(text)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", a.Config.File, err)
	}
	commands := slices.DeleteFunc(file.Upstream.Registered, func(c RegisteredCommand) bool {
		return c.Command != run.Command || c.Person != run.Person || c.SHA256 != run.SHA256
	})
	if len(commands) == 0 {
		return nil, nil
	}
	workspace, err := a.AgentWorkspace(run.Root)
	if err != nil || workspace == "" {
		return nil, err
	}
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return nil, err
	}
	var out []registeredRepository
	for i := range commands {
		for j := range repos {
			repo := &repos[j]
			if owner, _, _ := strings.Cut(repo.Path, "/"); fold(owner) == fold(workspace) && !repo.Archived && repo.Upstream != nil &&
				strings.EqualFold(repo.Upstream.Repository, commands[i].Repository) {
				// One repository stands for all that mirror the same upstream.
				out = append(out, registeredRepository{&commands[i], repo})
				break
			}
		}
	}
	return out, nil
}

// IsRegistered is whether the owner registered this version of the command.
func (a *App) IsRegistered(run RegisteredRun) (bool, error) {
	found, err := a.registrations(run)
	return len(found) > 0, err
}

// RegisteredFor rechecks the repository scope at the time of delivery.
func (a *App) RegisteredFor(run RegisteredRun, repo string) (bool, error) {
	found, err := a.registrations(run)
	return slices.ContainsFunc(found, func(x registeredRepository) bool { return x.repo.Path == repo }), err
}

// RegisteredWrites are the operations that change something upstream.
var RegisteredWrites = []string{"start", "retry", "change_alert"}

type registeredRequest struct {
	Repository string         `json:"repository"`
	Number     uint64         `json:"number"`
	Job        uint64         `json:"job"`
	Page       uint64         `json:"page"`
	Name       string         `json:"name"`
	Tool       string         `json:"tool"`
	Ref        string         `json:"ref"`
	State      string         `json:"state"`
	Commit     string         `json:"commit"`
	Base       string         `json:"base"`
	Path       string         `json:"path"`
	Text       string         `json:"text"`
	Updated    string         `json:"updated_at"`
	Reason     string         `json:"reason"`
	Comment    string         `json:"comment"`
	Revision   uint64         `json:"revision"`
	Value      jsontext.Value `json:"value"`
}

// Registered answers one operation of a registered command.
func (a *App) Registered(ctx context.Context, run RegisteredRun, operation string, args []byte) (any, error) {
	var out any
	err := a.Finish(ctx, func(ctx context.Context) (err error) {
		out, err = a.registered(ctx, run, operation, args)
		return err
	})
	if err == nil {
		return out, nil
	}
	if _, ok := errors.AsType[*RegisteredError](err); ok {
		return nil, err
	}
	if e, ok := errors.AsType[*githubError](err); ok {
		if e.status == 0 || e.status == 429 || e.status >= 500 {
			return nil, &RegisteredError{"unavailable", e.message}
		}
		return nil, &RegisteredError{"refused", e.message}
	}
	return nil, &RegisteredError{"failed", appError(err).Message}
}

func (a *App) registered(ctx context.Context, run RegisteredRun, operation string, args []byte) (any, error) {
	found, err := a.registrations(run)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, registeredRefusal("integrations.branvil.api.registered_unknown")
	}
	if operation == "repositories" {
		out := []map[string]any{}
		for _, x := range found {
			out = append(out, map[string]any{"repository": x.Repository, "path": x.repo.Path, "branch": x.repo.DefaultBranch, "settings": x.Settings})
		}
		return out, nil
	}
	var q registeredRequest
	if err := json.Unmarshal(args, &q, json.RejectUnknownMembers(true)); err != nil {
		return nil, registeredRefusal("integrations.branvil.api.registered_arguments", "operation", operation)
	}
	i := slices.IndexFunc(found, func(x registeredRepository) bool { return x.Repository == q.Repository })
	if i < 0 {
		return nil, registeredRefusal("integrations.branvil.api.registered_repository", "repository", q.Repository)
	}
	x := found[i]
	switch operation {
	case "state", "save":
		return a.registeredState(x, operation == "save", &q)
	}
	if slices.Contains(RegisteredWrites, operation) {
		return a.registeredWrite(ctx, x, operation, &q)
	}
	out, known, err := a.registeredLocal(ctx, x.repo, operation, &q)
	if known || err != nil {
		return out, err
	}
	return a.registeredRead(ctx, x, operation, &q)
}

// registeredRecord is what a registered command keeps between its runs. Its
// revision makes the loser of two parallel runs start over.
type registeredRecord struct {
	Revision uint64         `json:"revision"`
	Value    jsontext.Value `json:"value"`
}

// maxRegisteredState leaves room in what one call of the host may hold.
const maxRegisteredState = 7 << 20

func registeredKey(repository string) store.Key { return store.Key{}.S(fold(repository)) }

func (a *App) registeredState(x registeredRepository, save bool, q *registeredRequest) (any, error) {
	key := registeredKey(x.Repository)
	if !save {
		return read(a.Store, func(r *store.Reader) (*registeredRecord, error) {
			saved, err := getRecord[registeredRecord](r, store.Registered, key)
			if err == nil && saved == nil {
				saved = &registeredRecord{Value: jsontext.Value("{}")}
			}
			return saved, err
		})
	}
	if q.Value.Kind() != '{' || len(q.Value) > maxRegisteredState {
		return nil, registeredRefusal("integrations.branvil.api.registered_arguments", "operation", "save")
	}
	next := registeredRecord{Revision: q.Revision + 1, Value: q.Value}
	err := a.Store.Write(func(w *store.Writer) error {
		saved, err := getRecord[registeredRecord](&w.Reader, store.Registered, key)
		if err != nil {
			return err
		}
		if saved == nil && q.Revision != 0 || saved != nil && saved.Revision != q.Revision {
			return &RegisteredError{"conflict", base.T("en", "integrations.branvil.api.registered_moved")}
		}
		return w.Put(store.Registered, key, &next)
	})
	return map[string]uint64{"revision": next.Revision}, err
}

// registeredLocal answers from the service's own repository and records.
func (a *App) registeredLocal(ctx context.Context, repo *Repo, operation string, q *registeredRequest) (out any, known bool, err error) {
	dir := a.Layout.RepoDir(repo.Path)
	invalid := registeredRefusal("integrations.branvil.api.registered_arguments", "operation", operation)
	switch operation {
	case "branches":
		out, err = a.tips(ctx, repo)
	case "pulls":
		out, err = a.registeredPulls(ctx, repo, q)
	case "contains", "merge":
		if !oid(q.Commit) || !oid(q.Base) {
			return nil, true, invalid
		}
		for _, commit := range []string{q.Commit, q.Base} {
			if present, err := a.git.commitExists(ctx, dir, commit); err != nil || !present {
				return nil, true, err
			}
		}
		if operation == "contains" {
			out, err = a.git.ancestor(ctx, dir, q.Base, q.Commit)
		} else {
			out, _, err = a.git.mergeTree(ctx, dir, q.Base, q.Commit, false)
		}
	case "history":
		if !oid(q.Commit) {
			return nil, true, invalid
		}
		var text string
		text, err = a.git.runOK(ctx, dir, "rev-list", "--first-parent", "--max-count=100", q.Commit)
		out = strings.Fields(text)
	case "tree":
		if !oid(q.Commit) || !registeredPath(q.Path) {
			return nil, true, invalid
		}
		var found *Output
		if found, err = a.git.run(ctx, dir, "rev-parse", "--verify", "--quiet", q.Commit+":"+q.Path); err == nil {
			out = strings.TrimSpace(found.text())
		}
	case "file":
		if !oid(q.Commit) || !registeredPath(q.Path) {
			return nil, true, invalid
		}
		out, err = a.registeredFile(ctx, dir, q.Commit, q.Path)
	case "search":
		if !oid(q.Commit) || q.Text == "" || strings.ContainsAny(q.Text, "\n\x00") {
			return nil, true, invalid
		}
		out, err = a.registeredSearch(ctx, dir, q.Commit, q.Text)
	case "tests":
		if !oid(q.Commit) || q.Name == "" {
			return nil, true, invalid
		}
		out, err = a.registeredTests(repo, q.Commit, q.Name)
	default:
		return nil, false, nil
	}
	return out, true, err
}

func registeredPath(name string) bool {
	return name != "" && !path.IsAbs(name) && path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../")
}

type registeredPull struct {
	URL    string `json:"url"`
	Number uint64 `json:"number"`
	Author string `json:"author"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	// Landed is the commit that the merge made.
	Landed string `json:"merged_sha"`
	Branch string `json:"branch"`
	Head   string `json:"head_sha"`
	// Upstream is the number on the host, where Pushed is the head it has.
	Upstream uint64 `json:"upstream"`
	Pushed   string `json:"pushed_sha"`
	Body     string `json:"body"`
}

// registeredPulls are the open pull requests, the one of the number, and those
// whose body has the text.
func (a *App) registeredPulls(ctx context.Context, repo *Repo, q *registeredRequest) ([]registeredPull, error) {
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	pulls, err := read(a.Store, func(r *store.Reader) ([]Pull, error) { return store.PrefixAll[Pull](r, store.Pulls, idKey(repo.ID)) })
	if err != nil {
		return nil, err
	}
	out := []registeredPull{}
	for i := range pulls {
		p := &pulls[i]
		if p.State != "open" && p.Number != q.Number && (q.Text == "" || !strings.Contains(p.Body, q.Text)) {
			continue
		}
		item := registeredPull{URL: a.pullURL(repo.Path, p.Number), Number: p.Number, Author: p.Author, State: p.State, Merged: p.Merged,
			Landed: deref(p.MergeSHA), Branch: p.Head, Head: headOf(p, tips), Body: p.Body}
		x, err := publication(p)
		if err != nil {
			return nil, err
		}
		if x != nil && x.Number != nil && x.matches(repo.Upstream) {
			item.Upstream, item.Pushed = *x.Number, deref(x.Pushed)
		}
		out = append(out, item)
	}
	return out, nil
}

// registeredFile is a file's text; nil when the commit has no such file.
func (a *App) registeredFile(ctx context.Context, dir, commit, name string) (*string, error) {
	out, err := a.git.run(ctx, dir, "ls-tree", "-z", commit, "--", ":(literal)"+name)
	if err != nil {
		return nil, err
	}
	if !out.ok() {
		return nil, errInternal("git ls-tree: " + strings.TrimSpace(out.Stderr))
	}
	if !bytes.HasPrefix(out.Stdout, []byte("100")) {
		return nil, nil
	}
	out, err = a.git.run(ctx, dir, "cat-file", "blob", commit+":"+name)
	if err != nil {
		return nil, err
	}
	if !out.ok() || out.Truncated {
		return nil, errInternal("cannot read " + name + " of " + commit)
	}
	return new(out.text()), nil
}

type registeredHit struct {
	Path string `json:"path"`
	Line uint64 `json:"line"`
}

// registeredSearch is every line that has text as a whole word.
func (a *App) registeredSearch(ctx context.Context, dir, commit, text string) ([]registeredHit, error) {
	out, err := a.git.run(ctx, dir, "grep", "-I", "-n", "-w", "-F", "-z", "-e", text, commit, "--")
	if err != nil {
		return nil, err
	}
	if out.Status > 1 || out.Truncated {
		return nil, errInternal("git grep: " + strings.TrimSpace(out.Stderr))
	}
	hits := []registeredHit{}
	for hit := range strings.Lines(out.text()) {
		file, rest, _ := strings.Cut(strings.TrimPrefix(hit, commit+":"), "\x00")
		number, _, ok := strings.Cut(rest, "\x00")
		line, err := strconv.ParseUint(number, 10, 64)
		if !ok || err != nil {
			return nil, errInternal("git grep: unreadable result")
		}
		hits = append(hits, registeredHit{file, line})
	}
	return hits, nil
}

type registeredTest struct {
	Class   string `json:"class"`
	Name    string `json:"name"`
	Failed  bool   `json:"failed"`
	Skipped bool   `json:"skipped"`
}

// registeredResult is what a CI job says of a commit. Results is nil when the
// job has no report of the tests it ran.
type registeredResult struct {
	// Run is whether CI knows the commit at all.
	Run        bool              `json:"run"`
	Defined    bool              `json:"defined"`
	Attempt    string            `json:"attempt"`
	Status     string            `json:"status"`
	Conclusion string            `json:"conclusion"`
	Skipped    bool              `json:"skipped"`
	Results    *[]registeredTest `json:"results"`
}

func (a *App) registeredTests(repo *Repo, commit, job string) (*registeredResult, error) {
	out := &registeredResult{}
	attempt, err := read(a.Store, func(r *store.Reader) (*Attempt, error) {
		run, err := GetRun(r, repo.ID, commit)
		if err != nil || run == nil {
			return nil, err
		}
		out.Run = true
		jobs := run.Pipeline.JobList()
		i := 0
		for ; i < len(jobs) && jobs[i].Name != job; i++ {
		}
		if i == len(jobs) {
			return nil, nil
		}
		out.Defined = true
		attempts, err := CurrentAttempts(r, repo.ID, commit, jobs[i:i+1])
		if err != nil || len(attempts) == 0 {
			return nil, err
		}
		x := &attempts[0]
		out.Attempt, out.Status, out.Skipped = x.ID, x.Status, x.PathSkip != nil
		if x.Conclusion != nil {
			out.Conclusion = string(*x.Conclusion)
		}
		return ResultAttempt(r, x)
	})
	if err != nil || attempt == nil {
		return out, err
	}
	if report, ok := a.testCases(attempt); ok {
		results := make([]registeredTest, 0, len(report))
		for _, c := range report {
			results = append(results, registeredTest(c))
		}
		out.Results = &results
	}
	return out, nil
}

var registeredRef = regexp.MustCompile(`^refs/(heads|pull)/[^\s?#\\]+$`)

// registeredRead reads one of a closed list of the host's resources.
func (a *App) registeredRead(ctx context.Context, x registeredRepository, operation string, q *registeredRequest) (any, error) {
	root := "/repos/" + x.Repository
	page := fmt.Sprintf("per_page=100&page=%d", max(q.Page, 1))
	invalid := registeredRefusal("integrations.branvil.api.registered_arguments", "operation", operation)
	var where string
	switch operation {
	case "runs":
		where = root + "/actions/workflows/" + githubEscape(x.Workflow, false) + "/runs?branch=" + githubEscape(x.repo.DefaultBranch, false) + "&" + page
	case "jobs", "alert", "instances", "report", "pull":
		if q.Number == 0 {
			return nil, invalid
		}
		where = root + map[string]string{
			"jobs": "/actions/runs/%d/jobs?filter=all&" + page, "alert": "/code-scanning/alerts/%d",
			"instances": "/code-scanning/alerts/%d/instances?" + page, "report": "/code-scanning/analyses/%d", "pull": "/pulls/%d",
		}[operation]
		where = fmt.Sprintf(where, q.Number)
	case "alerts", "analyses":
		if !registeredRef.MatchString(q.Ref) || operation == "alerts" && !slices.Contains([]string{"open", "dismissed", "fixed"}, q.State) {
			return nil, invalid
		}
		where = root + "/code-scanning/" + operation + "?tool_name=" + githubEscape(q.Tool, false) + "&ref=" + githubEscape(q.Ref, false) + "&" + page
		if operation == "alerts" {
			where += "&state=" + q.State
		}
	case "commit":
		if !oid(q.Commit) {
			return nil, invalid
		}
		where = root + "/git/commits/" + q.Commit
	case "branch":
		if !validBranch(q.Name) {
			return nil, invalid
		}
	default:
		return nil, registeredRefusal("integrations.branvil.api.registered_operation", "operation", operation)
	}
	who, err := a.registeredAccount(ctx, x.ReadAccount, "read_account")
	if err != nil {
		return nil, err
	}
	if operation == "branch" {
		return a.upstream.github.branchTip(ctx, who, x.Repository, q.Name)
	}
	var out jsontext.Value
	if operation == "report" {
		err = a.upstream.github.sarif(ctx, who, where, &out)
	} else {
		err = a.upstream.github.get(ctx, who, where, &out)
	}
	return out, err
}

func (a *App) registeredAccount(ctx context.Context, member, setting string) (upstreamUser, error) {
	if member == "" {
		return upstreamUser{}, registeredRefusal("integrations.branvil.api.registered_grant", "setting", setting)
	}
	return a.upstreamUser(ctx, member)
}

// registeredWrite changes the registered repository alone: the workflow and
// the branch are the registration's, and what is named by number is read
// again first.
func (a *App) registeredWrite(ctx context.Context, x registeredRepository, operation string, q *registeredRequest) (any, error) {
	g, root := a.upstream.github, "/repos/"+x.Repository
	invalid := registeredRefusal("integrations.branvil.api.registered_arguments", "operation", operation)
	if operation == "change_alert" {
		if q.Number == 0 || q.State != "open" && (q.State != "dismissed" ||
			!slices.Contains([]string{"false positive", "won't fix", "used in tests"}, q.Reason) || q.Comment == "" || len([]rune(q.Comment)) > 280) {
			return nil, invalid
		}
		who, err := a.registeredAccount(ctx, x.UpdateAccount, "update_account")
		if err != nil {
			return nil, err
		}
		where := fmt.Sprintf("%s/code-scanning/alerts/%d", root, q.Number)
		var now struct {
			Updated string `json:"updated_at"`
		}
		if err = g.get(ctx, who, where, &now); err != nil {
			return nil, err
		}
		if now.Updated != q.Updated {
			return nil, &RegisteredError{"conflict", base.T("en", "integrations.branvil.api.registered_moved")}
		}
		input := map[string]string{"state": q.State}
		if q.State == "dismissed" {
			input["dismissed_reason"], input["dismissed_comment"] = q.Reason, q.Comment
		}
		var out jsontext.Value
		return &out, g.send(ctx, http.MethodPatch, who, where, input, &out)
	}
	who, err := a.registeredAccount(ctx, x.RunAccount, "run_account")
	if err != nil {
		return nil, err
	}
	var where string
	var input any
	if operation == "start" {
		where = root + "/actions/workflows/" + githubEscape(x.Workflow, false) + "/dispatches"
		input = map[string]string{"ref": x.repo.DefaultBranch}
	} else {
		if q.Number == 0 {
			return nil, invalid
		}
		var run struct{ Path string }
		if err = g.get(ctx, who, fmt.Sprintf("%s/actions/runs/%d", root, q.Number), &run); err != nil {
			return nil, err
		}
		if file, _, _ := strings.Cut(run.Path, "@"); file != ".github/workflows/"+x.Workflow {
			return nil, registeredRefusal("integrations.branvil.api.registered_workflow", "workflow", x.Workflow)
		}
		switch {
		case q.Job != 0:
			var job struct {
				Run uint64 `json:"run_id"`
			}
			if err = g.get(ctx, who, fmt.Sprintf("%s/actions/jobs/%d", root, q.Job), &job); err != nil {
				return nil, err
			}
			if job.Run != q.Number {
				return nil, invalid
			}
			where = fmt.Sprintf("%s/actions/jobs/%d/rerun", root, q.Job)
		case q.State == "failed":
			where = fmt.Sprintf("%s/actions/runs/%d/rerun-failed-jobs", root, q.Number)
		default:
			where = fmt.Sprintf("%s/actions/runs/%d/rerun", root, q.Number)
		}
	}
	resp, err := g.request(ctx, http.MethodPost, who, where, "", input)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, githubFailure(resp, who.token)
	}
	return nil, nil
}

func (g *githubHost) sarif(ctx context.Context, who upstreamUser, path string, out any) error {
	resp, err := g.requestAs(ctx, http.MethodGet, who, path, "", "application/sarif+json", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return githubFailure(resp, who.token)
	}
	body, err := githubBody(resp)
	if err != nil {
		return err
	}
	return githubDecode(body, out)
}
