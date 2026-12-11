//go:build !race || !unix

package branviltest

// withoutExitSleep has nothing to do: the race detector's exit sleep is
// what it avoids.
func withoutExitSleep() {}
