package host

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"guildbotics/go/internal/vm"
)

// writeArchive writes files, name and text pairs, as a tar archive at path.
func writeArchive(t *testing.T, path string, files [][2]string, compressed bool) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, file := range files {
		header := &tar.Header{Name: file[0], Size: int64(len(file[1])), Mode: 0o644, Typeflag: tar.TypeReg,
			Format: tar.FormatGNU}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(file[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := archive.Bytes()
	if compressed {
		data = gzipped(t, data)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestDockerAndOCIMetadataAreCheckedBeforeLoading(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "image.tar")
	for _, compressed := range []bool{false, true} {
		for _, files := range [][][2]string{
			{{"manifest.json", `[{"Config":"config.json"}]`}, {"config.json", `{"architecture":"arm64"}`}},
			{{"index.json", `{"manifests":[{"platform":{"architecture":"arm64"}}]}`}},
			{
				{"index.json", `{"manifests":[{"digest":"sha256:manifest"}]}`},
				{"blobs/sha256/manifest", `{"config":{"digest":"sha256:config"}}`},
				{"blobs/sha256/config", `{"architecture":"arm64"}`},
			},
			{
				{"index.json", `{"manifests":[{"digest":"sha256:index"}]}`},
				{"blobs/sha256/index", `{"manifests":[{"digest":"sha256:manifest"}]}`},
				{"blobs/sha256/manifest", `{"config":{"digest":"sha256:config"}}`},
				{"blobs/sha256/config", `{"architecture":"arm64"}`},
			},
			// Names are compared as paths.
			{
				{"index.json", `{"manifests":[{"digest":"sha256:manifest"}]}`},
				{"blobs//sha256/manifest", `{"config":{"digest":"sha256:config"}}`},
				{"blobs/./sha256/config", `{"architecture":"arm64"}`},
			},
		} {
			writeArchive(t, path, files, compressed)
			if architecture, err := ArchiveArchitecture(path); architecture != "arm64" || err != nil {
				t.Errorf("%v %q: %q %v", compressed, files, architecture, err)
			}
			if err := CheckArchive(path, "arm64"); err != nil {
				t.Error(err)
			}
			want := &vm.Failure{Key: "intelligences.agent_environment.image.wrong_architecture",
				Params: []string{"path", path, "architecture", "arm64", "device", "amd64"}}
			if err := CheckArchive(path, "amd64"); !reflect.DeepEqual(err, want) {
				t.Errorf("%v %q: %v", compressed, files, err)
			}
		}
	}
}

func TestAnAbsentCPUPassesButUnreadableMetadataIsAnError(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "image.tar")
	writeArchive(t, path, [][2]string{{"manifest.json", `[{"Config":"config.json"}]`}, {"config.json", "{}"}}, false)
	if err := CheckArchive(path, "amd64"); err != nil {
		t.Error(err)
	}
	for _, files := range [][][2]string{
		{},
		{{"manifest.json", "not json"}},
		{{"manifest.json", `[{"Config":"missing.json"}]`}},
		{{"index.json", `{"manifests":[{"digest":null}]}`}},
		// "./a" is not "a".
		{{"manifest.json", `[{"Config":"config.json"}]`}, {"./config.json", `{"architecture":"arm64"}`}},
	} {
		writeArchive(t, path, files, false)
		if architecture, err := ArchiveArchitecture(path); err == nil {
			t.Errorf("%q: %q", files, architecture)
		}
	}
	if err := os.WriteFile(path, []byte("not tar"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ArchiveArchitecture(path); err == nil {
		t.Error("read a file that is no tar")
	}
	failure, ok := CheckArchive(path, "amd64").(*vm.Failure)
	if !ok || failure.Key != "intelligences.agent_environment.image.unreadable_archive" || failure.Params[1] != path {
		t.Errorf("%#v", failure)
	}
}

// The runtime gets the first gzip member, unpacked to a file of its own.
func TestAGzipArchiveIsUnpackedToAFileOfItsOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "image.tar")
	plain := writeArchive(t, path, [][2]string{{"index.json", `{"manifests":[]}`}}, false)
	if unpacked, err := UncompressedArchive(path, dir); unpacked != "" || err != nil {
		t.Errorf("plain tar: %q %v", unpacked, err)
	}
	if err := os.WriteFile(path, append(gzipped(t, plain), gzipped(t, []byte("second member"))...), 0o600); err != nil {
		t.Fatal(err)
	}
	unpacked, err := UncompressedArchive(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(unpacked); !bytes.Equal(data, plain) || err != nil {
		t.Errorf("unpacked %d bytes, %v", len(data), err)
	}
	if filepath.Dir(unpacked) != dir {
		t.Errorf("unpacked to %s", unpacked)
	}
}
