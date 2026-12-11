package host

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/runner/ci"
)

func TestLinuxUsesAvailableIncludingReclaimableMemory(t *testing.T) {
	for _, c := range []struct {
		text             string
		total, available uint64
		ok               bool
	}{
		{"MemTotal: 4096 kB\nMemFree: 512 kB\nMemAvailable: 2048 kB", 4, 2, true},
		{"MemTotal: 4096 kB\nMemFree: 512 kB", 0, 0, false},
		{"MemTotal: 4096 kB\nMemAvailable: 1 MB", 0, 0, false},
		{"MemTotal: 4096 kB\nMemAvailable: 0 kB", 4, 0, true},
	} {
		total, available, ok := parseMeminfo(c.text)
		if ok != c.ok || (ok && (total != c.total || available != c.available)) {
			t.Errorf("parseMeminfo(%q) = %d, %d, %v; want %d, %d, %v",
				c.text, total, available, ok, c.total, c.available, c.ok)
		}
	}
}

func TestMacOSProcessCPUTimeUsesTheHostTimebase(t *testing.T) {
	for _, c := range []struct {
		user, system uint64
		numer, denom uint32
		want         uint64
		known        bool
	}{
		{180_000_000, 60_000_000, 125, 3, 10_000, true},
		{700_000, 500_000, 1, 1, 1, true},
		{1, 0, 125, 0, 0, false},
	} {
		got := machCPUMs(c.user, c.system, c.numer, c.denom)
		if (got != nil) != c.known || (got != nil && *got != c.want) {
			t.Errorf("machCPUMs(%d, %d, %d, %d) = %v; want %d (known %v)",
				c.user, c.system, c.numer, c.denom, got, c.want, c.known)
		}
	}
}

func TestSplitsRAMCacheWritesFromCumulativeCommandCounters(t *testing.T) {
	// The host's CPU load is not under test; it stays unknown.
	meter := startCommandMeter(func() (cpuTicks, bool) { return cpuTicks{}, false })
	process := func(writes, cpu, rss uint64) Process {
		return Process{WriteBytes: &writes, CPUMs: &cpu, RSSKiB: &rss}
	}
	meter.Sample(process(1024, 70, 3000), false)
	meter.Sample(process(4096, 100, 4000), true)
	meter.Sample(process(8192, 120, 3900), true)
	meter.Sample(Process{}, true)

	var resources ci.AttemptResources
	resources.Save.AddUsage(new(uint64(512)), new(uint64(5)))
	if peak := meter.Finish(&resources); peak == nil || *peak != 4000 {
		t.Fatalf("peak %v, want 4000", peak)
	}
	for _, c := range []struct {
		name string
		got  *uint64
		want uint64
	}{
		{"commands writes", resources.Commands.DiskWriteBytes, 4096},
		{"commands CPU", resources.Commands.CPUTimeMs, 100},
		{"save writes", resources.Save.DiskWriteBytes, 4608},
		{"save CPU", resources.Save.CPUTimeMs, 25},
	} {
		if c.got == nil || *c.got != c.want {
			t.Errorf("%s = %v, want %d", c.name, c.got, c.want)
		}
	}
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinuxProcessCountersReadPastTheExecutableName(t *testing.T) {
	root := t.TempDir()
	// utime 300, stime 100, cutime 40, cstime 60 after a name holding ") ".
	writeFiles(t, root, map[string]string{
		"proc/42/stat":   "42 (job) 1 2 3) S 1 42 42 0 -1 4194560 100 0 0 0 300 100 40 60 20 0 1 0\n",
		"proc/42/status": "Name:\tjob\nVmRSS:\t   2048 kB\n",
		"proc/7/stat":    "7 (sh) S 1 7 7 0 -1 4194560 100 0 0 0 1 0 0 0 20 0 1 0\n",
	})
	got := procProcess(root, 42, 100)
	if got.CPUMs == nil || *got.CPUMs != 5000 || got.RSSKiB == nil || *got.RSSKiB != 2048 || got.WriteBytes != nil {
		t.Fatalf("process 42 = %+v, want 5000 ms, 2048 KiB and unknown writes", got)
	}
	writeFiles(t, root, map[string]string{"proc/42/io": "rchar: 1\nwrite_bytes: 8192\ncancelled_write_bytes: 0\n"})
	if got := procProcess(root, 42, 100).WriteBytes; got == nil || *got != 8192 {
		t.Fatalf("writes %v, want 8192", got)
	}
	if got := procProcess(root, 7, 0); got.CPUMs != nil || got.RSSKiB != nil {
		t.Fatalf("process 7 without a clock tick or status = %+v, want unknown", got)
	}
}

func TestLogicalCPUsHonourTheCgroupCPULimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  uint64
	}{
		{"cgroup v2, smallest limit on the way to the root", map[string]string{
			"proc/self/cgroup":                        "0::/ci/job\n",
			"sys/fs/cgroup/ci/job/cgroup.controllers": "cpu memory\n",
			"sys/fs/cgroup/ci/job/cpu.max":            "max 100000\n",
			"sys/fs/cgroup/ci/cpu.max":                "250000 100000\n",
			"sys/fs/cgroup/cpu.max":                   "800000 100000\n",
		}, 2},
		{"cgroup v2 without a limit", map[string]string{
			"proc/self/cgroup":                 "0::/\n",
			"sys/fs/cgroup/cgroup.controllers": "cpu\n",
		}, math.MaxUint64},
		{"cgroup v1 named after its controllers, over v2", map[string]string{
			"proc/self/cgroup": "0::/other\n4:cpu,cpuacct:/runner\n1:name=systemd:/x\n",
			"sys/fs/cgroup/cpu,cpuacct/runner/cpu.cfs_quota_us":  "300000\n",
			"sys/fs/cgroup/cpu,cpuacct/runner/cpu.cfs_period_us": "100000\n",
			"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us":         "-1\n",
			"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us":        "100000\n",
		}, 3},
		{"cgroup v1 bind-mounted from mountinfo", map[string]string{
			"proc/self/cgroup": "3:cpu:/pod/runner\n",
			"proc/self/mountinfo": "20 1 0:5 / /proc rw - proc proc rw\n" +
				"30 1 0:26 /pod /mnt/cpu ro,nosuid master:9 - cgroup cgroup rw,cpu\n",
			"mnt/cpu/runner/cpu.cfs_quota_us":  "150000\n",
			"mnt/cpu/runner/cpu.cfs_period_us": "100000\n",
		}, 1},
	} {
		root := t.TempDir()
		writeFiles(t, root, c.files)
		if got := cgroupCPUQuota(root); got != c.want {
			t.Errorf("%s: quota %d, want %d", c.name, got, c.want)
		}
	}
}
