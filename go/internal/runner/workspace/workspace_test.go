package workspace

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/runner/ci"
)

// The members are listed one per line, as their headers' bytes; a name
// with a newline is refused rather than read as two.
func TestMembersAreListedAsTheirBytesOrRefused(t *testing.T) {
	dir := t.TempDir()
	archive, list := filepath.Join(dir, "c.tar"), filepath.Join(dir, "members")
	pack := func(names ...string) {
		var entries []rawEntry
		for _, name := range names {
			entries = append(entries, rawEntry{name: name, kind: '0'})
		}
		must(t, os.WriteFile(archive, rawTar(entries...), 0o666))
	}
	pack("日本/a", `a\b`)
	must(t, ListMembers(archive, list))
	if got := read(t, list); got != "日本/a\na\\b\n" {
		t.Fatalf("%q", got)
	}
	pack("a\nb/x")
	if ListMembers(archive, list) == nil {
		t.Fatal("a name with a newline was listed")
	}
}

// The commit's links come from its index, byte for byte: a link the
// machine made a file is a link, and Target is not target.
func TestTheTreeIsTheIndexs(t *testing.T) {
	index := "120000 aa 0\ttarget\x00100644 bb 0\tvendor/sub/a.rs\x00120000 cc 0\tTop\x00100644 dd 0\tsrc/main.rs\x00160000 ee 0\tdeps/module\x00"
	tree, err := TreeFromIndex([]byte(index))
	must(t, err)
	for _, c := range []struct {
		cached []string
		want   string
	}{
		{[]string{"deps", "target/debug"}, "target/debug"},
		{[]string{"target/"}, "target/"},
		{[]string{"top", "vendor", "src/main.rs/x"}, ""},
	} {
		if got, _ := tree.LinkOn(c.cached); got != c.want {
			t.Errorf("%v: %q", c.cached, got)
		}
	}
	if _, err := TreeFromIndex([]byte("no tab\x00")); err == nil {
		t.Fatal("an entry without a tab was read")
	}
}

type member struct {
	name string
	kind byte
	mode int64
	link string
}

// members are the members of the tar archive at path.
func members(t *testing.T, path string) []member {
	t.Helper()
	file, err := os.Open(path)
	must(t, err)
	defer file.Close()
	var found []member
	archive := tar.NewReader(file)
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return found
		}
		must(t, err)
		found = append(found, member{h.Name, h.Typeflag, h.Mode, h.Linkname})
	}
}

// The archive takes each tracked file's mode and kind from the index, not
// from the machine's file system: a machine without exec bits or links
// (Windows, where a clone leaves a link as its target in a file) packs the
// same archive.
func TestTheCheckoutArchiveTakesModesAndLinksFromTheIndex(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	must(t, os.MkdirAll(filepath.Join(work, ".git"), 0o777))
	write(t, filepath.Join(work, ".git", "config"), "[core]\n")
	write(t, filepath.Join(work, "run.sh"), "#!/bin/sh\n")
	write(t, filepath.Join(work, "file.txt"), "text")
	write(t, filepath.Join(work, "link"), "file.txt")
	must(t, os.Mkdir(filepath.Join(work, "module"), 0o777))
	// Targets as the blobs hold them, unnormalized, however long.
	long := strings.Repeat("d", 150) + "/x"
	write(t, filepath.Join(work, "odd"), "a//./b/")
	write(t, filepath.Join(work, "long"), long)
	index := "100755 0a 0\trun.sh\x00100644 0b 0\tfile.txt\x00120000 0c 0\tlink\x00160000 0d 0\tmodule\x00120000 0e 0\todd\x00120000 0f 0\tlong\x00"
	into := filepath.Join(dir, "checkout.tar")
	_, err := packCheckout(work, []byte(index), into)
	must(t, err)
	entries := members(t, into)
	want := []member{
		{"run.sh", tar.TypeReg, 0o755, ""},
		{"file.txt", tar.TypeReg, 0o644, ""},
		{"link", tar.TypeSymlink, 0o777, "file.txt"},
		{"module", tar.TypeDir, 0o755, ""},
		{"odd", tar.TypeSymlink, 0o777, "a//./b/"},
		{"long", tar.TypeSymlink, 0o777, long},
	}
	if !slices.Equal(entries[:6], want) {
		t.Fatalf("%+v", entries)
	}
	if !slices.ContainsFunc(entries[6:], func(m member) bool { return m.name == ".git/config" }) {
		t.Fatalf("%+v", entries)
	}
}

