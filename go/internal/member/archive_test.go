package member

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func testZip(t *testing.T, names ...string) *bytes.Reader {
	t.Helper()
	var body bytes.Buffer
	z := zip.NewWriter(&body)
	for _, name := range names {
		file, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, "details"); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(body.Bytes())
}

func TestArtifactValidatesEntriesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		names []string
		key   string
	}{
		{[]string{"nested/safe.txt", "../outside"}, "artifact_path"},
		{[]string{"same", "same"}, "artifact_duplicate"},
		{[]string{"x/y", "x\\y"}, "artifact_duplicate"},
	} {
		dst := filepath.Join(t.TempDir(), "output")
		archive := testZip(t, tc.names...)
		_, err := ExtractArtifact(dst, archive, archive.Size())
		refusal, ok := errors.AsType[*Error](err)
		if !ok || refusal.Key != "cli.member."+tc.key {
			t.Fatalf("%q: %v", tc.names, err)
		}
		if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination written before validation: %v", err)
		}
	}
}

func TestArtifactAndAttachmentDoNotReplaceFiles(t *testing.T) {
	// macOS reaches the temporary directory through /var, which host paths spell /private/var.
	dst, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	archive := testZip(t, "folder/details.txt")
	paths, err := ExtractArtifact(dst, archive, archive.Size())
	if err != nil || len(paths) != 1 || paths[0] != filepath.Join(dst, "folder", "details.txt") {
		t.Fatalf("%v %v", paths, err)
	}
	if _, err := ExtractArtifact(dst, archive, archive.Size()); err == nil || err.Error() != "cli.member.artifact_exists" {
		t.Fatal(err)
	}
	file, err := SaveAttachment(dst, "", "image-id", strings.NewReader("existing"))
	if err != nil || filepath.Base(file) != "image-id" {
		t.Fatalf("%s %v", file, err)
	}
	if _, err := SaveAttachment(dst, "", "image-id", strings.NewReader("replacement")); err == nil || err.Error() != "cli.member.attachment_exists" {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "existing" {
		t.Fatalf("%q %v", data, err)
	}
}

func TestArtifactRejectsInvalidArchivesAndOversizedCentralEntries(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "output")
	if _, err := ExtractArtifact(dst, strings.NewReader("invalid zip"), 11); err == nil || err.Error() != "cli.member.artifact_invalid" {
		t.Fatal(err)
	}
	var body bytes.Buffer
	z := zip.NewWriter(&body)
	header := &zip.FileHeader{Name: "large", Method: zip.Store, UncompressedSize64: MaxArtifactBytes + 1}
	if _, err := z.CreateRaw(header); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractArtifact(dst, bytes.NewReader(body.Bytes()), int64(body.Len())); err == nil || err.Error() != "cli.member.artifact_too_large" {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
