package executor

import (
	"fmt"
	"strings"

	"guildbotics/go/internal/runner/ci"
)

const (
	// IOMount is where the transfer directory (JobRun.IO) is mounted in the
	// microVMs that prepare and collect /work.
	IOMount = "/.branvil-io"
	// cacheMount is where the collector mounts a new cache disk when saving.
	// microsandbox names a disk after its mount point and refuses a name
	// with other than letters, digits, _ and -, so the path has no ".".
	cacheMount = "/branvil-cache"
	// Checkout is the archive of the transfer directory unpacked into /work.
	Checkout = "checkout.tar"
	// members are the names of the checkout's members, as the bytes of their
	// headers, one per line (workspace.ListMembers).
	members = "checkout.members"
	// Artifacts is the archive of the transfer directory the artifacts are
	// collected into from /work.
	Artifacts = "artifacts.tar"
	// cacheDropped and cacheUngrown are the marks the preparing microVM
	// leaves in the transfer directory when /work could not keep the cache
	// entry it started from, and when the image has no resize2fs to grow the
	// entry's file system to the disk.
	cacheDropped = "cache.dropped"
	cacheUngrown = "cache.ungrown"
	// cacheKept holds the KiB used on the cache disk after the collecting
	// microVM copied the cached paths and flushed the disk. Without this
	// mark the disk is discarded.
	cacheKept = "cache.kept"
	// groupMiB is an ext4 block group: 32768 blocks of 4 KiB.
	groupMiB = 128
)

// divCeil is a / b rounded up.
func divCeil(a, b uint64) uint64 { return a/b + min(a%b, 1) }

// neededMiB is the room a job's /work needs: the quota, plus twice the
// checkout's archive (a disk's blocks and inodes hold many small files in
// more than the archive's bytes) and room for the file system, plus the
// bytes of data the cache entry's image already holds.
func neededMiB(quotaMiB, checkout, cached uint64) uint64 {
	return quotaMiB + 2*divCeil(checkout, 1<<20) + 256 + divCeil(cached, 1<<20)
}

// workDiskMiB is the size of a job's /work, which the checkout's archive is
// unpacked into: what it needs, rounded up to whole ext4 block groups. msb
// refuses a disk whose last, partial group is too small for its metadata
// (16642 MiB, the default quota with a small checkout, ends in a group of
// 2 MiB).
func workDiskMiB(quotaMiB, checkout, cached uint64) uint64 {
	return divCeil(neededMiB(quotaMiB, checkout, cached), groupMiB) * groupMiB
}

// shellQuote is value as one single-quoted word of the shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// eachPath is a shell loop over paths, quoted, that sets q to each without
// its trailing / and link to the first of its components but the last that
// is a symbolic link, if any; the commands body run for each, in the
// current directory.
func eachPath(paths []string, body string) string {
	var s strings.Builder
	s.WriteString("set -f\nfor p in")
	for _, p := range paths {
		s.WriteString(" " + shellQuote(p))
	}
	const check = `[ -n "$link" ] || [ -z "$c" ] || [ ! -h "./$c" ] || link=$c; c=${c:+$c/}$part`
	fmt.Fprintf(&s, "; do\n  q=${p%%/}; c=; link=\n  IFS=/; for part in $q; do %s; done; unset IFS\n%s\ndone\nset +f\n", check, body)
	return s.String()
}

// restore is how /work starts from a cache entry's image: whether its file
// system is smaller than the disk, whether it leaves the quota without
// growing, and its size.
type restore struct {
	grow        bool
	ungrownFits bool
	fsMiB       uint64
}

// prepareScript unpacks the checkout into work, a disk msb gives to root.
// When the disk is a cache entry's image (r), which holds the cached paths
// only, the checkout goes over them, after its file system was grown to the
// whole disk when it is smaller (an image without resize2fs keeps the
// entry's file system when that still leaves the quota, and cacheUngrown
// says so). Should the growing fail, should a member of the checkout's
// archive (.git included) be at or below a symbolic link of the entry
// (unpacking would write through it, wherever it points: the members and the
// entry's links, both as raw bytes and whatever their number, meet in awk;
// a find that fails, which then prints no last /, and a link whose path
// holds a newline anywhere, which a line cannot carry, count as links
// there), or should the checkout not unpack over them, it stops there and
// cacheDropped says so: the runner then prepares a new, empty disk without
// the entry. The entry's other links stay; a cached path through a link of
// the commit gets no entry (workspace.Tree.LinkOn). Otherwise it hands work
// to the job's user, and flushes: microsandbox stops the microVM when its
// command ends, and what the guest has not written to the disk can be lost.
func prepareScript(work, io string, r *restore) string {
	unpack := fmt.Sprintf("tar -xf %s/%s -C %s", io, Checkout, work)
	var s strings.Builder
	s.WriteString("set -e\n")
	if r != nil {
		without := "false"
		if r.ungrownFits {
			without = fmt.Sprintf("echo ungrown >%s/%s", io, cacheUngrown)
		}
		grown := "true"
		if r.grow {
			grown = fmt.Sprintf(`if command -v resize2fs >/dev/null; then resize2fs "$(df -P %s | awk 'NR == 2 {print $1}')" >/dev/null; else %s; fi`, work, without)
		}
		// Every component of every member against the entry's links.
		below := fmt.Sprintf(`(cd %s && nl=$(printf '\nx') && nl=${nl%%x} && [ "$(find . -type l -path "*$nl*" && echo /)" = / ] && awk 'BEGIN { f = "find . -type l && echo /"; while ((f | getline l) > 0) { if (l == "/") done = 1; sub(/^\.\//, "", l); link[l] = 1 } if (!done) bad = 1 } { n = split($0, c, "/"); q = ""; for (i = 1; i <= n; i++) { if (c[i] == "") continue; q = (q == "") ? c[i] : (q "/" c[i]); if (q in link) bad = 1 } } END { exit bad }' %s/%s)`, work, io, members)
		fmt.Fprintf(&s, "grown() { %s; }\nif ! grown || ! %s || ! %s; then\n  echo dropped >%s/%s\n  exit 0\nfi\n", grown, below, unpack, io, cacheDropped)
	} else {
		s.WriteString(unpack + "\n")
	}
	fmt.Fprintf(&s, "chown -R %d:%d %s\nsync\n", ci.JobUserID, ci.JobUserID, work)
	return s.String()
}

