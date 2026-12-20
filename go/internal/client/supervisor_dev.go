//go:build !windows || !embed_supervisor

package client

// Only the Windows distribution includes the scheduled-task executable.
var supervisorImage []byte
