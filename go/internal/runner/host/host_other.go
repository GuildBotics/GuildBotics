//go:build !linux && !darwin && !windows

package host

import "guildbotics/go/internal/runner/ci"

func sampleDisk(string) *ci.Disk { return nil }

func memoryMiB() (memory, bool) { return memory{}, false }

func logicalCPUs() (uint64, bool) { return 0, false }

// SampleProcess reads the counters of process pid: none on this host.
func SampleProcess(uint32) Process { return Process{} }

func hostCPU() (cpuTicks, bool) { return cpuTicks{}, false }

func threadCPUMs() *uint64 { return nil }

func threadWrites() *uint64 { return nil }
