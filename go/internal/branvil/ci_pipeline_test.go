package branvil

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/runner/ci"
)

const testJob = "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\n"

// parseJobs is the jobs of a pipeline, or why it is invalid.
func parseJobs(text string) ([]ci.JobDef, string) {
	p, why := parsePipeline(text)
	if p == nil {
		return nil, why
	}
	return p.jobs, ""
}

// tomlStrings is a TOML array of the strings.
func tomlStrings(items ...string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		text, _ := json.Marshal(item)
		quoted[i] = string(text)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func refused(t *testing.T, text string) string {
	t.Helper()
	_, why := parseJobs(text)
	if why == "" {
		t.Errorf("accepted %q", text)
	}
	return why
}

func accepted(t *testing.T, text string) []ci.JobDef {
	t.Helper()
	jobs, why := parseJobs(text)
	if why != "" {
		t.Fatalf("refused %q: %s", text, why)
	}
	return jobs
}

func TestJUnitMustBeOneExplicitFileInAJobsArtifacts(t *testing.T) {
	t.Parallel()
	report := "name='results', paths=['target/junit.xml'], junit='target/junit.xml'"
	jobs := accepted(t, testJob+"artifacts=[{"+report+"}]")
	if *jobs[0].Artifacts[0].JUnit != "target/junit.xml" {
		t.Errorf("junit %v", jobs[0].Artifacts[0].JUnit)
	}
	for _, artifacts := range []string{
		"{name='results', paths=['target/junit.xml'], junit='other.xml'}",
		"{name='results', paths=['target/'], junit='target/'}",
		"{" + report + "},{" + strings.ReplaceAll(report, "results", "second") + "}",
	} {
		refused(t, testJob+"artifacts=["+artifacts+"]")
	}
}

func TestPathsAreOptionalBoundedRelativeGitGlobsWithoutMagic(t *testing.T) {
	t.Parallel()
	if jobs := accepted(t, testJob); len(jobs[0].Paths) != 0 {
		t.Errorf("paths %v", jobs[0].Paths)
	}
	paths := []string{"src/**", "tests/*.rs", "go.sum", "go.mod*", "-file", "a b/**"}
	if jobs := accepted(t, testJob+"paths="+tomlStrings(paths...)); !slices.Equal(jobs[0].Paths, paths) {
		t.Errorf("paths %v", jobs[0].Paths)
	}
	for _, path := range []string{"", "/root", "../x", "a/../x", "a//b", "a/./b", "a\\b", ":(glob)src/**", "a:b", "\x00"} {
		refused(t, testJob+"paths="+tomlStrings(path))
	}
	many := slices.Repeat([]string{"x"}, maxPaths)
	accepted(t, testJob+"paths="+tomlStrings(many...))
	refused(t, testJob+"paths="+tomlStrings(append(many, "x")...))
}

func TestThePipelineAcceptsTheMaximumTimeout(t *testing.T) {
	t.Parallel()
	jobs := accepted(t, "[[jobs]]\nname = \"test\"\nimage = \"alpine\"\ncommands = [\"true\"]\ntimeout_secs = 86400\n")
	if *jobs[0].TimeoutSecs != 86_400 {
		t.Errorf("timeout %d", *jobs[0].TimeoutSecs)
	}
}

func TestTmpfsSizeIsOptionalAndBoundedPerJob(t *testing.T) {
	t.Parallel()
	pipeline := "[[jobs]]\nname='disk'\nimage='alpine'\ncommands=['true']\n" +
		"[[jobs]]\nname='ram'\nimage='alpine'\ncommands=['true']\n"
	for _, job := range accepted(t, pipeline) {
		if job.TmpfsMiB != nil {
			t.Errorf("tmpfs of %s", job.Name)
		}
	}
	for _, size := range []uint32{1, 2048, maxTmpfsMiB} {
		jobs := accepted(t, fmt.Sprintf("%stmpfs_mib = %d", pipeline, size))
		if jobs[0].TmpfsMiB != nil || *jobs[1].TmpfsMiB != size {
			t.Errorf("%d: %v %v", size, jobs[0].TmpfsMiB, jobs[1].TmpfsMiB)
		}
	}
	for _, size := range []string{"0", "4097"} {
		if why := refused(t, pipeline+"tmpfs_mib = "+size); why != "Job ram: tmpfs_mib must be between 1 and 4096." {
			t.Errorf("%s: %s", size, why)
		}
	}
	for _, value := range []string{"-1", "1.5", "\"2048\"", "4294967296"} {
		if why := refused(t, pipeline+"tmpfs_mib = "+value); !strings.Contains(why, "tmpfs_mib") {
			t.Errorf("%s: %s", value, why)
		}
	}
}

func TestRAMWorkspacePathsAreDistinctLocalDirectories(t *testing.T) {
	t.Parallel()
	pipeline := "[[jobs]]\nname='demo'\nimage='alpine'\ncommands=['true']\n"
	if accepted(t, pipeline)[0].RAMWorkspace != nil {
		t.Error("a RAM workspace without one")
	}
	job := accepted(t, pipeline+"tmpfs_mib = 2048\nram_workspace = { paths = ['out/cache/', 'out/logs'], max_mib = 4608 }")[0]
	if *job.TmpfsMiB != 2048 || !slices.Equal(job.RAMWorkspace.Paths, []string{"out/cache/", "out/logs"}) {
		t.Errorf("job %+v", job)
	}
	for _, c := range []struct {
		paths string
		size  int
	}{
		{"[]", 1}, {"['/work/out']", 1}, {"['../out']", 1}, {"['out/../build']", 1}, {"['out//build']", 1},
		{"['.git/objects']", 1}, {"['out', 'out/']", 1}, {"['a/b', 'a']", 1}, {"['a', 'a/b']", 1},
		{"['out']", 0}, {"['out']", 65_537},
	} {
		refused(t, fmt.Sprintf("%sram_workspace = { paths = %s, max_mib = %d }", pipeline, c.paths, c.size))
	}
	accepted(t, pipeline+"ram_workspace = { paths = ['out'], max_mib = 65536 }")
}

func TestEverythingUnknownOrOutOfRangeIsRefused(t *testing.T) {
	t.Parallel()
	job := func(extra string) string {
		return "[[jobs]]\nname = \"t\"\nimage = \"alpine\"\ncommands = [\"true\"]\n" + extra
	}
	for _, text := range []string{
		"",
		"version = 2\n[[jobs]]\nname=\"t\"\nimage=\"a\"\ncommands=[\"x\"]",
		job("privileged = true\n"),
		job("timeout_secs = 0\n"),
		job("timeout_secs = 86401\n"),
		job("artifacts = [{name = \"r\", paths = [\"../etc\"]}]\n"),
		job("artifacts = [{name = \"r\", paths = [\"/etc\"]}]\n"),
		job("artifacts = [{name = \"a/b\", paths = [\"x\"]}]\n"),
		job("cache = {paths = []}\n"),
		"[[jobs]]\nname=\"t\"\nimage=\"-x\"\ncommands=[\"x\"]",
		"[[jobs]]\nname=\"t\"\nimage=\"a\"\ncommands=[]",
		"[[jobs]]\nname=\"t\"\nimage=\"a\"\ncommands=[\"x\"]\n[[jobs]]\nname=\"T\"\nimage=\"a\"\ncommands=[\"x\"]",
		"[[jobs]]\nname=\"pipeline\"\nimage=\"a\"\ncommands=[\"x\"]",
	} {
		refused(t, text)
	}
	accepted(t, job("artifacts = [{name = \"r\", paths = [\"out/\"]}]\ncache = {paths = [\"target\"], key_files = [\"go.sum\"]}\n"))
}

func TestTheRunnersSettingsAreRefusedWithTheReason(t *testing.T) {
	t.Parallel()
	for _, extra := range []string{"cpus = 1\n", "memory_mib = 1024\n", "cpus = 2\nmemory_mib = 512\n"} {
		why := refused(t, "[[jobs]]\nname = \"t\"\nimage = \"alpine\"\ncommands = [\"true\"]\n"+extra)
		if why != "Job t: cpus and memory_mib are not pipeline settings: every job runs with the CPUs and memory set for the runner (Settings → Machines)." {
			t.Errorf("%q: %s", extra, why)
		}
	}
}

func TestAnImageIsNamedByItsTagOnly(t *testing.T) {
	t.Parallel()
	const digest = "sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8"
	why := refused(t, "[[jobs]]\nname = \"t\"\nimage = \"docker.io/library/alpine@"+digest+"\"\ncommands = [\"true\"]\n")
	if !strings.Contains(why, "without a digest") {
		t.Errorf("%s", why)
	}
	for image, valid := range map[string]bool{
		"alpine": true, "docker.io/library/alpine:3.22": true, "registry:5000/a/b:1": true,
		"alpine@" + digest: false, "alpine:3@" + digest: false, "alpine latest": false, "--privileged": false, "": false,
	} {
		if ci.ValidImage(image) != valid {
			t.Errorf("%q valid: %v", image, !valid)
		}
	}
	if !ci.ValidDigest(digest) || ci.ValidDigest("sha256:abc") || ci.ValidDigest(strings.ReplaceAll(digest, "sha256", "sha512")) {
		t.Error("digests")
	}
}

// TestRequiredAndPostMergeAreOptionalBooleansThatLeaveTheJobAlone covers
// required and post_merge alike: booleans only, kept out of the job
// definition.
func TestRequiredAndPostMergeAreOptionalBooleansThatLeaveTheJobAlone(t *testing.T) {
	t.Parallel()
	plain := accepted(t, testJob)
	parse := func(extra string) *parsedPipeline {
		t.Helper()
		p, why := parsePipeline(testJob + extra)
		if p == nil {
			t.Fatalf("%q: %s", extra, why)
		}
		if !sameJSON(p.jobs, plain) {
			t.Errorf("%q changed the job: %+v", extra, p.jobs)
		}
		return p
	}
	if p := parse(""); len(p.required) != 0 || !maps.Equal(p.postMerge, map[string]bool{"test": false}) {
		t.Errorf("defaults %v %v", p.required, p.postMerge)
	}
	for _, value := range []bool{true, false} {
		p := parse(fmt.Sprintf("required=%v\n", value))
		if want := map[bool][]string{true: {"test"}, false: {}}[value]; !slices.Equal(p.required, want) {
			t.Errorf("required=%v: %v", value, p.required)
		}
		p = parse(fmt.Sprintf("post_merge=%v\n", value))
		if len(p.required) != 0 || !maps.Equal(p.postMerge, map[string]bool{"test": value}) {
			t.Errorf("post_merge=%v: %v %v", value, p.required, p.postMerge)
		}
	}
	for _, key := range []string{"required", "post_merge"} {
		for _, value := range []string{"'yes'", "1"} {
			if why := refused(t, testJob+key+"="+value+"\n"); !strings.Contains(why, key) {
				t.Errorf("%s=%s: %s", key, value, why)
			}
		}
	}
	if why := refused(t, testJob+"required=true\npost_merge=true\n"); !strings.HasPrefix(why, "Job test: required and post_merge") {
		t.Errorf("%s", why)
	}
	if p := parse("required=true\npost_merge=false\n"); !slices.Equal(p.required, []string{"test"}) {
		t.Errorf("required %v", p.required)
	}
}

func TestVerifiedSHARejectsNonBooleanValues(t *testing.T) {
	t.Parallel()
	refused(t, testJob+"verified_sha='yes'\n")
}

func TestAJobNamesTheOSItRunsOn(t *testing.T) {
	t.Parallel()
	const job = "[[jobs]]\nname='test'\nimage='app'\ncommands=['true']\n"
	for text, want := range map[string]string{"": "", "os = 'linux'": "", "os = 'macos'": ci.MacOS, "os = 'windows'": "windows"} {
		if got := accepted(t, job+text)[0].OS; got != want {
			t.Errorf("%s: %q", text, got)
		}
	}
	for text, want := range map[string]string{
		"os = 'windows'\nram_workspace = { paths = ['out'], max_mib = 128 }": "Job test: tmpfs_mib and ram_workspace are only for os linux.",
		"os = 'plan9'":                 "Job test: os must be linux, macos or windows.",
		"os = 'macos'\ntmpfs_mib = 64": "Job test: tmpfs_mib and ram_workspace are only for os linux.",
	} {
		if why := refused(t, job+text); why != want {
			t.Errorf("%s: %s", text, why)
		}
	}
}
