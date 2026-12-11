//go:build race && unix

package branviltest

import (
	"os"
	"slices"
	"strings"
	"syscall"
)

// withoutExitSleep runs the hook again without the race detector's sleep
// at a clean exit (one second by default), which Git would wait for twice
// in every push; a race the hook finds still fails it.
func withoutExitSleep() {
	if strings.Contains(os.Getenv("GORACE"), "atexit_sleep_ms") {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	// The one GORACE entry: with a second one, the first would win in the
	// new process, and it would run itself again forever.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GORACE=") })
	_ = syscall.Exec(exe, os.Args, append(env, strings.TrimSpace("GORACE=atexit_sleep_ms=0 "+os.Getenv("GORACE"))))
}
