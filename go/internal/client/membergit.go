package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
)

// checkout is the caller's current repository. It stays on this machine:
// the server receives bundles of it, applies its write scope and handles
// the remote's credentials.
type checkout struct {
	root     string
	env      Environment
	language string
}

func (c *OwnerClient) gitError(key string, params ...string) error {
	return errors.New(base.T(c.language, "cli.member.client."+key, params...))
}

func (c *OwnerClient) invalidResponse() error { return c.gitError("invalid_response") }

func openCheckout(c *OwnerClient, p string, env Environment) (*checkout, error) {
	if !filepath.IsAbs(env.Cwd) {
		return nil, c.gitError("current_repository")
	}
	cwd := &checkout{env.Cwd, env, c.language}
	root, err := cwd.text("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, c.gitError("current_repository")
	}
	if root, err = base.Canonicalize(root); err != nil {
		return nil, err
	}
	p = base.ExpandHome(p, base.UserHome(env.Lookup))
	if !filepath.IsAbs(p) {
		p = env.Cwd + string(filepath.Separator) + p
	}
	if requested, err := base.Canonicalize(p); err != nil || requested != root {
		return nil, c.gitError("current_path", "path", base.DisplayPath(root))
	}
	return &checkout{root, env, c.language}, nil
}

// call runs the caller's own Git, with its configuration and hooks, in
// the repository.
func (k *checkout) call(input []byte, env []string, args ...string) ([]byte, []byte, int, error) {
	if !filepath.IsAbs(k.env.Git) {
		return nil, nil, 0, errors.New("git: executable file not found in $PATH")
	}
	cmd := base.Command(context.Background(), k.env.Git, args, append(slices.Clone(k.env.Entries), env...), k.root)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &stdout, &stderr
	err := cmd.Run()
	if exit, ok := errors.AsType[interface {
		error
		ExitCode() int
	}](err); ok {
		return stdout.Bytes(), stderr.Bytes(), exit.ExitCode(), nil
	}
	return stdout.Bytes(), stderr.Bytes(), 0, err
}

func (k *checkout) output(stdout, stderr []byte, code int, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", errors.New(strings.TrimSpace(base.UTF8Lossy(stderr)))
	}
	if !utf8.Valid(stdout) {
		return "", errors.New("invalid UTF-8 from git")
	}
	return strings.TrimRight(string(stdout), " \t\r\n"), nil
}

func (k *checkout) checked(input []byte, args ...string) (string, error) {
	return k.output(k.call(input, nil, args...))
}

func (k *checkout) text(args ...string) (string, error) { return k.checked(nil, args...) }

func (k *checkout) reference() (string, error) {
	branch, err := k.text("symbolic-ref", "--quiet", "--short", "HEAD")
	if err == nil {
		_, err = k.text("check-ref-format", "--branch", branch)
	}
	return branch, err
}

func objectError() error { return member.Refusal("capabilities.member_git.invalid_bundle") }

