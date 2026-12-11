package membergit

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/runner"
)

// Show reads paths of repository's default branch as the code host has it,
// through root's repository of it.
func Show(ctx context.Context, program, root string, code *branvil.Agent, repository string, paths []string, deadline time.Time) (map[string]any, error) {
	result, err := show(ctx, program, root, code, repository, paths, deadline)
	if failed, ok := errors.AsType[*capability.Error](err); ok && failed.Key == "capabilities.member_git.operation_timeout" {
		return nil, capability.Refusal("capabilities.member_git.show_timeout")
	}
	return result, err
}

func show(ctx context.Context, program, root string, code *branvil.Agent, repository string, paths []string, deadline time.Time) (map[string]any, error) {
	if err := repositoryPath(repository); err != nil {
		return nil, err
	}
	// The grammar requires at least one --path.
	request, err := base.EncodeJSON([]any{repository, paths})
	if err != nil || len(request)+128*len(paths) > branvil.MaxAgentPageBytes/4 {
		return nil, capability.Refusal("capabilities.member_git.show_request_large")
	}
	for _, path := range paths {
		if path == "" || strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\\\x00") || strings.Contains("/"+path+"/", "/../") {
			return nil, failure("path")
		}
	}
	branch, err := code.DefaultBranch(ctx, repository)
	if err != nil {
		return nil, err
	}
	credential, err := code.GitCredential(ctx)
	if err != nil {
		return nil, err
	}
	url, err := code.CloneURL(repository)
	if err != nil {
		return nil, err
	}
	lock, err := hold(filepath.Join(root, "git.lock"), deadline)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	origin, err := OpenOrigin(ctx, program, root, repository, url, deadline)
	if err != nil {
		return nil, err
	}
	if err := origin.branch(ctx, branch); err != nil {
		return nil, err
	}
	if err := origin.Fetch(ctx, &credential); err != nil {
		return nil, err
	}
	resolved, err := origin.Git(ctx, nil, "rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return nil, err
	}
	commit := resolved.Text()
	if err := object(commit); err != nil {
		return nil, err
	}
	result := map[string]any{"repository": repository, "default_branch": branch, "commit": commit, "items": []any{}}
	return origin.showPaths(ctx, commit, paths, result)
}

// treeEntry is an object of a tree: its name and the kind its mode gives.
type treeEntry struct{ name, kind string }

func treeKind(mode string) string {
	switch mode {
	case "040000", "40000":
		return "directory"
	case "120000":
		return "symlink"
	case "160000":
		return "submodule"
	}
	return "file"
}

func jsonSize(v any) int {
	data, _ := base.EncodeJSON(v)
	return len(data)
}

// showPaths adds an item for each path of commit to result's items, within
// the size a page of the member's result may have.
func (o *Origin) showPaths(ctx context.Context, commit string, paths []string, result map[string]any) (map[string]any, error) {
	normalized := make([]string, len(paths))
	args := []string{"--literal-pathspecs", "ls-tree", "-tz", commit, "--"}
	for i, path := range paths {
		var parts []string
		for _, part := range strings.Split(path, "/") {
			if part != "" && part != "." {
				parts = append(parts, part)
			}
		}
		normalized[i] = strings.Join(parts, "/")
		if normalized[i] != "" {
			args = append(args, normalized[i])
		}
	}
	names := map[string]treeEntry{}
	if len(args) > 5 {
		// -t keeps a requested directory when another path descends into it.
		listing, err := o.Git(ctx, nil, args...)
		if err != nil {
			return nil, err
		}
		for _, raw := range strings.Split(string(listing.Stdout), "\x00") {
			if raw == "" {
				continue
			}
			header, name, ok := strings.Cut(raw, "\t")
			mode, rest, ok2 := strings.Cut(header, " ")
			_, sha, ok3 := strings.Cut(rest, " ")
			if !ok || !ok2 || !ok3 || !utf8.ValidString(header) {
				return nil, failure("bundle")
			}
			if err := object(sha); err != nil {
				return nil, err
			}
			names[name] = treeEntry{sha, treeKind(mode)}
		}
	}
	wait, err := remaining(o.deadline)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	cmd := base.Command(ctx, o.program, []string{"-c", "fetch.fsckObjects=true", "cat-file", "--batch-command"}, runner.GitEnv(os.DevNull, nil), o.dir)
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, failure("git_failed")
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, failure("git_failed")
	}
	stderr := &capped{limit: maxOutput}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, failure("git_failed")
	}
	output := bufio.NewReader(pipe)
	items, err := o.readPaths(input, output, commit, normalized, names, jsonSize(result))
	input.Close()
	_, _ = io.Copy(io.Discard, output)
	waited := cmd.Wait()
	switch exit, exited := errors.AsType[exitError](waited); {
	case ctx.Err() != nil:
		return nil, failure("timeout")
	case err != nil:
		return nil, err
	case stderr.over:
		return nil, failure("bundle")
	case exited:
		_, err = Output{Code: max(exit.ExitCode(), 1), Stderr: stderr.Bytes()}.checked()
		return nil, err
	case waited != nil:
		return nil, failure("git_failed")
	}
	result["items"] = items
	return result, nil
}