// keepScript streams the selected paths into the new cache disk. The
// producer's success mark and the extractor's exit status both gate
// cacheKept.
func keepScript(disk, io string, cached []string) string {
	packed := io + "/" + cacheKept + ".packed"
	return fmt.Sprintf("%srm -f %s\nif [ $# -gt 0 ]; then\n  { tar -cf - \"$@\" && : >%s; } | tar -xpf - -C %s\n  [ -f %s ]\nfi\nsync\nused=$(df -Pk %s | awk 'NR == 2 {print $3}')\n[ -n \"$used\" ]\necho \"$used\" >%s/%s\n",
		pickPaths(cached), packed, packed, disk, packed, disk, io, cacheKept)
}

// pickPaths selects paths relative to the working directory without
// following links.
func pickPaths(paths []string) string {
	return "set --\n" + eachPath(paths,
		`  if [ -z "$link" ] && { [ -e "./$q" ] || [ -h "./$q" ]; }; then set -- "$@" "./$q"; fi`)
}

// packScript packs those of paths (relative to the current directory) that
// exist and go through no link (one at the end is packed as a link) into the
// archive name of the directory io, an empty archive when there are none,
// written in large blocks (writes through a mount are slow one by one) and
// flushed (conv=fsync: the microVM is removed once it ended, and a write
// that does not reach io fails dd). It is written as <name>.part and gets
// its name only once tar (whose status the pipeline loses, so it leaves
// <name>.packed) and dd succeeded: a failure, of any of them or of the
// marks, leaves no archive by that name.
func packScript(io, name string, paths []string) string {
	done := io + "/" + name + ".packed"
	part := io + "/" + name + ".part"
	return fmt.Sprintf("%srm -f %s\nif [ $# -gt 0 ]; then\n  { tar -cf - \"$@\" && : >%s; } | dd of=%s obs=4194304 conv=fsync 2>/dev/null || rm -f %s\nelse\n  dd if=/dev/zero of=%s bs=10240 count=1 conv=fsync 2>/dev/null && : >%s || rm -f %s\nfi\nif [ -f %s ]; then mv %s %s/%s; fi\n",
		pickPaths(paths), done, done, part, done, part, done, done, done, part, io, name)
}

// collectScript packs artifacts of work into their archive in io, which is
// not there when it failed, then saves the cached paths to the new disk
// (keepScript) when requested (cache is the disk's mount and the cached
// paths), in a shell of their own: cacheKept says that all of it succeeded
// (and what the disk holds), and a failure of it only keeps the disk out of
// the cache. A failure of the script itself (work not there, a mark that
// cannot be removed, the rename) fails it, and the host keeps nothing.
func collectScript(work, io string, artifacts []string, cache *cacheSave) string {
	s := fmt.Sprintf("set -e\ncd %s\n", work)
	if len(artifacts) > 0 {
		s += packScript(io, Artifacts, artifacts)
	}
	if cache != nil {
		// No cached path holds a ':' (ci.CheckRelative): none ends the
		// here-document.
		s += fmt.Sprintf("sh -e <<'BRANVIL:KEEP' || :\n%sBRANVIL:KEEP\n", keepScript(cache.disk, io, cache.paths))
	}
	return s
}

// cacheSave is where the collector saves the cached paths.
type cacheSave struct {
	disk  string
	paths []string
}

// jobScript is the shell script a job runs: a flush when it exits (as for
// the helpers, the microVM stops when it ends), HOME moved to /tmp/home when
// the user cannot write the one the image gives it (or it has none), then
// each command in its own shell.
func jobScript(commands []string) string {
	var s strings.Builder
	s.WriteString("trap sync EXIT\n")
	s.WriteString("[ -w \"$HOME\" ] || { export HOME=/tmp/home; mkdir -p \"$HOME\"; }\n")
	for _, c := range commands {
		q := strings.ReplaceAll(c, "'", `'\''`)
		fmt.Fprintf(&s, "printf '\\n$ %%s\\n' '%s'\n/bin/sh -c '%s' || exit $?\n", q, q)
	}
	return s.String()
}

// afterDrive is dir without its drive (C:) when it is a Windows drive path.
func afterDrive(dir string) string {
	if len(dir) >= 3 && isASCIILetter(dir[0]) && dir[1] == ':' && dir[2] == '\\' {
		return dir[2:]
	}
	return dir
}

func isASCIILetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// PlainPath is the spelling of the canonical directory dir that Git
// accepts: a plain Windows drive path in place of the verbatim \\?\ form,
// only if resolve (which canonicalizes) finds that it names the same
// canonical directory. A component ending in a dot or a space does not, nor
// does a UNC share.
func PlainPath(dir string, resolve func(string) (string, error)) (string, error) {
	plain, ok := strings.CutPrefix(dir, `\\?\`)
	if !ok {
		return dir, nil
	}
	if len(afterDrive(plain)) < len(plain) {
		if resolved, err := resolve(plain); err == nil && resolved == dir {
			return plain, nil
		}
	}
	return "", fmt.Errorf("%s has no drive path naming it", dir)
}
