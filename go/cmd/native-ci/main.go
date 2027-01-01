// Command native-ci runs the checks that need the runner's host OS and writes
// the JUnit report of its tests to the file it is given. `native-ci report
// <file> <arguments>` is `go test` with such a report.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Host-only tests are automatic. These contracts must be present even if
// build tags change or a test is moved to a different file.
const windows = `
TestWindowsSSHEnrollment
TestWindowsForwardSetup
TestRunnerMachineEnrollmentRotatesCredentials
TestWindowsServerRootsAndSleep
TestWindowsHubUpdateStatus
TestWindowsHubExchange
TestWorkspaceStorage
TestWorkspaceCLIRegistersADirectoryOnceInAnyCase
TestBothCasesOfADirectoryMoveToAnotherHub
TestAMoveRemovesAnyCloneAndTouchesNoOtherWorkspace
TestCLIOpenGuidesRecoveryOfTheLocalHub
TestWindowsInterruptedPush
TestWindowsClientBuildCancellation
TestAnOwnerRunsACommandInItsOwnEnvironmentAndReadsItsOutput
TestGitPublishIsBranchOnlyAndKeepsUnstagedWork
TestSmartHTTPCloneFetchAndPushRequireTheMembersToken
TestProtectedBranchesAndInternalRefsRefusePushes
TestStartupRemovesStaleGitLocks
TestRestoreReceivedBackupStartsAHubElsewhere
TestMemberFetchKeepsPublishedRefsBeyondMaxPath
TestHubBuildsOnlyTheClientsOtherMachinesUse
TestServerBuildsAClientInAnotherProcess
TestTheRunnerHostServesTheHubsClientRelease
TestWindowsInstallUsesUserprofileAndUpdatesUserPathOnce
TestWindowsReplacesARunningImage
TestWindowsTaskReplacementAndSupervisorExecute
TestWindowsZonesAreToldByTheirIANANames
TestRelocatedClientInstallsEmbeddedSkillsAndHasOnlyClientCommands
`

// New client test files run by default. These suites cover shared formats,
// protocols, calculations and stand-ins that Branvil already exercises.
const portable = `
base/i18n base/json base/service base/shell base/timefmt base/url base/utf8lossy
cli/commands client/connect config/catalog config/debug config/golden config/pyliteral
config/resolvedguest config/team config/yaml config/agentenvironment
config/keychain/credentialmanager config/keychain/secretservice
environment/cancellation environment/guest_path environment/guestprocess
environment/image_sweep environment/image environment/language environment/settle
loopbackauth/codes loopbackauth/consent loopbackauth/origin loopbackauth/routes loopbackauth/secret loopbackauth/session
member/command member/output observability/activity observability/boundaries
observability/diagnostics observability/health observability/reader observability/resolution
observability/run_index observability/streams observability/trace
protocol/auth protocol/command protocol/endpoint protocol/member
protocol/memberrun/relay_flush protocol/memberrun/relay protocol/memberrun/wire
runner/ci/api runner/ci/config runner/ci/images runner/ci/queue
runner/executor/images runner/host/host runner/images
vm/exec vm/image vm/job vm/mount vm/network vm/sigchld_other wire/golden wire/wire
`

// These tests require Unix semantics or external fixtures and explicitly
// skip Windows. Keep skips fatal for every selected top-level test.
const unsupported = `
TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName
TestInstallOnlyDeletesListedDesktopCopiesAfterConfirmation
TestInstallRefusesCleanupThroughRecordsLinkedElsewhere
TestEnrollNamesTheApprovedRoles
TestMacRunnerEnrollmentAndRemoval
TestMacRunnerAcceptsMemberRun
TestLeaveClearsMachineKeysAndRunnerCacheOffline
TestAFailedApplyPutsBackWhatItHadWritten
TestInterruptedAlertSavePreservesDismissedState
TestExistingRecordEndpointsMatchProductionGolden
TestAMemberProcessInheritsHomeTimeZoneAndLanguageWithExplicitOverrides
TestCredentialsEnterOnStdinAndLeaveOnlyAsRegularUnlinkedFiles
`

