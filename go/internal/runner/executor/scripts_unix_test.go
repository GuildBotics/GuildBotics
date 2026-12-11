//go:build unix

package executor

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/runner/workspace"
)

// writeScript writes an executable script. A child process writes it: a
// descriptor of it open for writing here could pass into a process that
// another test forks meanwhile, and running the script would then fail
// with "text file busy".
func writeScript(t *testing.T, path, body string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `cat > "$0" && chmod 755 "$0"`, path)
	cmd.Stdin = strings.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// shell runs script with /bin/sh in dir with PATH path; the script runs in
// a Linux microVM, where macOS's tar would add an AppleDouble `._` entry
// for each file's extended attributes.
func shell(dir, path, script string, env ...string) ([]byte, error) {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + path, "COPYFILE_DISABLE=1"}, env...)
	return cmd.CombinedOutput()
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	mkdirs(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

// archived are the members of the archive path that are not directories,
// with whether each is a symbolic link.
func archived(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var names []string
	archive := tar.NewReader(file)
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			slices.Sort(names)
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeDir {
			names = append(names, fmt.Sprintf("%s %v", strings.TrimSuffix(h.Name, "/"), h.Typeflag == tar.TypeSymlink))
		}
	}
}

const systemPath = "/usr/bin:/bin"

func TestThePackScriptPacksExistingPathsThroughNoLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	work, io := filepath.Join(dir, "work"), filepath.Join(dir, "io")
	mkdirs(t, io)
	for _, f := range []string{"out/report.txt", "out/sub/x", "secret/s", "it's $here/f"} {
		write(t, filepath.Join(work, f), "x")
	}
	symlink(t, "secret", filepath.Join(work, "linked"))
	symlink(t, "../secret/s", filepath.Join(work, "out/l"))
	pack := func(name string, paths ...string) {
		if out, err := shell(work, systemPath, packScript(io, name, paths)); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	pack("a.tar", "out/", "linked/s", "it's $here", "missing", "linked/")
	if names := archived(t, filepath.Join(io, "a.tar")); !slices.Equal(names, []string{
		"./it's $here/f false", "./linked true", "./out/l true", "./out/report.txt false", "./out/sub/x false",
	}) {
		t.Errorf("%q", names)
	}
	if exists(filepath.Join(io, "a.tar.part")) {
		t.Error("the part stays")
	}
	pack("e.tar", "missing")
	if names := archived(t, filepath.Join(io, "e.tar")); len(names) != 0 {
		t.Errorf("%q", names)
	}
	// An archive that cannot be written gets no name.
	mkdirs(t, filepath.Join(io, "d.tar.part"))
	pack("d.tar", "out/")
	if exists(filepath.Join(io, "d.tar")) {
		t.Error("an archive that could not be written was named")
	}
}

