package member

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/environment"
)

func checkMountedGuest(t *testing.T, module string, argv []string) {
	t.Helper()
	if len(argv) == 0 || argv[0] != "/opt/guildbotics/venv/bin/python" {
		t.Fatalf("unexpected guest interpreter: %v", argv)
	}
	// Python prints real paths, and finds its standard library from a venv only
	// when the venv is made by the real interpreter: both can be symlinks.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if python, err = filepath.EvalSymlinks(python); err != nil {
		t.Fatal(err)
	}
	setup := exec.Command(python, "-c", `
import venv
from pathlib import Path
venv.create("venv")
code = Path("opt/guildbotics/code")
site = next(Path("venv/lib").glob("python*/site-packages"))
(site / "guildbotics.pth").write_text(str(code.resolve()))
for base in (code, Path("checkout")):
    guest = base / "guildbotics/guest"
    guest.mkdir(parents=True)
    (guest.parent / "__init__.py").touch()
    for name in ("entry", "attachment_upload", "artifact_archive"):
        (guest / f"{name}.py").write_text("print(__file__)")
`)
	setup.Dir = root
	if out, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cmd := exec.Command(filepath.Join(root, "venv/bin/python"), argv[1:]...)
	cmd.Dir = filepath.Join(root, "checkout")
	cmd.Env = []string{"HOME=" + root}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != filepath.Join(root, environment.CodeRoot, "guest", module+".py") {
		t.Errorf("%v: %v: %s", argv, err, out)
	}
}

func TestGuestImportsMountedCodeFromCheckout(t *testing.T) {
	checkMountedGuest(t, "entry", environment.EntryArgv)
}
