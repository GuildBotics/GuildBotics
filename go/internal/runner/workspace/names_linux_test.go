package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/runner/ci"
)

// A file whose name is not UTF-8 (Linux allows any bytes) is zipped under
// its lossy UTF-8 name, as the zip marks every name UTF-8.
func TestAnArtifactNameThatIsNotUTF8IsZippedLossily(t *testing.T) {
	work := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(work, "out"), 0o777))
	write(t, filepath.Join(work, "out", "r\xffe.txt"), "ok")
	budget := uint64(1 << 20)
	var notes []string
	packed, err := Pack(work, &ci.ArtifactDef{Name: "report", Paths: []string{"out/"}}, &budget, &notes)
	if err != nil || packed == nil {
		t.Fatal(packed, err)
	}
	if names := zipNames(t, packed.Data); !slices.Equal(names, []string{"out/r�e.txt"}) {
		t.Fatalf("%q", names)
	}
}
