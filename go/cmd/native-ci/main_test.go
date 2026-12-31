package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestNewClientTestsRunUnlessTheirSuiteIsPortable(t *testing.T) {
	p := pkg{Dir: t.TempDir(), ImportPath: "guildbotics/go/internal/base"}
	for name, source := range map[string]string{
		"new_test.go": "func TestIndirect(t *testing.T) { helper(t) }",
		"json_test.go": `
func TestPortable(t *testing.T) {}
func TestPlatform(t *testing.T) { check(runtime.GOOS) }
func TestPath(t *testing.T) { check(filepath.Separator) }`,
		"new_windows_test.go": `
func TestNative(t *testing.T) {}
func TestRealDeviceSession(t *testing.T) {}`,
	} {
		if err := os.WriteFile(filepath.Join(p.Dir, name), []byte("package base\n"+source), 0600); err != nil {
			t.Fatal(err)
		}
		p.TestGoFiles = append(p.TestGoFiles, name)
	}
	hub := p.tests(false, []string{"TestIndirect"})
	slices.Sort(hub)
	if !slices.Equal(hub, []string{"TestIndirect", "TestNative"}) {
		t.Fatal(hub)
	}
	got := p.tests(true, nil)
	slices.Sort(got)
	if !slices.Equal(got, []string{"TestIndirect", "TestNative", "TestPath", "TestPlatform"}) {
		t.Fatal(got)
	}
}

// Exercise both build selections on Branvil without running foreign binaries.
func TestNativePlans(t *testing.T) {
	for _, c := range []struct{ target, arch, hostOnly, shared string }{
		{"windows", "amd64", "client.TestWindowsReplacesARunningImage", "environment.TestHostCredentialRootsCannotBeExposedByRuntimeMounts"},
		{"darwin", "arm64", "config/keychain.TestMacOSLockedStatusIsLockedAndOthersUnavailable", "base.TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName"},
	} {
		cmd := exec.Command("go", listArgs(c.target)...)
		cmd.Dir = "../../.."
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(), "GOOS="+c.target, "GOARCH="+c.arch, "CGO_ENABLED=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", c.target, err)
		}
		p := selectTests(c.target, out)
		t.Logf("%s: %d static packages, %d test packages, %d tests", c.target, len(p.checks), len(p.packages), len(p.names))
		const prefix = "guildbotics/go/internal/"
		if c.target == "windows" {
			for _, test := range []string{
				"client.TestInstallOnlyDeletesListedDesktopCopiesAfterConfirmation",
				"client.TestLeaveClearsMachineKeysAndRunnerCacheOffline",
				"client.TestMacRunnerEnrollmentAndRemoval",
				"client.TestMacRunnerAcceptsMemberRun",
			} {
				if p.pending[prefix+test] {
					t.Errorf("selected a test that skips Windows: %s", test)
				}
			}
			for _, test := range []string{
				"client.TestCallerPathAcceptsMissingDestinationsButRejectsAFileAsParent",
				"client.TestTicketAttachmentRoundTripAndMemoryRedaction",
				"client.TestAClaimedRunRunsTheOfferedPlanAndReturnsItsFiles",
				"workspace.TestTheWorkspaceFilesAreWrittenAsTheFixtureHasThem",
				"environment.TestAPrivateRunCwdMountsOnlyItsOwnDirectory",
			} {
				if !p.pending[prefix+test] {
					t.Errorf("missing Windows contract %s", test)
				}
			}
		}
		if !p.pending[prefix+c.hostOnly] || !p.pending[prefix+c.shared] || slices.Contains(p.packages, prefix+"wire") || slices.Contains(p.names, "TestRealDeviceOwnerExitStopsTheVM") {
			t.Errorf("%s: %v", c.target, p.pending)
		}
		if slices.Contains(p.checks, prefix+"config/keychain") != (c.target == "darwin") || slices.Contains(p.checks, prefix+"wire") {
			t.Errorf("%s: %v", c.target, p.checks)
		}
	}
}

// The report tells tests that passed from those that were skipped or failed,
// and the command fails with go test.
func TestReportTellsTheResultOfEveryTest(t *testing.T) {
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod": "module example.com/demo\n\ngo 1.24\n",
		"demo_test.go": `package demo

import "testing"

func TestPasses(t *testing.T) {}
func TestSkips(t *testing.T)  { t.Skip("not here") }
func TestFails(t *testing.T)  { t.Run("part", func(t *testing.T) { t.Error("broken") }) }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	if code := report("out/junit.xml", []string{"-count=1", "./..."}); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	data, err := os.ReadFile("out/junit.xml")
	if err != nil {
		t.Fatal(err)
	}
	const want = `<testsuite><testcase classname="example.com/demo" name="TestPasses"></testcase>` +
		`<testcase classname="example.com/demo" name="TestSkips"><skipped></skipped></testcase>` +
		`<testcase classname="example.com/demo" name="TestFails"><failure></failure></testcase>` +
		`<testcase classname="example.com/demo" name="TestFails/part"><failure></failure></testcase></testsuite>`
	if string(data) != want {
		t.Errorf("report %s", data)
	}
}