func anyNote(notes []string, match func(string) bool) bool { return slices.ContainsFunc(notes, match) }

// What a VM returns was written by the job: nothing of it lands outside
// the directory it is unpacked into, and only files, directories, and hard
// links between them do.
func TestReturnedArchivesUnpackOnlyInsideTheirDirectory(t *testing.T) {
	d := t.TempDir()
	outside := filepath.Join(d, "outside")
	secret := filepath.Join(outside, "secret")
	must(t, os.Mkdir(outside, 0o777))
	write(t, secret, "secret")
	unix := runtime.GOOS != "windows"
	modes := map[string]fs.FileMode{outside: 0o700, secret: 0o600}
	if unix {
		for p, mode := range modes {
			must(t, os.Chmod(p, mode))
		}
	}
	archive := filepath.Join(d, "returned.tar")
	must(t, os.WriteFile(archive, rawTar(
		rawEntry{name: "out/a.txt", kind: '0', mode: 0o644, data: "a"},
		rawEntry{name: "out/b.txt", kind: '1', mode: 0o644, link: "out/a.txt"},
		rawEntry{name: "../escape.txt", kind: '0', mode: 0o644, data: "x"},
		rawEntry{name: "out/d", kind: '2', mode: 0o644, link: outside},
		rawEntry{name: "out/d", kind: '5', mode: 0o644},
		rawEntry{name: "out/d/x", kind: '0', mode: 0o644, data: "x"},
		rawEntry{name: "out/fifo", kind: '6', mode: 0o644},
		// A sparse file of a TiB whose archive holds its last byte.
		rawEntry{name: "out/sparse", kind: 'S', mode: 0o644, data: "s", sparseSize: 1 << 40},
		rawEntry{name: "out/contiguous", kind: '7', mode: 0o644, data: "c"},
		// Absolute names land inside too, and the modes set after the
		// unpacking change nothing outside.
		rawEntry{name: filepath.ToSlash(outside), kind: '5', mode: 0o644},
		rawEntry{name: filepath.ToSlash(secret), kind: '0', mode: 0o644, data: "x"},
		// A name of nothing but a root leaves the directory as it is.
		rawEntry{name: "/", kind: '0', mode: 0o644},
		rawEntry{name: "out/last.txt", kind: '0', mode: 0o644, data: "l"},
	), 0o666))
	into := filepath.Join(d, "work")
	must(t, os.Mkdir(into, 0o777))
	notes, written, err := UnpackReturned(archive, 1<<20, into)
	must(t, err)
	if written == 0 {
		t.Fatal("no bytes written")
	}
	for name, content := range map[string]string{"out/a.txt": "a", "out/b.txt": "a", "out/d/x": "x", "out/last.txt": "l"} {
		if got := read(t, filepath.Join(into, name)); got != content {
			t.Errorf("%s: %q", name, got)
		}
	}
	if exists(filepath.Join(d, "escape.txt")) || exists(filepath.Join(outside, "x")) {
		t.Fatal("an entry landed outside")
	}
	if info, err := os.Lstat(filepath.Join(into, "out", "d")); err != nil || !info.IsDir() {
		t.Fatal("out/d is not a directory", err)
	}
	for _, kind := range []string{"fifo", "sparse", "contiguous"} {
		if exists(filepath.Join(into, "out", kind)) {
			t.Errorf("out/%s was unpacked", kind)
		}
		if !anyNote(notes, func(n string) bool { return strings.HasPrefix(n, "out/"+kind+" is not a file") }) {
			t.Errorf("out/%s: %q", kind, notes)
		}
	}
	for _, part := range []string{"escape.txt", "out/d is a symbolic link"} {
		if !anyNote(notes, func(n string) bool { return strings.Contains(n, part) }) {
			t.Errorf("%s: %q", part, notes)
		}
	}
	if got := read(t, secret); got != "secret" {
		t.Fatal(got)
	}
	if unix {
		for p, mode := range modes {
			if info, err := os.Stat(p); err != nil || info.Mode().Perm() != mode {
				t.Errorf("%s: %v %v", p, info.Mode(), err)
			}
		}
	}
	// The job's modes are not kept: none stops the unpacking, the reading,
	// or the removal.
	must(t, os.WriteFile(archive, rawTar(
		rawEntry{name: "ro", kind: '5', mode: 0o555},
		rawEntry{name: "ro/f", kind: '0', mode: 0o000, data: "f"},
	), 0o666))
	into = filepath.Join(d, "modes")
	must(t, os.Mkdir(into, 0o777))
	notes, written, err = UnpackReturned(archive, 1<<20, into)
	if err != nil || len(notes) != 0 || written != 1 {
		t.Fatal(notes, written, err)
	}
	if got := read(t, filepath.Join(into, "ro", "f")); got != "f" {
		t.Fatal(got)
	}
	must(t, os.RemoveAll(into))
}

