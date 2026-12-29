package environment

import (
	"os/exec"
	"strings"
	"testing"
)

const areaNamespaces = "unshare --user --map-root-user --mount --pid --net --fork"

// An AI CLI makes a sandbox of its own inside a work, and nothing there, its
// root included, reaches what controls the whole VM. A user namespace stands
// in for the VM and its root.
func TestAWorkMakesASandboxButDoesNotControlTheVM(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("sh", "-c", areaNamespaces+" --mount-proc true").CombinedOutput(); err != nil {
		t.Skipf("user namespaces are not available: %s", out)
	}
	python, err := exec.LookPath("python3.15")
	if err != nil {
		python = "python3"
	}
	// The area gets the files of this Python, wherever they and its links are.
	found, err := exec.Command(python, "-I", "-c", "import os, sys; os.setns; "+
		"print(os.path.realpath(sys.executable), os.path.realpath(sys.base_prefix), sep='\\n', end='')").CombinedOutput()
	if err != nil {
		t.Skipf("Python 3.12 or later is not available: %v %s", err, found)
	}
	python, prefix, _ := strings.Cut(string(found), "\n")
	for name, want := range map[string]string{
		"covered": "sandbox yes\nsysctl read-only yes\ncgroup no\nCapBnd:\t0000000080000000\ncovered first old\n",
		// No work starts where a /proc of the VM cannot be removed.
		"left": "",
	} {
		t.Run(name, func(t *testing.T) {
			testArea(t, python, prefix, name, want)
		})
	}
}

func testArea(t *testing.T, python, prefix, vmProc, want string) {
	dir := t.TempDir()
	paths := strings.NewReplacer("/proc/sys/net/ipv6/conf/all/disable_ipv6", "/dev/null",
		"/run/", dir+"/run/", "/works", dir+"/works", "/sys/fs/cgroup", dir+"/groups",
		`"/work-" + work`, `""`, "/opt/guildbotics/venv/bin/python", python)
	// microsandbox starts the VM on a root that covers another, with its own
	// /proc.
	const layers = `
import ctypes, os, sys
libc, vm_proc = ctypes.CDLL(None), sys.argv[-1]
def mount(source, target, kind=None, flags=0):
    if libc.mount(source, target, kind, flags, None):
        raise OSError(target)
os.chdir(sys.argv[2])
for path in ("low", "run/netns", "run/areas", "groups/work-one"):
    os.makedirs(path)
for path in ("groups/cgroup.procs", "run/netns/one", "run/areas/one"):
    open(path, "w").close()
mount(b"low", b"low", b"tmpfs")
os.chdir("low")
os.mkdir("old")
if libc.pivot_root(b".", b"old"):
    raise OSError("pivot_root")
os.mkdir("first")
mount(b"first", b"first", b"tmpfs")
os.mkdir("first/proc")
os.mkdir("first/vm")
mount(b"proc", b"first/proc", b"proc")
for source, target, inside in ((b"old", b"first/vm", "first"), (b".", b"/", "vm"), (b".", b"/", ".")):
    mount(source, target, flags=8192)  # MS_MOVE
    if vm_proc == "left" and inside == "vm":
        mount(b"proc", b"/old", b"proc")
    os.chdir(inside)
os.chroot(".")
os.execv("/bin/sh", ["sh", "-ec", sys.argv[1], "sh", *sys.argv[2:]])
`
	const script = `
dir=$1 boot=$2 helper=$3 python=$4 prefix=$5
cd "$dir"
sh -ec "$boot" sh boot "" ""
unshare --net=run/netns/one true
unshare --mount=run/areas/one --propagation private sh -ec '
	mount -t tmpfs work low
	cd low
	mkdir dev proc mnt old
	mount --bind /proc proc
	mount --rbind /dev dev
	for d in /usr /opt /bin /sbin /lib /lib64; do
		if [ -L $d ]; then cp -P $d .; elif [ -d $d ]; then mkdir .$d; mount --rbind $d .$d; fi
	done
	mkdir -p "./$1"
	mount --rbind "$1" "./$1"
	pivot_root . old
	umount -l old
	umount proc' sh "$prefix"
"$python" -I -c "$helper" start one true 127.0.0.1
"$python" -I -c "$helper" enter one / sh -c '
	try() { if "$@" 2>/dev/null; then echo yes; else echo no; fi; }
	nested="unshare --user --map-root-user --mount --pid --net --fork"
	echo sandbox $(try $nested true)
	echo sysctl read-only $(try grep -q " /proc/sys ro," /proc/self/mountinfo)
	echo cgroup $(try $nested --cgroup true)
	grep CapBnd /proc/self/status'
# The host of the test may cover a /proc too, which only its root can remove.
# See what the area covers instead of mounting a new one.
exec "$python" -I -c '
import ctypes, os, sys
with open(sys.argv[1], "rb") as ns:
    os.setns(ns.fileno())
    ctypes.CDLL(None).umount2(b"/", 2)
    os.setns(ns.fileno())
print("covered", *sorted(os.listdir("/")))' "$dir/run/areas/one"
`
	args := append(strings.Fields(areaNamespaces), "--mount-proc", python, "-I", "-c", layers, script,
		dir, paths.Replace(areaScript), paths.Replace(areaHelper), python, prefix, vmProc)
	cmd := exec.Command(args[0], args[1:]...)
	out, err := cmd.CombinedOutput()
	if (err == nil) != (want != "") || string(out) != want {
		t.Fatalf("%v\n%s", err, out)
	}
}
