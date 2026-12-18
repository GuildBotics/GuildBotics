package member

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/environment"
)

func TestGuestImportsMountedCodeFromCheckout(t *testing.T) {
	root := t.TempDir()
	setup := exec.Command("python3", "-c", `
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
	check := func(argv []string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(root, "venv/bin/python"), argv[1:]...)
		cmd.Dir = filepath.Join(root, "checkout")
		cmd.Env = []string{"HOME=" + root}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), filepath.Join(root, environment.CodeRoot, "guest")+"/") {
			t.Errorf("%v: %v: %s", argv, err, out)
		}
	}
	check(environment.EntryArgv)
	check(environment.GuestArgv("guildbotics.guest.attachment_upload", "file", "123"))
	check(environment.GuestArgv("guildbotics.guest.artifact_archive", "dest"))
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
