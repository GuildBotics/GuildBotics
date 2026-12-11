package base

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// IsolatedGit runs Git apart from the system's and the user's Git
// configuration and from any GIT_* variable: Program is the absolute Git
// the entry found, Env the environment it gives Git, without its GIT_*
// variables.
type IsolatedGit struct {
	Program string
	Env     []string
}

// GitError is a Git run that failed, with what it wrote to stderr.
type GitError struct {
	Stderr []byte
	Err    error
}

func (e *GitError) Error() string { return e.Err.Error() + ": " + UTF8Lossy(e.Stderr) }

func (e *GitError) Unwrap() error { return e.Err }

// Run runs Git with args in dir, input on its stdin, and returns its stdout.
func (g IsolatedGit) Run(dir string, input []byte, args ...string) ([]byte, error) {
	env := slices.DeleteFunc(slices.Clone(g.Env), func(entry string) bool {
		return len(entry) >= 4 && asciiUpper(entry[:4]) == "GIT_"
	})
	// The null device is an empty global configuration on every platform:
	// Git for Windows reads /dev/null as NUL, and NUL is os.DevNull there.
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	cmd := Command(context.Background(), g.Program, append([]string{
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=", "-c", "credential.helper=",
	}, args...), env, dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, &GitError{Stderr: stderr.Bytes(), Err: err}
	}
	return stdout.Bytes(), nil
}

func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

// asciiEqualFold compares a and b ignoring the case of ASCII letters only.
func asciiEqualFold(a, b string) bool {
	return len(a) == len(b) && asciiUpper(a) == asciiUpper(b)
}

// WorktreeManifest is what a command's copy of a working directory holds:
// relative paths, spelled as on disk with "/", of no link or special file.
// Repository is whether the directory is a Git working tree.
type WorktreeManifest struct {
	Directories []string `json:"directories"`
	Files       []string `json:"files"`
	Repository  bool     `json:"repository"`
}

// ListWorktree selects what of root a command's copy holds: everything but
// .git, .guildbotics, the excluded relative paths and, in a Git working
// tree (a linked worktree's gitfile included), what Git ignores and does
// not track.
func ListWorktree(git IsolatedGit, root string, excluded []string) (WorktreeManifest, error) {
	dir, err := OpenHostDirectory(root, false)
	if err != nil {
		return WorktreeManifest{}, err
	}
	defer dir.Close()
	mode, err := dir.Lstat(".git")
	manifest := WorktreeManifest{Repository: err == nil && (mode.IsDir() || mode.IsRegular())}
	ignored := map[string]bool{}
	if manifest.Repository {
		if ignored, err = untrackedIgnored(git, dir.Path()); err != nil {
			return WorktreeManifest{}, err
		}
	}
	skipped := map[string]bool{}
	for _, path := range excluded {
		skipped[plainRelative(path)] = true
	}
	return manifest, walkWorktree(dir, "", skipped, ignored, &manifest)
}

// untrackedIgnored are the paths, as on disk, Git ignores and does not track.
func untrackedIgnored(git IsolatedGit, root string) (map[string]bool, error) {
	list := func(args ...string) ([]string, error) {
		out, err := git.Run(root, nil, append([]string{
			"--literal-pathspecs", "-c", "core.excludesFile=" + os.DevNull,
			// Disk spelling, even where macOS Git composes the index's.
			"-c", "core.precomposeunicode=false",
			"--git-dir", filepath.Join(root, ".git"), "--work-tree", root, "ls-files", "-z",
		}, args...)...)
		if gitErr, ok := errors.AsType[*GitError](err); ok {
			return nil, fmt.Errorf("git ls-files: %s", UTF8Lossy(gitErr.Stderr))
		} else if err != nil {
			return nil, err
		}
		var paths []string
		for name := range bytes.SplitSeq(out, []byte{0}) {
			if len(name) > 0 {
				paths = append(paths, string(bytes.TrimSuffix(name, []byte("/"))))
			}
		}
		return paths, nil
	}
	cached, err := list("--cached")
	if err != nil {
		return nil, err
	}
	tracked, holding := map[string]bool{}, map[string]bool{"": true}
	for _, path := range cached {
		path = norm.NFC.String(path)
		tracked[path] = true
		for i := strings.LastIndexByte(path, '/'); i > 0; i = strings.LastIndexByte(path[:i], '/') {
			holding[path[:i]] = true
		}
	}
	flags := []string{"--others", "--ignored", "--exclude-standard"}
	directories, err := list(append(flags, "--directory")...)
	if err != nil {
		return nil, err
	}
	ignored := map[string]bool{}
	for _, path := range directories {
		if !holding[norm.NFC.String(path)] {
			ignored[path] = true
			continue
		}
		// An ignored directory holding tracked files: its untracked files.
		inside, err := list(append(flags, "--", path+"/")...)
		if err != nil {
			return nil, err
		}
		for _, path := range inside {
			ignored[path] = true
		}
	}
	for path := range ignored {
		if tracked[norm.NFC.String(path)] {
			delete(ignored, path)
		}
	}
	return ignored, nil
}

// plainRelative spells a relative path as walkWorktree does: "/" between
// its names, none empty.
func plainRelative(path string) string {
	split := func(r rune) bool { return r == '/' || runtime.GOOS == "windows" && r == '\\' }
	return strings.Join(strings.FieldsFunc(path, split), "/")
}

func walkWorktree(dir *Dir, prefix string, skipped, ignored map[string]bool, out *WorktreeManifest) error {
	entries, err := dir.ReadDir()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := prefix + name
		if asciiEqualFold(name, ".git") || path == ".guildbotics" || skipped[path] || ignored[path] {
			continue
		}
		switch {
		case entry.Type().IsDir():
			if !utf8.ValidString(path) {
				return errNonUTF8
			}
			out.Directories = append(out.Directories, path)
			child, err := dir.OpenDir(name)
			if err != nil {
				return err
			}
			err = walkWorktree(child, path+"/", skipped, ignored, out)
			child.Close()
			if err != nil {
				return err
			}
		case entry.Type().IsRegular():
			if !utf8.ValidString(path) {
				return errNonUTF8
			}
			out.Files = append(out.Files, path)
		}
	}
	return nil
}

var errNonUTF8 = errors.New("Non-UTF-8 worktree path")
