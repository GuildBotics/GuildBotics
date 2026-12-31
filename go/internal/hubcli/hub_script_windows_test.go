package hubcli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Run Git Bash, PowerShell, the real ACL and image exchanges and the live
// upgrade journal in the Windows container, without registering an OS task.
func TestWindowsHubExchange(t *testing.T) {
	env := cliTestEnv(t)
	root := env.Home
	repo := filepath.Join(root, "checkout")
	profile := filepath.Join(root, "user profile")
	state := filepath.Join(profile, ".guildbotics-hub", "Hub")
	storage := filepath.Join(root, "other disk")
	for _, dir := range []string{repo, storage, profile} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	write := func(path, value string) { writeFixture(t, filepath.Join(repo, path), value, 0700) }
	write("scripts/hub-server.sh", read("../../../scripts/hub-server.sh")+"\n")
	installer := read("../../../scripts/hub-server.ps1")
	head, body, ok := strings.Cut(installer, "if ($operation -eq 'preflight')")
	if !ok {
		t.Fatal("missing preflight")
	}
	write("scripts/hub-server.ps1", head+read("testdata/hub-tasks.ps1")+"\nif ($operation -eq 'preflight')"+body+"\n")
	write("hub.go", read("testdata/hub.go")+"\n")
	write("go.mod", "module fixture\n\ngo 1.27\n")
	write(".gitattributes", "* text=auto eol=lf\n")
	write("hub-update.json", `{"manual_update_version":0,"instructions":null}`)
	for _, f := range formats {
		write(f.path, "const "+f.name+" = 6\n")
	}
	write(upgradeSource, "var upgradePath = []upgradeStep{\n}\n")
	write("scripts/go-build.sh", `#!/bin/sh
set -eu
cp "$SUPERVISOR" hub-supervisor.exe
GOCACHE="$FIXTURE_CACHE" go build -ldflags "-X 'main.source=$(cygpath -am "$PWD")'" -o "$3" hub.go
`)
	// The CI image has the Go and C toolchains but no Desktop toolchain.
	writeFixture(t, filepath.Join(root, "tools", "node"), "#!/bin/sh\necho v24.0.0\n", 0700)
	writeFixture(t, filepath.Join(root, "tools", "npm"), "#!/bin/sh\nexit 0\n", 0700)
	supervisor := filepath.Join(root, "supervisor.exe")
	build := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-H windowsgui", "-o", supervisor, "../../cmd/hub-supervisor")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env = env.With("USERPROFILE", profile, "TEMP", root, "TMP", root, "HOME", profile,
		"PATH", filepath.Join(root, "tools")+";"+os.Getenv("PATH"), "CGO_ENABLED", "1", "FIXTURE_CACHE", strings.TrimSpace(string(cache)),
		"SUPERVISOR", supervisor, "FAKE_ROOT", root, "GUILDBOTICS_TEST_BINARY", binary, "GIT_CONFIG_GLOBAL", os.DevNull, "GIT_CONFIG_NOSYSTEM", "1",
		"GUILDBOTICS_SERVER_PORT", "8808", "GUILDBOTICS_HUB_STORAGE", storage, "GUILDBOTICS_HOME", filepath.Join(profile, "machine"))
	run := func(ok bool, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir, cmd.Env = repo, env.List()
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	host := filepath.Join(root, "code host")
	env = env.With("GUILDBOTICS_CODE_HOST_DATA_DIR", run(true, "cygpath", "-u", host))
	run(true, "git", "init", "-q", "-b", "main")
	commit := func(name string) string {
		write("build-id", name+"\n")
		run(true, "git", "add", ".")
		run(true, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", name)
		return run(true, "git", "rev-parse", "HEAD")
	}
	action := func(name string, ok bool) string { t.Helper(); return run(ok, "sh", "scripts/hub-server.sh", name) }
	acl := func(path string) string {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	before := acl(storage)
	old := commit("old")
	action("install", true)
	current := filepath.Join(state, "builds", "current.exe")
	checkSource := func(exe, sha string) {
		t.Helper()
		if got := run(true, exe, "server", "hub-probe", "--source"); filepath.Base(got) != sha {
			t.Fatalf("%s reported %q, want revision %s", exe, got, sha)
		}
	}
	checkSource(current, old)
	settings := read(filepath.Join(state, "task.env"))
	for _, p := range []string{"GUILDBOTICS_CODE_HOST_DATA_DIR=" + filepath.ToSlash(host), "GUILDBOTICS_HUB_STORAGE=" + filepath.ToSlash(storage)} {
		if !strings.Contains(strings.ToLower(settings), strings.ToLower(p)) {
			t.Fatal("missing setting", p)
		}
	}
	// Hand the simulated task's slot to the actual supervisor and worker.
	for _, path := range []string{filepath.Join(root, "holder"), filepath.Join(state, "hub.pid")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	task := exec.CommandContext(ctx, filepath.Join(state, "hub-task.exe"), "hub", repo)
	task.Env = env.With("GUILDBOTICS_SERVER_PORT", "9999").List()
	if err := task.Run(); err != nil {
		t.Fatalf("normal stop: %v", err)
	}
	log := filepath.Join(state, "logs", "guildbotics.log")
	if got := read(log); got != "started 8808" {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(state, "hub.pid")); !os.IsNotExist(err) {
		t.Fatal("stale task PID", err)
	}
	// A failed Hub leaves a live supervisor waiting to retry, with no
	// worker PID. The installer must not wait for the task to exit.
	failed := filepath.Join(state, "start-failed")
	task = exec.CommandContext(ctx, filepath.Join(state, "hub-task.exe"), "hub", repo)
	task.Env = env.With("FAIL_HUB_START", "1").List()
	if err := task.Start(); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		if _, err := os.Stat(failed); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	killErr := task.Process.Kill()
	_ = task.Wait()
	if killErr != nil || ctx.Err() != nil || !strings.Contains(read(log), "exit status 1") {
		t.Fatalf("failed worker did not leave a retrying task: %v, %v", killErr, ctx.Err())
	}
	if _, err := os.Stat(filepath.Join(state, "hub.pid")); !os.IsNotExist(err) {
		t.Fatal("failed worker PID", err)
	}
	action("restart", true)
	if _, err := os.Stat(failed); !os.IsNotExist(err) {
		t.Fatal("stale failure after restart", err)
	}
	action("auto-install", true)
	if _, err := os.Stat(filepath.Join(root, "task-update.xml")); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(root, "steps"), "1", 0600)
	live := filepath.Join(root, "live")
	for _, f := range formats {
		writeFixture(t, filepath.Join(live, "0", f.key), "0", 0600)
	}
	writeFixture(t, filepath.Join(live, "0", ".guildbotics", "config", "fixture.txt"), "unchanged", 0600)
	if err := writeBackupManifest(live, []string{filepath.Join(root, "identity")}); err != nil {
		t.Fatal(err)
	}
	broken := commit("broken")
	writeFixture(t, filepath.Join(root, "fail-start"), "", 0600)
	run(true, "git", "clone", "-q", "--bare", ".", filepath.Join(root, "origin.git"))
	run(true, "git", "remote", "add", "origin", filepath.Join(root, "origin.git"))
	run(true, "git", "reset", "-q", "--hard", old)
	writeFixture(t, filepath.Join(root, "releases"), `{"since_on_main":true,"releases":[{"name":"release/broken","sha":"`+broken+`"}]}`, 0600)
	// The update task runs the script in Git Bash, which reports to the
	// supervisor's log.
	updates, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	task = exec.CommandContext(updates, filepath.Join(state, "update-task.exe"), "update", repo)
	task.Env = env.List()
	if err := task.Start(); err != nil {
		t.Fatal(err)
	}
	// The updater gives the next step once the script has ended.
	var updateLog []byte
	for updates.Err() == nil && !strings.Contains(string(updateLog), " Next: ") {
		time.Sleep(100 * time.Millisecond)
		updateLog, _ = os.ReadFile(filepath.Join(state, "logs", "guildbotics-update.log"))
	}
	stop()
	_ = task.Wait()
	if !strings.Contains(string(updateLog), "The previous build is running again.") {
		t.Fatalf("%s", updateLog)
	}
	action("auto-uninstall", true)
	checkSource(filepath.Join(root, "failed.exe"), broken)
	check := func(sha, value string) {
		t.Helper()
		checkSource(current, sha)
		for _, f := range formats {
			if read(filepath.Join(live, "0", f.key)) != value {
				t.Fatal(f.key)
			}
		}
		if dirs, err := filepath.Glob(filepath.Join(live, "0", ".hub-upgrade-*")); err != nil || len(dirs) > 0 {
			t.Fatal(dirs, err)
		}
	}
	check(old, "0")
	next := commit("new")
	child := exec.CommandContext(t.Context(), current, "hold")
	child.Env = env.List()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(root, "mapped")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old image not running")
		}
	}
	action("update", true)
	check(next, "1")
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	// Interrupt the switch after retiring current but before installing its
	// replacement. The only durable reference needed is the previous copy.
	if err := os.Rename(current, filepath.Join(state, "builds", "update-from.exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "holder")); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(state, "operation")
	if err := os.MkdirAll(filepath.Join(lock, "live.fixture.owner"), 0700); err != nil {
		t.Fatal(err)
	}
	handle, err := os.Create(filepath.Join(lock, "live.fixture"))
	if err != nil {
		t.Fatal(err)
	}
	if out := action("recover", false); !strings.Contains(out, "Wait") {
		t.Fatal(out)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	action("recover", true)
	check(next, "1")
	action("uninstall", true)
	for _, role := range []string{"hub", "update"} {
		if _, err := os.Stat(filepath.Join(root, "task-"+role+".xml")); !os.IsNotExist(err) {
			t.Fatal(role, err)
		}
	}
	if files, err := filepath.Glob(current + ".old-*"); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	backups, err := filepath.Glob(filepath.Join(storage, "Hub", "backups", "*", "manifest.json"))
	if err != nil || len(backups) != 2 || acl(storage) != before {
		t.Fatal(backups, err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(backups, log, current, filepath.Join(storage, "Hub", "builds", next, "hub.go")) {
		rules := acl(p)
		if strings.Count(rules, "(") != 3 || !strings.Contains(rules, ";;;SY)") || !strings.Contains(rules, ";;;BA)") || !strings.Contains(rules, ";;;"+user.User.Sid.String()+")") {
			t.Fatal(p, rules)
		}
	}
}