// A hard link takes nothing from outside, a name that Windows trims leaves
// the parent alone, and one it reserves for a device is refused before the
// device is opened; what is inside is still returned.
func TestReturnedLinksAndNamesStayInsideTheirDirectory(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	into := filepath.Join(host, "work")
	secret := filepath.Join(host, "secret")
	must(t, os.MkdirAll(into, 0o777))
	write(t, secret, "secret")
	archive := packed(t, t.TempDir(), string(rawTar(
		rawEntry{name: "out", kind: '5', mode: 0o755},
		rawEntry{name: "out/a.txt", kind: '0', mode: 0o644, data: "a"},
		rawEntry{name: "climbing", kind: '1', link: "../secret"},
		rawEntry{name: "climbing-below", kind: '1', link: "out/../../secret"},
		rawEntry{name: "absolute", kind: '1', link: filepath.ToSlash(secret)},
		rawEntry{name: ".. ", kind: '5', mode: 0o755},
		rawEntry{name: "NUL", kind: '0', mode: 0o644, data: "n"},
		rawEntry{name: "out/b.txt", kind: '1', link: "./out/a.txt"},
	)))
	// Unpacking a directory makes it writable, so a read-only parent shows
	// whether one reached it.
	must(t, os.Chmod(host, 0o555))
	t.Cleanup(func() { _ = os.Chmod(host, 0o755) })
	before, err := os.Stat(host)
	must(t, err)
	notes, _, err := UnpackReturned(archive, 1<<20, into)
	must(t, err)
	after, err := os.Stat(host)
	must(t, err)
	if after.Mode() != before.Mode() {
		t.Errorf("the parent's mode went from %v to %v", before.Mode(), after.Mode())
	}
	refused := func(n string) bool {
		return strings.HasPrefix(n, "NUL: ") && strings.Contains(n, "path escapes")
	}
	if runtime.GOOS == "windows" && !anyNote(notes, refused) {
		t.Errorf("a device was opened: %q", notes)
	}
	for _, name := range []string{"climbing", "climbing-below", "absolute"} {
		if !anyNote(notes, func(n string) bool { return strings.HasPrefix(n, name+": ") }) {
			t.Errorf("%q was not refused: %q", name, notes)
		}
		if exists(filepath.Join(into, name)) {
			t.Errorf("%s links to a file outside", name)
		}
	}
	if got := read(t, secret); got != "secret" {
		t.Error(got)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if got := read(t, filepath.Join(into, "out", name)); got != "a" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The host takes the artifacts' archive a VM returned, and a disk image for
// the cache, only as a regular file, without following a link to the
// host's file or waiting for a FIFO's writer; the artifacts' archive also
// not beyond its limit. Nothing of the host's file is read.
func TestReturnedFilesAreReadOnlyAsRegularFiles(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "host-secret"), "secret")
	directory := filepath.Join(d, "directory")
	must(t, os.Mkdir(directory, 0o777))
	planted := append([][2]string{{"a directory", directory}}, specialFiles(t, d, filepath.Join(d, "host-secret"))...)
	into := filepath.Join(d, "into")
	for _, p := range planted {
		what, path := p[0], p[1]
		must(t, os.MkdirAll(into, 0o777))
		// Opening a FIFO without O_NONBLOCK would wait for a writer forever.
		checked := make(chan struct{})
		go func() {
			defer close(checked)
			if _, _, err := UnpackReturned(path, 1<<20, into); err == nil {
				t.Errorf("unpacking %s", what)
			}
			if _, _, err := newTestCache(filepath.Join(d, "cache")).Stage("att_1", "k", owner("r", "j"), path, 1, 1<<20); err == nil {
				t.Errorf("saving %s", what)
			}
		}()
		select {
		case <-checked:
		case <-time.After(30 * time.Second):
			t.Fatalf("reading %s did not end", what)
		}
		_, restored, err := newTestCache(filepath.Join(d, "cache")).restore("k", filepath.Join(d, "given"))
		if err != nil || restored {
			t.Errorf("%s became an entry: %v", what, err)
		}
		must(t, os.RemoveAll(into))
	}
	large := packed(t, d, string(rawTar(rawEntry{name: "big", kind: '0', data: "x"})))
	must(t, os.MkdirAll(into, 0o777))
	if _, _, err := UnpackReturned(large, 1024, into); err == nil || exists(filepath.Join(into, "big")) {
		t.Fatal("an archive beyond its limit was unpacked", err)
	}
}

