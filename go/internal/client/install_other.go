//go:build !windows

package client

// broadcastEnvironment tells Windows' running programs that the user's
// environment changed; elsewhere there is nothing to tell.
func broadcastEnvironment() {}