const darwin = `
TestCLIOpenGuidesRecoveryOfTheLocalHub
TestChildrenEndingWhileTheSdkInstallsItsSigchldHandlerLeaveTheProcessRunning
TestChildrenEndingBeforeTheWatchLooksLeaveTheProcessRunning
TestConfigMemberAvatarReplacesItsFileAndRequiresOwnerOrSession
TestClientUpdatesForTheNativePlatformAndResumes
TestAResolvedPathFollowsTheLinksOfItsExistingAncestors
TestAnAreaRefusesEveryLinkBelowIt
TestAnAreaMayItselfBeALink
TestANameIsAbsolutePlainAndClimbsNowhere
TestCanonicalizeResolvesLinksAsTheOSSpellsThem
TestAnotherProcessObservesTheSameLock
TestHostCredentialRootsCannotBeExposedByRuntimeMounts
TestRuntimeMountsAcceptPreciseFilesUnderDeniedAncestorsButNeverLinks
TestDeviceDeclarationPrecedesSnapshot
TestTheMachineIsNamedAfterItsHostOnce
TestAMicroVMsMetricsAreItsHostUsage
TestMacOSLockedStatusIsLockedAndOthersUnavailable
TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName
TestAnUnreadableAncestorOrFileStopsBeforeWriting
TestProtectedRootsIncludeCredentialAliasesAndRegisteredWorkspaces
TestSnapshotOfAnotherDiskLayoutNeedsRebuilding
TestASnapshotBootsOnlyOnItsOneRawLayer
TestABackupRefusesTheDataDirectoryInAnotherSpelling
TestAMoveTellsAnOverlapFromASeparateDirectoryInAnotherSpelling
`

type pkg struct {
	Deps                                                         []string
	ImportPath, Dir                                              string
	Module                                                       *struct{ Main bool }
	GoFiles, CgoFiles, TestGoFiles, XTestGoFiles, IgnoredGoFiles []string
	Imports, TestImports, XTestImports                           []string
}

func linuxFile(dir, name string) bool {
	linux := build.Default
	linux.GOOS = "linux"
	ok, err := linux.MatchFile(dir, name)
	if err != nil {
		log.Fatal(err)
	}
	return ok
}

// Check SDK bindings, different source sets (including omitted Linux files),
// and shared sources using platform constants or system calls.
func (p pkg) native() bool {
	if len(p.CgoFiles) > 0 {
		return true
	}
	for _, imp := range slices.Concat(p.Imports, p.TestImports, p.XTestImports) {
		switch imp {
		case "runtime", "syscall", "golang.org/x/sys/unix":
			return true
		}
	}
	for _, name := range slices.Concat(p.GoFiles, p.TestGoFiles, p.XTestGoFiles) {
		if !linuxFile(p.Dir, name) {
			return true
		}
	}
	for _, name := range p.IgnoredGoFiles {
		if linuxFile(p.Dir, name) {
			return true
		}
	}
	return false
}

// A platform assertion in a shared suite takes precedence over its classification.
func platformTest(f *ast.FuncDecl) bool {
	for selector := range ast.Preorder(f) {
		if s, ok := selector.(*ast.SelectorExpr); ok {
			switch s.Sel.Name {
			case "GOOS", "Separator", "ListSeparator", "PathSeparator", "PathListSeparator":
				return true
			}
		}
	}
	return false
}

func (p pkg) tests(clientPackage bool, required []string) []string {
	var tests []string
	portableFiles, unavailable := strings.Fields(portable), strings.Fields(unsupported)
	for _, name := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			log.Fatal(err)
		}
		native := !linuxFile(p.Dir, name)
		suite := strings.TrimPrefix(p.ImportPath, "guildbotics/go/internal/") + "/" + strings.TrimSuffix(name, "_test.go")
		shared := slices.Contains(portableFiles, suite)
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Recv != nil {
				continue
			}
			n := f.Name.Name
			if !strings.HasPrefix(n, "Test") || n == "TestMain" || strings.HasPrefix(n, "TestRealDevice") {
				continue
			}
			client := clientPackage && !slices.Contains(unavailable, n) && (!shared || platformTest(f))
			if native || slices.Contains(required, n) || client {
				tests = append(tests, n)
			}
		}
	}
	return tests
}

func goCommand(args ...string) []byte {
	cmd := exec.Command("go", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		os.Stdout.Write(out)
		log.Fatal(args, err)
	}
	return out
}

type plan struct {
	checks, packages, names []string
	pending                 map[string]bool
}

func selectTests(target string, listing []byte) plan {
	required := strings.Fields(map[string]string{"windows": windows, "darwin": darwin}[target])
	result := plan{pending: map[string]bool{}}
	var packages []pkg
	client := map[string]bool{}
	dec := json.NewDecoder(bytes.NewReader(listing))
	for dec.More() {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			log.Fatal(err)
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		packages = append(packages, p)
		if p.ImportPath == "guildbotics/go/cmd/guildbotics-client" || p.ImportPath == "guildbotics/go/cmd/runner-supervisor" {
			client[p.ImportPath] = true
			for _, dep := range p.Deps {
				client[dep] = true
			}
		}
	}
	for _, p := range packages {
		if target == "darwin" && p.native() {
			result.checks = append(result.checks, p.ImportPath)
		}
		// The Hub adds only Windows-specific files and explicit contracts.
		tests := p.tests(target == "windows" && client[p.ImportPath], required)
		if len(tests) > 0 {
			result.packages = append(result.packages, p.ImportPath)
			result.names = append(result.names, tests...)
			for _, n := range tests {
				result.pending[p.ImportPath+"."+n] = true
			}
		}
	}
	for _, n := range required {
		if !slices.Contains(result.names, n) {
			log.Fatal("missing ", n)
		}
	}
	return result
}

