package host

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	globalMemoryStatusEx    = kernel32.NewProc("GlobalMemoryStatusEx")
	getSystemInfo           = kernel32.NewProc("GetSystemInfo")
	getSystemTimes          = kernel32.NewProc("GetSystemTimes")
	getThreadTimes          = kernel32.NewProc("GetThreadTimes")
	getProcessIoCounters    = kernel32.NewProc("GetProcessIoCounters")
	k32GetProcessMemoryInfo = kernel32.NewProc("K32GetProcessMemoryInfo")
)

// memoryStatusEx is MEMORYSTATUSEX.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// systemInfo is SYSTEM_INFO.
type systemInfo struct {
	ProcessorArchitecture     uint16
	Reserved                  uint16
	PageSize                  uint32
	MinimumApplicationAddress uintptr
	MaximumApplicationAddress uintptr
	ActiveProcessorMask       uintptr
	NumberOfProcessors        uint32
	ProcessorType             uint32
	AllocationGranularity     uint32
	ProcessorLevel            uint16
	ProcessorRevision         uint16
}

// processMemoryCounters is PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// memoryMiB is the physical memory and, as commit, the page file's
// available bytes: what the host can still commit.
func memoryMiB() (memory, bool) {
	status := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return memory{}, false
	}
	return memory{
		total:     status.TotalPhys >> 20,
		available: status.AvailPhys >> 20,
		commit:    new(status.AvailPageFile >> 20),
	}, true
}

// logicalCPUs is what Rust's available_parallelism reports here:
// GetSystemInfo's processors.
func logicalCPUs() (uint64, bool) {
	var info systemInfo
	_, _, _ = getSystemInfo.Call(uintptr(unsafe.Pointer(&info)))
	return uint64(info.NumberOfProcessors), info.NumberOfProcessors > 0
}

func filetime(t windows.Filetime) uint64 {
	return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime)
}

// SampleProcess reads the counters of process pid.
func SampleProcess(pid uint32) Process {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return Process{}
	}
	defer windows.CloseHandle(handle)
	var sample Process
	var io windows.IO_COUNTERS
	if ok, _, _ := getProcessIoCounters.Call(uintptr(handle), uintptr(unsafe.Pointer(&io))); ok != 0 {
		sample.WriteBytes = new(io.WriteTransferCount)
	}
	var creation, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user) == nil {
		sample.CPUMs = new((filetime(kernel) + filetime(user)) / 10_000)
	}
	counters := processMemoryCounters{Cb: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	if ok, _, _ := k32GetProcessMemoryInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)),
		uintptr(counters.Cb)); ok != 0 {
		sample.RSSKiB = new(kib(uint64(counters.WorkingSetSize)))
	}
	return sample
}

// hostCPU counts kernel time, which includes idle time here, as total.
func hostCPU() (cpuTicks, bool) {
	var idle, kernel, user windows.Filetime
	if ok, _, _ := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user))); ok == 0 {
		return cpuTicks{}, false
	}
	total := filetime(kernel) + filetime(user)
	if total < filetime(idle) {
		return cpuTicks{}, false
	}
	return cpuTicks{busy: total - filetime(idle), total: total}, true
}

// threadCPUMs is the calling thread's CPU time.
func threadCPUMs() *uint64 {
	thread := windows.CurrentThread()
	var creation, exit, kernel, user windows.Filetime
	if ok, _, _ := getThreadTimes.Call(uintptr(thread), uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok == 0 {
		return nil
	}
	return new((filetime(kernel) + filetime(user)) / 10_000)
}

// threadWrites is unknown: Windows does not count a thread's writes.
func threadWrites() *uint64 { return nil }