// The collecting microVM is removed once its script ends, and the host
// keeps an archive only when it is there by its name: every archive is
// flushed by the dd that writes it (conv=fsync) and named only once it was
// packed whole, whatever failed (tar, whose status the pipeline loses; dd;
// a mark); a failure of the script itself (a /work that is not there, a
// mark it cannot remove) fails it. With the system's /bin/sh, and a tar
// and a dd that fail on request (the dd noting its arguments).
func TestTheCollectScriptFlushesAndFailsOnAnyFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	work, io, bin := filepath.Join(dir, "work"), filepath.Join(dir, "io"), filepath.Join(dir, "bin")
	mkdirs(t, io, bin)
	write(t, filepath.Join(work, "out/report.txt"), "x")
	calls := filepath.Join(dir, "dd-calls")
	ddFails, tarFails := filepath.Join(dir, "dd-fails"), filepath.Join(dir, "tar-fails")
	writeScript(t, filepath.Join(bin, "dd"), fmt.Sprintf(
		"#!/bin/sh\necho \"$*\" >> '%s'\n[ ! -e '%s' ] || { cat >/dev/null; exit 1; }\nexec /bin/dd \"$@\"\n", calls, ddFails))
	// A tar that fails midway on request.
	writeScript(t, filepath.Join(bin, "tar"), fmt.Sprintf(
		"#!/bin/sh\nif [ -e '%s' ]; then printf partial; exit 1; fi\nexec /usr/bin/tar \"$@\"\n", tarFails))
	collect := func(work string, artifacts ...string) bool {
		_ = os.Remove(calls)
		_ = os.Remove(filepath.Join(io, Artifacts))
		_, err := shell(dir, bin+":"+systemPath, collectScript(work, io, artifacts, nil))
		return err == nil
	}
	callsOf := func() string {
		data, _ := os.ReadFile(calls)
		return string(data)
	}
	named := func() bool { return isFile(filepath.Join(io, Artifacts)) }
	toggle := func(mark string, on bool) {
		if on {
			write(t, mark, "")
		} else if err := os.Remove(mark); err != nil {
			t.Fatal(err)
		}
	}
	// The archive is written and flushed, and so is an empty one.
	for _, paths := range [][]string{{"out/"}, {"missing"}} {
		if !collect(work, paths...) || strings.Count(callsOf(), "\n") != 1 || !strings.Contains(callsOf(), "conv=fsync") || !named() {
			t.Errorf("%q: %q, named %v", paths, callsOf(), named())
		}
	}
	// A dd that fails once it read all (tar succeeded), of the empty
	// archive or one of paths, leaves none, and the script goes on.
	toggle(ddFails, true)
	for _, paths := range [][]string{{"out/"}, {"missing"}} {
		if !collect(work, paths...) || named() {
			t.Errorf("%q with a failing dd", paths)
		}
	}
	toggle(ddFails, false)
	// A tar that fails midway leaves no archive, though dd wrote what it
	// got.
	toggle(tarFails, true)
	if !collect(work, "out/") || named() {
		t.Error("with a failing tar")
	}
	toggle(tarFails, false)
	// A mark that cannot be removed fails the script, and names nothing.
	mark := filepath.Join(io, Artifacts+".packed")
	mkdirs(t, mark)
	if collect(work, "out/") || named() {
		t.Error("with a mark that cannot be removed")
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	// /work not there: nothing is packed from elsewhere.
	if collect(filepath.Join(dir, "gone"), "out/") {
		t.Error("without /work")
	}
}

func TestTheCacheScriptStreamsOnlySelectedPathsAndChecksBothTars(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	work, io, disk, bin := filepath.Join(dir, "work"), filepath.Join(dir, "io"), filepath.Join(dir, "disk"), filepath.Join(dir, "bin")
	cachedFiles := []string{"target/debug/a.o", ".ci/cargo-home/registry/index/i", "star*/x/f", "it's/f"}
	otherFiles := []string{"out/report.txt", "src/main.rs", "starry/x/f", "secret/inner/x"}
	for _, file := range append(slices.Clone(cachedFiles), otherFiles...) {
		write(t, filepath.Join(work, file), file)
	}
	mkdirs(t, io, bin)
	symlink(t, "secret", filepath.Join(work, "linked"))
	symlink(t, "../secret", filepath.Join(work, "target/alias"))
	cached := []string{"target/", ".ci/cargo-home/registry", "linked/inner", "star*/x", "it's", "missing", "missing\nCACHE_KEEP\nBRANVIL\nx"}
	// Both faults let tar copy all its bytes before returning an error.
	writeScript(t, filepath.Join(bin, "tar"), `#!/bin/sh
/usr/bin/tar "$@" || exit $?
case "$1:$3:$TAR_FAIL" in
  -cf:./target:producer | -xpf:-C:extractor) exit 1 ;;
esac
`)
	for _, fault := range []string{"producer", "extractor", ""} {
		mkdirs(t, disk)
		script := collectScript(work, io, []string{"out/"}, &cacheSave{disk: disk, paths: cached})
		if out, err := shell(dir, bin+":"+systemPath, script, "TAR_FAIL="+fault); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if !isFile(filepath.Join(io, Artifacts)) || isFile(filepath.Join(io, cacheKept)) != (fault == "") {
			t.Errorf("%q: the marks", fault)
		}
		for _, file := range cachedFiles {
			if data, _ := os.ReadFile(filepath.Join(disk, file)); string(data) != file {
				t.Errorf("%q: %s not cached", fault, file)
			}
		}
		if link, _ := os.Readlink(filepath.Join(disk, "target/alias")); link != "../secret" || exists(filepath.Join(disk, "linked")) {
			t.Errorf("%q: the links", fault)
		}
		for _, file := range otherFiles {
			if data, _ := os.ReadFile(filepath.Join(work, file)); exists(filepath.Join(disk, file)) || string(data) != file {
				t.Errorf("%q: %s", fault, file)
			}
		}
		if info, err := os.Lstat(filepath.Join(work, "linked")); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%q: the link in /work", fault)
		}
		if err := os.RemoveAll(disk); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(io, cacheKept))
	if kib, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err != nil || kib == 0 {
		t.Errorf("%q", data)
	}
}

