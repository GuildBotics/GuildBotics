package host

/*
#include <libproc.h>
#include <mach/mach.h>
#include <mach/mach_time.h>
#include <sys/resource.h>
#include <unistd.h>

static int gb_rusage(int pid, struct rusage_info_v2 *info) {
	return proc_pid_rusage(pid, RUSAGE_INFO_V2, (rusage_info_t *)info);
}

static int gb_cpu_load(mach_port_t host, natural_t ticks[CPU_STATE_MAX]) {
	host_cpu_load_info_data_t info;
	mach_msg_type_number_t count = HOST_CPU_LOAD_INFO_COUNT;
	if (host_statistics(host, HOST_CPU_LOAD_INFO, (host_info_t)&info, &count) != KERN_SUCCESS ||
		count != HOST_CPU_LOAD_INFO_COUNT) {
		return -1;
	}
	for (int i = 0; i < CPU_STATE_MAX; i++) {
		ticks[i] = info.cpu_ticks[i];
	}
	return 0;
}
*/
import "C"

import (
	"sync"

	"golang.org/x/sys/unix"
)

// memoryMiB is hw.memsize and the share kern.memorystatus_level says is
// available.
func memoryMiB() (memory, bool) {
	bytes, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return memory{}, false
	}
	percent, err := unix.SysctlUint32("kern.memorystatus_level")
	if err != nil {
		return memory{}, false
	}
	total := bytes >> 20
	if total > 0 && uint64(percent) > ^uint64(0)/total {
		return memory{}, false
	}
	return memory{total: total, available: total * uint64(percent) / 100}, true
}

// logicalCPUs is what Rust's available_parallelism reports here:
// sysconf(_SC_NPROCESSORS_ONLN).
func logicalCPUs() (uint64, bool) {
	cpus := C.sysconf(C._SC_NPROCESSORS_ONLN)
	return uint64(cpus), cpus > 0
}

// SampleProcess reads the counters of process pid.
func SampleProcess(pid uint32) Process {
	var info C.struct_rusage_info_v2
	if C.gb_rusage(C.int(int32(pid)), &info) != 0 {
		return Process{}
	}
	var cpu *uint64
	if base := machTimebase(); base.numer > 0 {
		cpu = machCPUMs(uint64(info.ri_user_time), uint64(info.ri_system_time), base.numer, base.denom)
	}
	return Process{
		WriteBytes: new(uint64(info.ri_diskio_byteswritten)),
		CPUMs:      cpu,
		RSSKiB:     new(kib(uint64(info.ri_resident_size))),
	}
}

// machTimebase is the host's Mach timebase, in which proc_pid_rusage counts
// CPU time; a zero numer is unknown.
var machTimebase = sync.OnceValue(func() (base struct{ numer, denom uint32 }) {
	var info C.mach_timebase_info_data_t
	if C.mach_timebase_info(&info) == C.KERN_SUCCESS {
		base.numer, base.denom = uint32(info.numer), uint32(info.denom)
	}
	return base
})

// hostPort is the one host send right kept for the process's lifetime.
var hostPort = sync.OnceValue(func() C.mach_port_t { return C.mach_host_self() })

func hostCPU() (cpuTicks, bool) {
	var ticks [C.CPU_STATE_MAX]C.natural_t
	if C.gb_cpu_load(hostPort(), &ticks[0]) != 0 {
		return cpuTicks{}, false
	}
	busy := uint64(ticks[C.CPU_STATE_USER]) + uint64(ticks[C.CPU_STATE_SYSTEM]) + uint64(ticks[C.CPU_STATE_NICE])
	return cpuTicks{busy: busy, total: busy + uint64(ticks[C.CPU_STATE_IDLE])}, true
}

// threadWrites is unknown: macOS does not count a thread's writes.
func threadWrites() *uint64 { return nil }
