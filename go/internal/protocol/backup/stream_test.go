package backup

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestReceiveGenerations(t *testing.T) {
	// Publish every generation at the same clock tick.
	synctest.Test(t, receiveGenerations)
}

func receiveGenerations(t *testing.T) {
	src, root := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "code-host"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, value string) {
		if err := os.WriteFile(filepath.Join(src, path), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("manifest.json", "same")
	write("code-host/manifest.json", "first")
	var buf bytes.Buffer
	dir := filepath.Join(root, "guildbotics-light")
	list := func(n int) []os.DirEntry {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != n {
			t.Fatal(entries, err)
		}
		return entries
	}
	copyOne := func() {
		buf.Reset()
		if err := Send(&buf, src); err != nil {
			t.Fatal(err)
		}
		if err := Receive(bytes.NewReader(buf.Bytes()), root, "light", 2); err != nil {
			t.Fatal(err)
		}
	}
	copyOne()
	write("code-host/manifest.json", "second")
	copyOne()
	entries := list(2)
	first, second := filepath.Join(dir, entries[0].Name()), filepath.Join(dir, entries[1].Name())
	stat := func(path string) os.FileInfo {
		i, err := os.Stat(filepath.Join(path, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	if !os.SameFile(stat(first), stat(second)) {
		t.Fatal("not linked")
	}
	if b, err := os.ReadFile(filepath.Join(second, "code-host/manifest.json")); err != nil || string(b) != "second" {
		t.Fatal("new content missing")
	}
	if b, err := os.ReadFile(filepath.Join(first, "code-host/manifest.json")); err != nil || string(b) != "first" {
		t.Fatal("previous generation changed")
	}
	if err := Receive(bytes.NewReader(buf.Bytes()[:buf.Len()-1]), root, "light", 2); err == nil {
		t.Fatal("truncated")
	}
	list(2)
	for _, name := range []string{"../outside", "/absolute", "link"} {
		var bad bytes.Buffer
		w := tar.NewWriter(&bad)
		h := &tar.Header{Name: name, Typeflag: tar.TypeDir}
		if name == "link" {
			h.Typeflag = tar.TypeSymlink
			h.Linkname = first
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		// Append an otherwise complete generation so a later EOF cannot mask a bad path.
		bad.Write(buf.Bytes())
		if err := Receive(&bad, root, "light", 2); err == nil {
			t.Fatal(name)
		}
		list(2)
	}
	copyOne()
	kept := list(2)
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// Advance the fake clock to a name occupied by a file, not a generation.
	time.Sleep(time.Second)
	target := filepath.Join(dir, time.Now().UTC().Format(layout))
	if err := os.WriteFile(target, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	err := Receive(bytes.NewReader(buf.Bytes()), root, "light", 1)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish error: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "occupied" {
		t.Fatal("destination replaced", err)
	}
	for i, e := range list(3)[:2] {
		if e.Name() != kept[i].Name() || !e.IsDir() {
			t.Fatal("generation lost", e)
		}
	}
}