// /work starting from a cache entry's image gets the checkout over the
// cached paths once its file system grew to the disk; without resize2fs,
// the entry is kept only when its file system leaves the quota; a failed
// growing, a member of the checkout at or below a link of the entry
// (whatever bytes its name holds), or a find that fails drops the entry
// before anything is unpacked. With the system's /bin/sh, tar, df, awk, and
// find, a resize2fs that notes its argument and succeeds on request, and a
// chown that notes its arguments.
func TestThePrepareScriptKeepsTheEntryOnlyOnADiskItFills(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	io, bin := filepath.Join(dir, "io"), filepath.Join(dir, "bin")
	mkdirs(t, io, bin)
	// The checkout: src/main.rs and more (a name ending in / is a directory,
	// as a submodule's is), and the list of its members the runner writes.
	checkout := func(more ...string) {
		var archive bytes.Buffer
		w := tar.NewWriter(&archive)
		for _, name := range append([]string{"src/main.rs"}, more...) {
			var err error
			if strings.HasSuffix(name, "/") {
				err = w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimSuffix(name, "/"), Mode: 0o755, Format: tar.FormatGNU})
			} else if err = w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: 2, Mode: 0o644, Format: tar.FormatGNU}); err == nil {
				_, err = w.Write([]byte("ok"))
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(io, Checkout), archive.String())
		if err := workspace.ListMembers(filepath.Join(io, Checkout), filepath.Join(io, members)); err != nil {
			t.Fatal(err)
		}
	}
	resized, resizeFails, chowned := filepath.Join(dir, "resized"), filepath.Join(dir, "resize-fails"), filepath.Join(dir, "chowned")
	tool := filepath.Join(bin, "resize2fs")
	toolScript := fmt.Sprintf("#!/bin/sh\necho \"$1\" >> '%s'\n[ ! -e '%s' ]\n", resized, resizeFails)
	writeScript(t, filepath.Join(bin, "chown"), fmt.Sprintf("#!/bin/sh\necho \"$*\" >> '%s'\n", chowned))
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return string(data)
	}
	prepare := func(name string, r *restore, resize2fs bool) (bool, [2]bool, string) {
		// The entry: cached paths, one of them a link to another, and a link
		// inside the Git metadata.
		work := filepath.Join(dir, name)
		write(t, filepath.Join(work, "target/debug/a.o"), "cached")
		symlink(t, "target", filepath.Join(work, "target-link"))
		mkdirs(t, filepath.Join(work, ".git"))
		symlink(t, "../target", filepath.Join(work, ".git/hooks"))
		// Links whose names tar -t would escape, and one where the commit
		// has a directory member.
		if name == "newline-link" {
			symlink(t, "/tmp", filepath.Join(work, "p\nq"))
		}
		if name == "newline-parent" {
			mkdirs(t, filepath.Join(work, "p\nq"))
			symlink(t, "/tmp", filepath.Join(work, "p\nq/l"))
		}
		for _, link := range []string{"build/日本", `a\b`, "deps/module"} {
			mkdirs(t, filepath.Dir(filepath.Join(work, link)))
			symlink(t, "/tmp", filepath.Join(work, link))
		}
		_ = os.Remove(tool)
		if resize2fs {
			writeScript(t, tool, toolScript)
		}
		if out, err := shell(dir, bin+":"+systemPath, prepareScript(work, io, r)); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		var marks [2]bool
		for i, mark := range []string{cacheUngrown, cacheDropped} {
			marks[i] = os.Remove(filepath.Join(io, mark)) == nil
		}
		return exists(filepath.Join(work, "target/debug/a.o")), marks, work
	}
	grows := func(fits bool) *restore { return &restore{grow: true, ungrownFits: fits, fsMiB: 128} }
	// Many tracked directories, none below a link of the entry.
	var vendor []string
	for n := range 4000 {
		vendor = append(vendor, fmt.Sprintf("vendor/d%d/f", n))
	}
	checkout(vendor...)
	// Grown: the cached paths stay under the checkout, the entry's own
	// links among them; the device is the file system's.
	kept, marks, work := prepare("grown", grows(false), true)
	if link, _ := os.Readlink(filepath.Join(work, "target-link")); !kept || marks != [2]bool{} || link != "target" ||
		read(filepath.Join(work, "src/main.rs")) != "ok" || strings.Count(read(resized), "\n") != 1 ||
		!strings.Contains(read(chowned), "-R 1000:1000 "+work) {
		t.Errorf("grown: %v %v", kept, marks)
	}
	// No growing is needed: no resize2fs either.
	if kept, marks, _ := prepare("full", &restore{fsMiB: 128}, false); !kept || marks != [2]bool{} {
		t.Errorf("full: %v %v", kept, marks)
	}
	// No resize2fs: kept as it is when that leaves the quota, said.
	if kept, marks, _ := prepare("fits", grows(true), false); !kept || marks != [2]bool{true, false} {
		t.Errorf("fits: %v %v", kept, marks)
	}
	// Otherwise, when growing fails, and when a member of the checkout is
	// below a link of the entry (which unpacking would write through; the
	// Git metadata the archive carries too), it stops there and says so,
	// before anything is unpacked: that disk never goes to the job's user
	// (the runner prepares a new one).
	for _, c := range []struct {
		name      string
		resize2fs bool
		member    string
	}{
		{"small", false, ""},
		{"failing", true, ""},
		{"through", true, "target-link/x"},
		{"through-git", true, ".git/hooks/pre-commit"},
		{"through-unicode", true, "build/日本/a.txt"},
		{"through-backslash", true, `a\b/x`},
		{"at-a-link", true, "deps/module/"},
		{"no-find", true, ""},
		{"newline-link", true, ""},
		{"newline-parent", true, ""},
		{"no-path-find", true, ""},
	} {
		if c.name == "failing" {
			write(t, resizeFails, "")
		}
		// A find that fails lists no link.
		if c.name == "no-find" {
			writeScript(t, filepath.Join(bin, "find"), "#!/bin/sh\nexit 1\n")
		}
		// One that fails only to look for newlines.
		if c.name == "no-path-find" {
			writeScript(t, filepath.Join(bin, "find"), "#!/bin/sh\ncase \"$*\" in *-path*) exit 1 ;; esac\nexec /usr/bin/find \"$@\"\n")
		}
		var more []string
		if c.member != "" {
			more = append(more, c.member)
		}
		checkout(more...)
		_, marks, work := prepare(c.name, grows(false), c.resize2fs)
		_ = os.Remove(filepath.Join(bin, "find"))
		_ = os.Remove(resizeFails)
		if exists(filepath.Join(work, "src")) || marks != [2]bool{false, true} || strings.Contains(read(chowned), work+"\n") {
			t.Errorf("%s: %v", c.name, marks)
		}
	}
	// Without an entry, the checkout is unpacked as it is.
	checkout()
	if kept, marks, work := prepare("plain", nil, false); !kept || marks != [2]bool{} || !exists(filepath.Join(work, "src/main.rs")) {
		t.Errorf("plain: %v %v", kept, marks)
	}
}
