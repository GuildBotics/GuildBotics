package base

import (
	"bytes"
	"context"
	"os"
	"slices"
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
