package host

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The Linux counters are read under a root directory, "/" on the host, so
// tests read fixture files.

// lineValue is the rest of the first line of text that starts with prefix.
func lineValue(text, prefix string) (string, bool) {
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), prefix); ok {
			return value, true
		}
	}
	return "", false
}

func readText(path string) (string, bool) {
	data, err := os.ReadFile(path)
	return string(data), err == nil
}

// parseMeminfo is MemTotal and MemAvailable of /proc/meminfo in MiB, each
// of which must read "<n> kB".
func parseMeminfo(text string) (total, available uint64, ok bool) {
	read := func(name string) (uint64, bool) {
		value, found := lineValue(text, name)
		fields := strings.Fields(value)
		if !found || len(fields) != 2 || fields[1] != "kB" {
			return 0, false
		}
		kib, err := strconv.ParseUint(fields[0], 10, 64)
		return kib / 1024, err == nil
	}
	if total, ok = read("MemTotal:"); !ok {
		return 0, 0, false
	}
	available, ok = read("MemAvailable:")
	return total, available, ok
}

// procProcess samples /proc/<pid>; hz is the kernel's clock ticks per
// second, zero when unknown.
func procProcess(root string, pid uint32, hz uint64) Process {
	dir := filepath.Join(root, "proc", strconv.FormatUint(uint64(pid), 10))
	return Process{
		WriteBytes: procWrites(filepath.Join(dir, "io")),
		CPUMs:      procCPUMs(filepath.Join(dir, "stat"), hz),
		RSSKiB:     procRSSKiB(filepath.Join(dir, "status")),
	}
}

// procCPUMs is utime, stime, cutime and cstime of a stat file: the CPU time
// of the process and of the children it already reaped, which no longer
// appear in the sampled tree.
func procCPUMs(path string, hz uint64) *uint64 {
	stat, ok := readText(path)
	// The executable name is parenthesized and can contain spaces or ')'.
	end := strings.LastIndexByte(stat, ')')
	if !ok || end < 0 || hz == 0 {
		return nil
	}
	fields := strings.Fields(stat[end+1:])
	fields = fields[min(11, len(fields)):]
	var ticks uint64
	for _, field := range fields[:min(4, len(fields))] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil || ticks > math.MaxUint64-value {
			return nil
		}
		ticks += value
	}
	ms := ticks * 1000
	if ticks > math.MaxUint64/1000 {
		ms = math.MaxUint64
	}
	return new(ms / hz)
}

func procRSSKiB(path string) *uint64 {
	status, ok := readText(path)
	value, found := lineValue(status, "VmRSS:")
	fields := strings.Fields(value)
	if !ok || !found || len(fields) == 0 {
		return nil
	}
	return parseCount(fields[0])
}

// procWrites is the write_bytes of an io file: what the process or thread
// caused to be written to storage.
func procWrites(path string) *uint64 {
	text, ok := readText(path)
	value, found := lineValue(text, "write_bytes: ")
	if !ok || !found {
		return nil
	}
	return parseCount(value)
}

func parseCount(text string) *uint64 {
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return nil
	}
	return &value
}
