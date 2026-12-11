//go:build unix

package executor

import (
	"os/exec"
	"strings"
	"testing"
)

// python runs code with python3, isolated, with args.
func python(t *testing.T, code string, args ...string) {
	t.Helper()
	python3, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python3, append([]string{"-I", "-S", "-c", code}, args...)...)
	cmd.Env = []string{"PATH=" + systemPath}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// probeAndSave probes a guest whose tools are stubs: with and without
// losetup, and without a loop mount; then saves the cache where the probe
// found it can.
const probeAndSave = `
import os
import subprocess
import sys
from pathlib import Path

root = Path(sys.argv[1])
tools = root / "bin"
tools.mkdir()
(tools / "python3").symlink_to(sys.executable)

def tool(name, body):
    path = tools / name
    path.write_text("#!/bin/sh\nset -eu\n" + body)
    path.chmod(0o755)

for name in ["unshare", "umount", "sync"]:
    tool(name, "exit 0\n")
tool("mkfs.ext4", ': >"$3"\n')
env = {"PATH": str(tools), "TMPDIR": str(root)}
supported = 'test "$1 $2 $3 $4" = "-t ext4 -o loop" && test -f "$5" && test -d "$6"\n'
for case in ["standard", "without-losetup", "without-loop-mount"]:
    tool("mount", supported if case != "without-loop-mount" else "exit 1\n")
    if case == "standard":
        tool("losetup", "exit 99\n")
    else:
        (tools / "losetup").unlink(missing_ok=True)
    subprocess.run(["/bin/sh", "-c", sys.argv[2]], env=env, check=True)
    assert (root / "ram-workspace.probed").is_file(), case
    marker = root / "ram-cache.probed"
    assert marker.is_file() == (case != "without-loop-mount"), case
    if marker.is_file():
        marker.unlink()
        work, returned, cache = (root / (case + suffix) for suffix in [".work", ".return", ".cache"])
        work.mkdir()
        returned.mkdir()
        (work / "output").write_text(case)
        (returned / "cache.raw").touch()
        os.environ.update(env)
        guest = {"__name__": "fixture"}
        exec(sys.argv[3], guest)
        guest.update(WORK=work, RETURN=returned, CACHE=cache)
        guest["save_cache"](
            f'IFS= read -r data <output || :; printf "%s" "$data" >"{cache}/output"; '
            f'printf "1\\n" >"{returned}/cache-result/cache.kept"'
        )
        assert (cache / "output").read_text() == case
        assert (returned / "cache.kept").read_text() == "1\n"
`

func TestCacheProbeAndSaveUseMountWithoutLosetup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	preparation := strings.ReplaceAll(probe("set -e\n", true), IOMount, shellQuote(dir))
	python(t, probeAndSave, dir, preparation, supervisor)
}

// collectArtifacts collects artifacts from a work directory, one of them
// in an overlay's upper layer, then waits for a cache that never comes.
const collectArtifacts = `
root = Path(sys.argv[1])
WORK, RETURN = root / "work", root / "returned"
upper = root / "upper"
for directory in [WORK / "out/cache", RETURN, upper]:
    directory.mkdir(parents=True, exist_ok=True)
(WORK / "out/cache/stale").write_text("old")
(WORK / "out/cache/deleted").write_text("old")
(WORK / "out/report").write_text("old")
(WORK / "out/unchanged").write_text("old")
(WORK / "out/link").symlink_to(root)
from unittest.mock import patch
paths = ["out", "out/cache/current", "out/link/work/out/report"]
layers = {WORK / "out/cache": upper}
before = {path: identity(path) for path in files(paths) if produced(path, layers) is None}
(WORK / "out/cache/deleted").unlink()
(WORK / "out/cache/current").write_text("new")
(upper / "current").write_text("new")
(WORK / "out/report").write_text("new report")
collect(paths, layers, before)
with tarfile.open(RETURN / "artifacts.tar") as tar:
    assert set(tar.getnames()) == {"out/cache/current", "out/report"}, tar.getnames()
    assert tar.extractfile("out/cache/current").read() == b"new"
    assert tar.extractfile("out/report").read() == b"new report"
with patch("time.monotonic", side_effect=[0, 60]), patch("__main__.run") as mount:
    try:
        save_cache("true")
    except TimeoutError:
        pass
    else:
        raise AssertionError("a missing cache provisioning response must stop the wait")
    assert (RETURN / "cache.requested").is_file()
    assert not (RETURN / "cache.kept").exists()
    mount.assert_not_called()
`

func TestRAMArtifactsContainOnlyCurrentFilesAndDoNotFollowLinks(t *testing.T) {
	t.Parallel()
	code := strings.Replace(supervisor, "if __name__ == \"__main__\":", "if False:", 1) + "\n" + collectArtifacts
	python(t, code, t.TempDir())
}
