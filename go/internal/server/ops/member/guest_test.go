package member

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/environment"
)

func mountedGuestCheck(t *testing.T, module string) func([]string) {
	t.Helper()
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
	return func(argv []string) {
		t.Helper()
		if len(argv) == 0 || argv[0] != environment.EntryArgv[0] {
			t.Fatalf("unexpected guest interpreter: %v", argv)
		}
		cmd := exec.Command(filepath.Join(root, "venv/bin/python"), argv[1:]...)
		cmd.Dir = filepath.Join(root, "checkout")
		cmd.Env = []string{"HOME=" + root}
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != filepath.Join(root, environment.CodeRoot, "guest", module+".py") {
			t.Errorf("%v: %v: %s", argv, err, out)
		}
	}
}

func TestGuestImportsMountedCodeFromCheckout(t *testing.T) {
	check := mountedGuestCheck(t, "entry")
	check(environment.EntryArgv)
	for _, name := range []string{"member/reference.md", "commands/functions/handle_ticket.en.md", "commands/functions/handle_ticket.ja.md"} {
		data, err := os.ReadFile(filepath.Join("../../../../../guildbotics/templates", name))
		if err != nil {
			t.Fatal(err)
		}
		commands := strings.Split(string(data), environment.EntryArgv[0]+" ")[1:]
		if len(commands) == 0 {
			t.Fatalf("missing guest command in %s", name)
		}
		for _, part := range commands {
			args, _, _ := strings.Cut(part, "`")
			check(append([]string{environment.EntryArgv[0]}, strings.Fields(args)...))
		}
	}
}