// zipNames are the file names of the zip data.
func zipNames(t *testing.T, data []byte) []string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	var names []string
	for _, file := range archive.File {
		names = append(names, file.Name)
	}
	return names
}

func TestArtifactsSkipLinksAndStayInsideTheWorkDirectory(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	must(t, os.MkdirAll(filepath.Join(work, "out", "sub"), 0o777))
	write(t, filepath.Join(work, "out", "report.txt"), "ok")
	write(t, filepath.Join(work, "out", "sub", "x.txt"), "x")
	write(t, filepath.Join(dir, "secret.txt"), "secret")
	links := runtime.GOOS != "windows"
	if links {
		must(t, os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(work, "out", "leak.txt")))
		must(t, os.Symlink(dir, filepath.Join(work, "outside")))
	}
	def := &ci.ArtifactDef{Name: "report", Paths: []string{"out/", "outside/secret.txt"}}
	budget := uint64(1 << 20)
	var notes []string
	packed, err := Pack(work, def, &budget, &notes)
	if err != nil || packed == nil {
		t.Fatal(packed, err)
	}
	if names := zipNames(t, packed.Data); !slices.Equal(names, []string{"out/report.txt", "out/sub/x.txt"}) {
		t.Fatal(names)
	}
	if links {
		for _, part := range []string{"out/leak.txt", "outside/secret.txt"} {
			if !anyNote(notes, func(n string) bool { return strings.Contains(n, part) }) {
				t.Errorf("%s: %q", part, notes)
			}
		}
	}
	tiny := uint64(1)
	if packed, err := Pack(work, def, &tiny, &notes); err != nil || packed != nil {
		t.Fatal(packed, err)
	}
}
