package workspace

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
)

// zipNames are the file names of a zip made by zipWriter.
func zipNames(data []byte) []string {
	eocd := len(data) - 22
	count := int(binary.LittleEndian.Uint16(data[eocd+10:]))
	pos := int(binary.LittleEndian.Uint32(data[eocd+16:]))
	var names []string
	for range count {
		n := int(binary.LittleEndian.Uint16(data[pos+28:]))
		names = append(names, base.UTF8Lossy(data[pos+46:pos+46+n]))
		pos += 46 + n
	}
	return names
}

func TestWritesAZipUnzipReads(t *testing.T) {
	var out bytes.Buffer
	z := newZipWriter(&out)
	must(t, z.add("a.txt", bytes.NewReader([]byte("hello\n"))))
	must(t, z.add("dir/b.txt", bytes.NewReader([]byte("world\n"))))
	must(t, z.finish())
	data := out.Bytes()
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		t.Fatalf("%q", data[:4])
	}
	if names := zipNames(data); !slices.Equal(names, []string{"a.txt", "dir/b.txt"}) {
		t.Fatal(names)
	}
	// Every member is stored, UTF-8 named, of 1980-01-01 00:00, a regular
	// file of Unix, with no extra field (archive/zip writes none of these
	// for ASCII names).
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	for _, f := range archive.File {
		if f.Method != zip.Store || f.Flags != utf8Flag || f.ModifiedDate != dosDate || f.ModifiedTime != 0 ||
			len(f.Extra) != 0 || f.CreatorVersion != 3<<8|20 || f.ExternalAttrs != 0o100644<<16 {
			t.Fatalf("%+v", f.FileHeader)
		}
	}
	// `unzip -t` verifies CRCs and structure when it is installed.
	unzip, err := exec.LookPath("unzip")
	if err != nil {
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "t.zip")
	must(t, os.WriteFile(path, data, 0o666))
	if out, err := base.Command(context.Background(), unzip, []string{"-t", path}, []string{}, dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
