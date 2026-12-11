//go:build darwin || windows

package host

// kib is bytes in KiB, rounded up.
func kib(bytes uint64) uint64 { return bytes/1024 + min(bytes%1024, 1) }
