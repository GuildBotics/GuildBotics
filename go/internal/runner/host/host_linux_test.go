package host

import (
	"math"
	"testing"
)

// cgroups are Linux's alone, as the CPUs they limit.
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
