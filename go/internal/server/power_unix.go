//go:build unix

package server

// On macOS, the scheduler and individual runs manage their sleep requests.
func preventSleep() (func(), error) { return func() {}, nil }