// commit commits what the caller staged as the member identity names.
func (k *checkout) commit(c *OwnerClient, message string, identity map[string]any) (map[string]any, error) {
	if strings.TrimSpace(message) == "" {
		return nil, c.gitError("empty_commit")
	}
	user, ok := identity["user"].(string)
	email, ok2 := identity["email"].(string)
	if !ok || !ok2 {
		return nil, c.invalidResponse()
	}
	branch, err := k.reference()
	if err != nil {
		return nil, err
	}
	_, stderr, code, err := k.call(nil, nil, "diff", "--cached", "--quiet")
	if err != nil {
		return nil, err
	}
	if code != 0 && code != 1 {
		return nil, errors.New(strings.TrimSpace(base.UTF8Lossy(stderr)))
	}
	_, _, merging, err := k.call(nil, nil, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	if err != nil {
		return nil, err
	}
	var sha any
	if code == 1 || merging == 0 {
		env := []string{"GIT_AUTHOR_NAME=" + user, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + user, "GIT_COMMITTER_EMAIL=" + email}
		if _, err := k.output(k.call([]byte(strings.TrimSpace(message)+"\n"), env, "commit", "--no-gpg-sign", "--file=-")); err != nil {
			return nil, err
		}
		if sha, err = k.text("rev-parse", "--verify", "HEAD"); err != nil {
			return nil, err
		}
	}
	status := "nothing_staged"
	if sha != nil {
		status = "committed"
	}
	return map[string]any{"repo_path": base.DisplayPath(k.root), "branch": branch, "commit_sha": sha, "has_changes": sha != nil, "status": status}, nil
}

// bundle writes to path a bundle of reference without the history of the
// known commits the checkout holds; false when there is nothing to send.
func (k *checkout) bundle(reference string, known []string, path string) (bool, error) {
	for _, sha := range known {
		if !protocol.GitObject(sha) {
			return false, objectError()
		}
	}
	present, err := k.checked([]byte(strings.Join(known, "\n")+"\n"), "cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return false, err
	}
	var held []string
	for line := range strings.Lines(present) {
		if sha := strings.TrimSuffix(line, "\n"); slices.Contains(known, sha) {
			held = append(held, sha)
		}
	}
	missing, err := k.text(append(append([]string{"rev-list", "--max-count=1", reference, "--not"}, held...), "--")...)
	if err != nil || missing == "" {
		return false, err
	}
	revisions := []string{reference}
	for _, sha := range held {
		revisions = append(revisions, "^"+sha)
	}
	_, err = k.checked([]byte(strings.Join(revisions, "\n")+"\n"), "bundle", "create", "-q", path, "--stdin")
	return err == nil, err
}

// known are the commits the checkout's refs name; none for a shallow
// clone, which may lack their ancestors.
func (k *checkout) known() ([]string, error) {
	shallow, err := k.text("rev-parse", "--is-shallow-repository")
	if err != nil || shallow == "true" {
		return []string{}, err
	}
	listed, err := k.text("for-each-ref", "--format=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	commits := []string{}
	for line := range strings.Lines(listed) {
		if sha, ok := strings.CutSuffix(strings.TrimSuffix(line, "\n"), " commit"); ok {
			commits = append(commits, sha)
		}
	}
	return commits, nil
}

// receiveTracking updates the remote's tracking refs from what receive
// answers; once more, with the whole history, when the bundle lacks its
// prerequisites.
func (k *checkout) receiveTracking(c *OwnerClient, tracking string, receive func(known []string, path string) (map[string]any, error)) error {
	known, err := k.known()
	if err != nil {
		return err
	}
	for range 2 {
		refs, err := receive(known, tracking)
		if err != nil {
			return err
		}
		bundle := ""
		if info, err := os.Stat(tracking); err != nil {
			return err
		} else if info.Size() > 0 {
			bundle = tracking
		}
		if done, err := k.track(c, refs["refs"], bundle); err != nil || done {
			return err
		}
		known = []string{}
	}
	return c.invalidResponse()
}

func (k *checkout) track(c *OwnerClient, refs any, bundle string) (bool, error) {
	fields, ok := refs.(map[string]any)
	if !ok {
		return false, c.invalidResponse()
	}
	var updates strings.Builder
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !strings.HasPrefix(name, "refs/remotes/origin/") {
			return false, c.invalidResponse()
		}
		if _, err := k.text("check-ref-format", name); err != nil {
			return false, err
		}
		sha, ok := fields[name].(string)
		if !ok {
			return false, c.invalidResponse()
		}
		if !protocol.GitObject(sha) {
			return false, objectError()
		}
		updates.WriteString("update " + name + " " + sha + "\n")
	}
	if bundle != "" {
		if _, _, code, err := k.call(nil, nil, "bundle", "verify", bundle); err != nil || code != 0 {
			return false, err
		}
		if _, err := k.text("bundle", "unbundle", bundle); err != nil {
			return false, err
		}
	}
	_, err := k.checked([]byte(updates.String()), "update-ref", "--no-deref", "--stdin")
	return err == nil, err
}

// runGit runs a planned current-workspace Git command: the commit here,
// then the push through the server's exchange.
func (c *OwnerClient) runGit(ctx context.Context, request protocol.MemberRequest, plan map[string]any, data string, env Environment, stderr io.Writer) (protocol.MemberResult, error) {
	var none protocol.MemberResult
	operation, ok := plan["operation"].(string)
	repoPath, ok2 := plan["repo_path"].(string)
	if !ok || !ok2 {
		return none, c.invalidResponse()
	}
	k, err := openCheckout(c, repoPath, env)
	if err != nil {
		return none, err
	}
	listed, err := k.text("remote", "get-url", "--push", "--all", "origin")
	if err != nil {
		return none, err
	}
	remotes := []any{}
	for line := range strings.Lines(listed) {
		remote := strings.TrimSuffix(line, "\n")
		if u, err := url.Parse(remote); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User != nil {
			return none, c.gitError("credentials_in_remote")
		}
		remotes = append(remotes, remote)
	}
	exchange := map[string]any{"remotes": remotes, "operation_id": rand.Text()}
	defer func() { _, _ = c.phase(ctx, &request, protocol.MemberRelease, exchange, "", "") }()
	var commit map[string]any
	if operation == "commit" || operation == "publish" {
		branch, err := k.reference()
		if err != nil {
			return none, err
		}
		exchange["branch"] = branch
		identity, err := c.phase(ctx, &request, protocol.MemberIdentity, exchange, "", "")
		if err != nil {
			return none, err
		}
		made, err := k.commit(c, request.Stdin, identity)
		if err != nil {
			return none, err
		}
		if commit, err = c.phase(ctx, &request, protocol.MemberRecord, made, "", ""); err != nil {
			return none, err
		}
		if operation == "commit" {
			return c.rendered(commit, plan)
		}
	}
	branch, err := k.reference()
	if err != nil {
		return none, err
	}
	reference := "refs/heads/" + branch
	resolved, diagnostic, code, err := k.call(nil, nil, "rev-parse", "-q", "--verify", reference+"^{commit}")
	if err == nil && code == 1 {
		return none, errors.New(base.T(c.language, "capabilities.member_git.branch_empty", "branch", branch))
	}
	head, err := k.output(resolved, diagnostic, code, err)
	if err != nil {
		return none, err
	}
	exchange["branch"], exchange["head"], exchange["repo_path"] = branch, head, base.DisplayPath(k.root)
	answer, err := c.phase(ctx, &request, protocol.MemberKnown, exchange, "", "")
	if err != nil {
		return none, err
	}
	var known []string
	raw, _ := json.Marshal(answer["known"])
	if err := json.Unmarshal(raw, &known); err != nil {
		return none, base.ResponseDecodeError(c.language, "Hub member Git known commits", err)
	}
	if err := os.MkdirAll(filepath.Join(data, "run"), 0o700); err != nil {
		return none, err
	}
	temporary, err := os.MkdirTemp(filepath.Join(data, "run"), "member-git-")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(temporary)
	upload, tracking := filepath.Join(temporary, "upload.bundle"), filepath.Join(temporary, "tracking.bundle")
	pushed, pushErr := func() (map[string]any, error) {
		for _, held := range [][]string{known, {}} {
			exists, err := k.bundle(reference, held, upload)
			if err != nil {
				return nil, err
			}
			sent := ""
			if exists {
				sent = upload
			}
			receipt, err := c.phase(ctx, &request, protocol.MemberPush, exchange, sent, "")
			if err != nil || receipt["retry"] != true {
				return receipt, err
			}
			if exists {
				if err := os.Remove(upload); err != nil {
					return nil, err
				}
			}
		}
		return nil, c.invalidResponse()
	}()
	tracked := k.receiveTracking(c, tracking, func(known []string, path string) (map[string]any, error) {
		data := maps.Clone(exchange)
		data["known"] = known
		return c.phase(ctx, &request, protocol.MemberTracking, data, "", path)
	})
	switch {
	case pushErr != nil && tracked != nil:
		_, _ = io.WriteString(stderr, "Warning: "+tracked.Error()+"\n")
		return none, pushErr
	case pushErr != nil:
		return none, pushErr
	case tracked != nil:
		return none, tracked
	}
	if commit != nil {
		status := "up_to_date"
		if commit["commit_sha"] != nil || pushed["pushed"] == true {
			status = "published"
		}
		pushed["commit_sha"], pushed["has_changes"], pushed["status"] = commit["commit_sha"], commit["has_changes"], status
	}
	return c.rendered(pushed, plan)
}

func (c *OwnerClient) rendered(receipt map[string]any, plan map[string]any) (protocol.MemberResult, error) {
	format, _ := plan["output_format"].(string)
	text, err := member.Format(receipt, format, c.language)
	return protocol.MemberResult{Stdout: text + "\n"}, err
}

// phase sends one phase of the exchange with the upload file's bundle, if
// any, and saves the bundle the server answers to download, if asked.
func (c *OwnerClient) phase(ctx context.Context, request *protocol.MemberRequest, phase protocol.MemberPhase, data map[string]any, upload, download string) (map[string]any, error) {
	request.Phase, request.Data = &phase, data
	metadata, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	body := io.Reader(bytes.NewReader(append(metadata, '\n')))
	if upload != "" {
		file, err := os.Open(upload)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if info, err := file.Stat(); err != nil || info.Size() > protocol.MaxMemberBundle {
			return nil, errors.Join(err, c.invalidResponse())
		}
		body = io.MultiReader(body, file)
	}
	res, err := c.request(ctx, http.MethodPost, "/member/git", "application/octet-stream", body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(res.Body)
	line, err := protocol.ReadMemberLine(reader, protocol.MaxMemberResult)
	var result protocol.MemberResult
	if err != nil {
		return nil, c.invalidResponse()
	}
	if err := json.Unmarshal(line, &result); err != nil {
		return nil, base.ResponseDecodeError(c.language, "Hub POST /member/git", err)
	}
	if result.ExitCode != 0 {
		return nil, errors.New(result.ErrorText())
	}
	size := 0
	if value, exists := result.Metadata["size"]; exists {
		raw, _ := json.Marshal(value)
		if err := json.Unmarshal(raw, &size); err != nil {
			return nil, base.ResponseDecodeError(c.language, "Hub member Git metadata.size", err)
		}
		if size < 0 || size > protocol.MaxMemberBundle || download == "" && size > 0 {
			return nil, c.invalidResponse()
		}
	}
	if download != "" {
		file, err := os.Create(download)
		if err != nil {
			return nil, err
		}
		n, err := io.Copy(file, io.LimitReader(reader, int64(size)+1))
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return nil, err
		}
		if n != int64(size) {
			return nil, c.invalidResponse()
		}
	} else if extra, _ := reader.Read(make([]byte, 1)); extra > 0 {
		return nil, c.invalidResponse()
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(result.Stdout), &answer); err != nil {
		return nil, base.ResponseDecodeError(c.language, "Hub member Git result", err)
	}
	return answer, nil
}