func (o *Origin) readPaths(input io.Writer, output *bufio.Reader, commit string, normalized []string, names map[string]treeEntry, used int) ([]any, error) {
	items := []any{}
	for _, path := range normalized {
		found, ok := names[path]
		if path == "" {
			path, found, ok = ".", treeEntry{commit + "^{tree}", "directory"}, true
		}
		item := map[string]any{"path": path, "kind": "missing"}
		switch {
		case !ok:
		case found.kind == "submodule":
			item["kind"], item["commit"] = "submodule", found.name
		default:
			item["kind"] = found.kind
			size, err := batchHeader(input, output, "info", found.name)
			if err != nil {
				return nil, err
			}
			item["size"] = size
			if size > branvil.MaxAgentPageBytes/2 {
				item["status"] = "too_large"
				break
			}
			if contents, err := batchHeader(input, output, "contents", found.name); err != nil || contents != size {
				return nil, errors.Join(err, failure("bundle"))
			}
			data := make([]byte, size+1)
			if _, err := io.ReadFull(output, data); err != nil {
				return nil, failure("git_failed")
			}
			if data[size] != '\n' {
				return nil, failure("bundle")
			}
			data = data[:size]
			item["status"] = "ok"
			if found.kind == "directory" {
				entries, err := treeEntries(data, len(commit)/2)
				if err != nil {
					return nil, err
				}
				item["entries"] = entries
			} else if text := string(data); utf8.ValidString(text) && !strings.ContainsRune(text, 0) {
				item["content"] = text
			} else {
				item["status"] = "binary"
			}
		}
		_, content := item["content"]
		_, entries := item["entries"]
		if (content || entries) && used+jsonSize(item) > branvil.MaxAgentPageBytes*3/4 {
			delete(item, "content")
			delete(item, "entries")
			item["status"] = "too_large"
		}
		used += jsonSize(item) + 2
		items = append(items, item)
	}
	return items, nil
}

// batchHeader asks cat-file --batch-command for name and reads the size its
// header line gives.
func batchHeader(input io.Writer, output *bufio.Reader, command, name string) (int, error) {
	if _, err := io.WriteString(input, command+" "+name+"\n"); err != nil {
		return 0, failure("git_failed")
	}
	var header []byte
	for len(header) < 256 {
		c, err := output.ReadByte()
		if err != nil {
			break
		}
		header = append(header, c)
		if c == '\n' {
			break
		}
	}
	line, ok := strings.CutSuffix(string(header), "\n")
	fields := strings.Split(line, " ")
	if !ok || !utf8.Valid(header) || object(fields[0]) != nil || len(fields) < 3 {
		return 0, failure("bundle")
	}
	size, err := strconv.ParseUint(fields[2], 10, 63)
	if err != nil {
		return 0, failure("bundle")
	}
	return int(size), nil
}

// treeEntries lists a raw tree: each entry is a mode, a space, the
// NUL-terminated name and a binary object ID of oidBytes.
func treeEntries(tree []byte, oidBytes int) ([]any, error) {
	entries := []any{}
	for len(tree) > 0 {
		end := strings.IndexByte(string(tree), 0)
		if end < 0 {
			return nil, failure("bundle")
		}
		space := strings.IndexByte(string(tree[:end]), ' ')
		if space < 0 || !utf8.Valid(tree[:space]) {
			return nil, failure("bundle")
		}
		entries = append(entries, map[string]any{"name": base.UTF8Lossy(tree[space+1 : end]), "kind": treeKind(string(tree[:space]))})
		if len(tree) < end+1+oidBytes {
			return nil, failure("bundle")
		}
		tree = tree[end+1+oidBytes:]
	}
	return entries, nil
}
