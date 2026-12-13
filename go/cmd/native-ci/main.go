// Command native-ci runs the checks that need a GitHub runner's host OS.
package main

import (
	"bytes"
	"encoding/json"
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

// Tests in host-only files are automatic. For shared files, name the
// contracts that exercise native implementations even without a build tag.
const both = `
TestANameIsAbsolutePlainAndClimbsNowhere
TestCanonicalizeResolvesLinksAsTheOSSpellsThem
TestAnotherProcessObservesTheSameLock
TestClientProtectsAllRegisteredWorkspaceStatesAndTheirAncestors
TestRuntimeMountsAcceptPreciseFilesUnderDeniedAncestorsButNeverLinks
TestDeviceSnapshotRefusalPrecedesFilesystemAndReadySnapshotExposesFilesystemProblem
TestTheMachineIsNamedAfterItsHostOnce
TestAMicroVMsMetricsAreItsHostUsage
`

const windows = `
TestWindowsInstallUsesUserprofileAndUpdatesUserPathOnce
TestWindowsReplacesARunningImage
TestWindowsTaskReplacementAndSupervisorExecute
TestWindowsZonesAreToldByTheirIANANames
TestRelocatedClientInstallsEmbeddedSkillsAndHasOnlyClientCommands
TestTheRootIsTheConfiguredOneOrUnderHome
TestASourceTreeIsRemovedOnlyOnceNoProcessHoldsIt
TestAHeldLockMakesTheNextHolderWaitUntilItIsReleased
TestAContenderReadsTheOwnerAfterTheReservedLockByte
TestAWriteReplacesTheFileWholeAndLeavesNothingBesideIt
TestFilesAreRenamedAndRemovedOnlyUnderTheHeldDirectory
TestACommandRunsWithOnlyItsOwnEnvironmentAndDirectory
TestALinkedWorktreeSelectsLikeARepositoryDirectory
TestTrackedFilesKeepTheirOnDiskSpelling
TestFirstExecutableOnPathIsReportedOnlyWhenItShadowsManaged
TestRetryFinishesAnInterruptedManagedSkillInstall
TestCleanupRemovesOnlyThisExecutablesOldImages
TestReplacementIsCompleteAndHashFailurePreservesTheExecutable
TestSecretsCommandsKeepValuesOutOfRecordsAndExportWithPrivatePermissions
TestSharedCommandFilesAreWrittenOnlyAsTheyRun
TestPathsCannotEscapeConfigAndIOErrorsAreNotContention
TestTwoStoresShareOneImmutableKeyAndPersistOnlyCiphertext
TestLocalViewKeepsWrittenSpellingAndDocumentDriveRelativeNames
TestGrantDocumentsLocalPathsOptionalFilesAndInvalidPopulation
TestWorkspaceFreeClientProtectsEverySensitiveHomeDirectory
TestRetriesReuseFilesOnlyAfterWritersAndReadersRelease
TestRunDirectoriesArePrivateUntilFinishedAndRejectLinks
TestACrashedProcessReleasesTheLeaseAndOrphansExpire
TestColonNamesFollowTheHostPlatform
TestWriteBackIsConfinedAndChecksEveryChangeFirst
TestWritesAndDeletesOnlyWhileTheOriginalsMatch
TestExportedFingerprintsKeepAClientWriteBackAtomicOnConflict
TestArtifactValidatesEntriesBeforeWriting
TestAnArchiveHoldsOnlyPlainNamesOfFilesAndDirectories
TestRecoverySkipsDamagedHistoryAndPreservesReadableSiblings
TestReturnedArchivesUnpackOnlyInsideTheirDirectory
TestArtifactsSkipLinksAndStayInsideTheWorkDirectory
TestAClosedImageCanBeFlushed
TestProcessesStartingTogetherGetTheSameIdentity
`

const darwin = `
TestMacOSLockedStatusIsLockedAndOthersUnavailable
TestTheOSLinksAtTheTopAreSpelledAsWhatTheyName
TestAnUnreadableAncestorOrFileStopsBeforeWriting
TestClientProtectsAliasTargetsForSensitiveAndRegisteredRoots
TestSnapshotOfAnotherDiskLayoutNeedsRebuilding
TestASnapshotBootsOnlyOnItsOneRawLayer
`

type pkg struct {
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

func (p pkg) tests(shared []string) []string {
	var tests []string
	for _, name := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			log.Fatal(err)
		}
		native := !linuxFile(p.Dir, name)
		for _, decl := range file.Decls {
			f, ok := decl.(*ast.FuncDecl)
			if !ok || f.Recv != nil {
				continue
			}
			n := f.Name.Name
			if strings.HasPrefix(n, "Test") && n != "TestMain" && !strings.HasPrefix(n, "TestRealDevice") && (native || slices.Contains(shared, n)) {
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
	required := strings.Fields(both + map[string]string{"windows": windows, "darwin": darwin}[target])
	result := plan{pending: map[string]bool{}}
	dec := json.NewDecoder(bytes.NewReader(listing))
	for dec.More() {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			log.Fatal(err)
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		if target == "darwin" && p.native() {
			result.checks = append(result.checks, p.ImportPath)
		}
		tests := p.tests(required)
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
		return []string{"list", "-deps", "-json", "./go/cmd/guildbotics-client"}
	default:
		panic(target)
	}
}

func main() {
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
	for dec.More() {
		var event struct{ Action, Package, Test, Output string }
		if err := dec.Decode(&event); err != nil {
			log.Fatal(err)
		}
		fmt.Print(event.Output)
		if event.Action == "pass" {
			delete(p.pending, event.Package+"."+event.Test)
		}
	}
	if len(p.pending) > 0 {
		log.Fatal("did not pass: ", p.pending)
	}
	fmt.Printf("%d packages, %d native tests passed\n", len(p.packages), len(p.names))
}
