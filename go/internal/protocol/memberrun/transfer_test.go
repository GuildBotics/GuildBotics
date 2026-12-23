package memberrun_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/protocol/memberrun"
)

func archive(t *testing.T, headers ...*tar.Header) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	w := tar.NewWriter(zipped)
	for _, h := range headers {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(make([]byte, h.Size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestAnArchiveHoldsOnlyPlainNamesOfFilesAndDirectories(t *testing.T) {
	file := func(name string) *tar.Header {
		return &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: 1, Format: tar.FormatGNU}
	}
	for _, name := range []string{"a/./b", "a/", "a//b"} {
		h := file(name)
		if name == "a/" {
			h = &tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, Format: tar.FormatGNU}
		}
		if err := memberrun.Unpack(archive(t, h), t.TempDir(), 1); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	invalid := []string{"", ".", "./a", "/a", "../a", "a/../b"}
	if filepath.Separator == '\\' {
		invalid = append(invalid, `a\b`, "c:a", "mutation26:28.log")
	}
	for _, name := range invalid {
		if err := memberrun.Unpack(archive(t, file(name)), t.TempDir(), 1); err == nil {
			t.Errorf("%q was unpacked", name)
		}
	}
	link := &tar.Header{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "b", Format: tar.FormatGNU}
	if err := memberrun.Unpack(archive(t, link), t.TempDir(), 1); err == nil {
		t.Error("a link was unpacked")
	}
	root := t.TempDir()
	if err := memberrun.Unpack(archive(t, file("a")), root, 1); err != nil {
		t.Fatal(err)
	}
	if err := memberrun.Unpack(archive(t, file("a")), root, 1); err == nil {
		t.Error("an existing file was replaced")
	}
	if err := memberrun.Unpack(archive(t, file("a"), file("b")), filepath.Join(root, "two"), 1); err == nil {
		t.Error("files over the budget were unpacked")
	}
}
