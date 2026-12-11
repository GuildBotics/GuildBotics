package host

import (
	"errors"
	"io/fs"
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

// cgroupCPUQuota is the CPUs the process's cgroup allows, as Rust's
// available_parallelism reads it: the smallest whole limit on the way from
// the cgroup to the hierarchy's root, MaxUint64 when there is none.
func cgroupCPUQuota(root string) uint64 {
	text, ok := readText(filepath.Join(root, "proc/self/cgroup"))
	if !ok {
		return math.MaxUint64
	}
	var group string
	found, v1 := false, false
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) < 2 {
			continue
		}
		// The second field lists a v1 hierarchy's controllers and is empty for v2.
		lineV1 := fields[1] != ""
		if lineV1 && !isListed(fields[1], "cpu") {
			continue
		}
		// An already-found v1 trumps v2, since it names its controllers.
		if found && !lineV1 {
			continue
		}
		if len(fields) < 3 {
			found = false
			continue
		}
		group, found, v1 = strings.TrimPrefix(fields[2], "/"), true, lineV1
	}
	switch {
	case !found:
		return math.MaxUint64
	case v1:
		return cgroupV1Quota(root, group)
	default:
		return cgroupV2Quota(root, group)
	}
}

func isListed(list, name string) bool {
	for item := range strings.SplitSeq(list, ",") {
		if item == name {
			return true
		}
	}
	return false
}

// cgroupMount is the standard mount location of file-hierarchy(7).
const cgroupMount = "sys/fs/cgroup"

func cgroupV2Quota(root, group string) uint64 {
	mount := filepath.Join(root, cgroupMount)
	dir := filepath.Join(mount, group)
	// Skip a host whose cgroup is not cgroup2.
	if _, err := os.Stat(filepath.Join(dir, "cgroup.controllers")); errors.Is(err, fs.ErrNotExist) {
		return math.MaxUint64
	}
	return walkQuota(mount, dir, func(dir string) (string, string, bool) {
		text, ok := readText(filepath.Join(dir, "cpu.max"))
		first, _, _ := strings.Cut(text, "\n")
		fields := strings.Split(first, " ")
		if !ok || len(fields) < 2 {
			return "", "", false
		}
		return fields[0], fields[1], true
	})
}

func cgroupV1Quota(root, group string) uint64 {
	mounts := []func() (string, string, bool){
		func() (string, string, bool) { return filepath.Join(root, cgroupMount, "cpu"), group, true },
		func() (string, string, bool) { return filepath.Join(root, cgroupMount, "cpu,cpuacct"), group, true },
		// Read last: there can be many mount points.
		func() (string, string, bool) { return cgroupV1Mount(root, group) },
	}
	for _, mountOf := range mounts {
		mount, group, ok := mountOf()
		if !ok {
			continue
		}
		dir := filepath.Join(mount, group)
		// Skip a guessed mount that does not hold the cgroup.
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return walkQuota(mount, dir, func(dir string) (string, string, bool) {
			limit, limitOK := readText(filepath.Join(dir, "cpu.cfs_quota_us"))
			period, periodOK := readText(filepath.Join(dir, "cpu.cfs_period_us"))
			return strings.TrimSpace(limit), strings.TrimSpace(period), limitOK && periodOK
		})
	}
	return math.MaxUint64
}

// walkQuota is the smallest limit/period that read finds in dir and each
// of its parents up to mount.
func walkQuota(mount, dir string, read func(dir string) (limit, period string, ok bool)) uint64 {
	quota := uint64(math.MaxUint64)
	for {
		if rel, err := filepath.Rel(mount, dir); err != nil || !filepath.IsLocal(rel) {
			return quota
		}
		if limit, period, ok := read(dir); ok {
			l, limitErr := strconv.ParseUint(limit, 10, 64)
			p, periodErr := strconv.ParseUint(period, 10, 64)
			if limitErr == nil && periodErr == nil && p > 0 {
				quota = min(quota, l/p)
			}
		}
		if dir == mount {
			return quota
		}
		dir = filepath.Dir(dir)
	}
}

// cgroupV1Mount finds a cgroup v1 mount point with the cpu controller in
// /proc/self/mountinfo, and the group's path inside it when the mount is a
// bind mount of a subdirectory.
func cgroupV1Mount(root, group string) (string, string, bool) {
	text, ok := readText(filepath.Join(root, "proc/self/mountinfo"))
	if !ok {
		return "", "", false
	}
	for line := range strings.SplitSeq(text, "\n") {
		// The fields are ID, parent, device, root, mount point, options,
		// optional fields, "-", filesystem type, source and super options.
		items := strings.Split(strings.TrimSpace(line), " ")
		if len(items) < 8 {
			return "", "", false
		}
		subPath, mountPoint := items[3], items[4]
		options, filesystem := items[len(items)-1], items[len(items)-3]
		if filesystem != "cgroup" || !isListed(options, "cpu") {
			continue
		}
		sub, isAbs := strings.CutPrefix(subPath, "/")
		if !isAbs {
			return "", "", false
		}
		inner, ok := underPath(group, sub)
		if !ok {
			// A bind mount of a subdirectory without this cgroup.
			continue
		}
		return filepath.Join(root, mountPoint), inner, true
	}
	return "", "", false
}

// underPath is path relative to prefix when path is prefix or under it,
// comparing whole components.
func underPath(path, prefix string) (string, bool) {
	path, prefix = filepath.Clean("/"+path), filepath.Clean("/"+prefix)
	if path == prefix {
		return "", true
	}
	if prefix == "/" {
		return path[1:], true
	}
	rest, ok := strings.CutPrefix(path, prefix+"/")
	return rest, ok
}