func listArgs(target string) []string {
	switch target {
	case "darwin":
		return []string{"list", "-json", "./go/...", "."}
	case "windows":
		return []string{"list", "-deps", "-json", "./go/cmd/guildbotics-client", "./go/cmd/runner-supervisor", "./go/cmd/guildbotics", "./go/cmd/hub-accept"}
	default:
		panic(target)
	}
}

type testEvent struct{ Action, Package, Test, Output string }

// writeReport writes the results of the tests in events as JUnit. A test that
// started but never ended, as when its process died, failed.
func writeReport(file string, events []testEvent) error {
	type mark struct{}
	type testCase struct {
		Class   string `xml:"classname,attr"`
		Name    string `xml:"name,attr"`
		Failure *mark  `xml:"failure"`
		Skipped *mark  `xml:"skipped"`
	}
	type suite struct {
		XMLName xml.Name    `xml:"testsuite"`
		Cases   []*testCase `xml:"testcase"`
	}
	var report suite
	cases := map[[2]string]*testCase{}
	for _, event := range events {
		if event.Test == "" {
			continue
		}
		key := [2]string{event.Package, event.Test}
		c := cases[key]
		if c == nil {
			c = &testCase{Class: event.Package, Name: event.Test, Failure: &mark{}}
			cases[key], report.Cases = c, append(report.Cases, c)
		}
		switch event.Action {
		case "pass":
			c.Failure = nil
		case "skip":
			c.Failure, c.Skipped = nil, &mark{}
		}
	}
	data, err := xml.Marshal(report)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

// report runs go test with args, shows its output as it comes and writes the
// report to file. It returns the exit code of go test.
func report(file string, args []string) int {
	cmd := exec.Command("go", append([]string{"test", "-json"}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		log.Fatal(err)
	}
	var events []testEvent
	// go test without -v shows the output of a test only when it fails.
	shown := map[[2]string]*strings.Builder{}
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var event testEvent
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			fmt.Println(lines.Text())
			continue
		}
		key := [2]string{event.Package, event.Test}
		if event.Test == "" {
			fmt.Print(event.Output)
		} else if event.Output != "" {
			if shown[key] == nil {
				shown[key] = &strings.Builder{}
			}
			shown[key].WriteString(event.Output)
			event.Output = ""
		}
		switch event.Action {
		case "fail":
			if shown[key] != nil {
				fmt.Print(shown[key])
			}
			fallthrough
		case "pass", "skip":
			delete(shown, key)
		}
		events = append(events, event)
	}
	if err = lines.Err(); err != nil {
		log.Fatal(err)
	}
	// Tests that never ended.
	for _, output := range shown {
		fmt.Print(output)
	}
	failed := cmd.Wait()
	if err = writeReport(file, events); err != nil {
		log.Fatal(err)
	}
	if failed != nil {
		log.Print("go test: ", failed)
		return max(1, cmd.ProcessState.ExitCode())
	}
	return 0
}

func main() {
	if len(os.Args) > 2 && os.Args[1] == "report" {
		os.Exit(report(os.Args[2], os.Args[3:]))
	}
	if len(os.Args) != 2 {
		log.Fatal("native-ci <report file> | native-ci report <report file> <go test arguments>")
	}
	if !build.Default.CgoEnabled {
		log.Fatal("CGO_ENABLED=1")
	}
	p := selectTests(runtime.GOOS, goCommand(listArgs(runtime.GOOS)...))
	if runtime.GOOS == "darwin" {
		fmt.Println("Darwin static checks:", len(p.checks), p.checks)
		if len(p.checks) == 0 {
			log.Fatal("no Darwin packages")
		}
		goCommand(append([]string{"vet"}, p.checks...)...)
		goCommand(append([]string{"tool", "staticcheck"}, p.checks...)...)
	}
	pattern := "^(" + strings.Join(p.names, "|") + ")$"
	out := goCommand(append([]string{"test", "-json", "-vet=off", "-count=1", "-run", pattern}, p.packages...)...)
	dec := json.NewDecoder(bytes.NewReader(out))
	var events []testEvent
	for dec.More() {
		var event testEvent
		if err := dec.Decode(&event); err != nil {
			log.Fatal(err)
		}
		events = append(events, event)
		fmt.Print(event.Output)
		if event.Action == "pass" {
			delete(p.pending, event.Package+"."+event.Test)
		}
	}
	if len(p.pending) > 0 {
		log.Fatal("did not pass: ", p.pending)
	}
	if err := writeReport(os.Args[1], events); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%d packages, %d native tests passed\n", len(p.packages), len(p.names))
}
