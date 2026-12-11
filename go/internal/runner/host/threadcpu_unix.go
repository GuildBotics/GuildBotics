//go:build linux || darwin

package host

import "golang.org/x/sys/unix"

// threadCPUMs is the calling thread's CPU time.
func threadCPUMs() *uint64 {
	var time unix.Timespec
	if unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &time) != nil {
		return nil
	}
	return new(uint64(time.Sec)*1000 + uint64(time.Nsec)/1_000_000)
}
