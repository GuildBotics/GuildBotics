package host

import (
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	// hostRoot is where /proc and /sys are read.
	hostRoot = "/"
	// atClockTick is the auxiliary vector's AT_CLKTCK.
	atClockTick = 17
	// defaultClockTick is glibc's CLK_TCK when the vector has none.
	defaultClockTick = 100
)

// memoryMiB is MemAvailable, which includes reclaimable memory.
func memoryMiB() (memory, bool) {
	text, ok := readText(filepath.Join(hostRoot, "proc/meminfo"))
	if !ok {
		return memory{}, false
	}
	total, available, ok := parseMeminfo(text)
	return memory{total: total, available: available}, ok
}

// logicalCPUs is what Rust's available_parallelism reports: the CPUs this
// process may run on, at most the cgroup's CPU limit and at least one.
func logicalCPUs() (uint64, bool) {
	quota := max(cgroupCPUQuota(hostRoot), 1)
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(0, &set); err != nil || set.Count() == 0 {
		return 0, false
	}
	return min(uint64(set.Count()), quota), true
}

// clockTick is _SC_CLK_TCK as glibc's sysconf reads it.
var clockTick = sync.OnceValue(func() uint64 {
	vector, err := unix.Auxv()
	if err == nil {
		for _, pair := range vector {
			if pair[0] == atClockTick && pair[1] > 0 {
				return uint64(pair[1])
			}
		}
	}
	return defaultClockTick
})

// SampleProcess reads the counters of process pid.
func SampleProcess(pid uint32) Process { return procProcess(hostRoot, pid, clockTick()) }

// hostCPU is the busy and total ticks of /proc/stat's first line.
func hostCPU() (cpuTicks, bool) {
	stat, ok := readText(filepath.Join(hostRoot, "proc/stat"))
	first, _, _ := strings.Cut(stat, "\n")
	values, found := strings.CutPrefix(first, "cpu ")
	fields := strings.Fields(values)
	if !ok || !found || len(fields) < 8 {
		return cpuTicks{}, false
	}
	var counts [8]uint64
	for i := range counts {
		value, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			return cpuTicks{}, false
		}
		counts[i] = value
	}
	user, nice, system, idle, wait, irq, softirq, steal :=
		counts[0], counts[1], counts[2], counts[3], counts[4], counts[5], counts[6], counts[7]
	busy := user + nice + system + irq + softirq + steal
	return cpuTicks{busy: busy, total: busy + idle + wait}, true
}

// threadWrites is the calling thread's write_bytes.
func threadWrites() *uint64 { return procWrites(filepath.Join(hostRoot, "proc/thread-self/io")) }
