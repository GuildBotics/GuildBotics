# Invoked as root in the dedicated VM. Never pass work paths as shell code.
set -eu
# Deleted blocks are reusable inside the VM even without host discard.
# Keep diagnostics off stdout, which carries the removal status.
trim() {
  fstrim "$1" >&2 || :
}
case "$1" in
boot)
  mkdir -p /run/areas /works/kept /login/projects "$2"
  mount --bind /run/areas /run/areas
  mount --make-private /run/areas
  mount -t tmpfs login "$2"
  mkdir "$2/.claude"
  mount --bind /login "$2/.claude"
  chown "$3:" "$2" /login
  [ -e /sys/fs/cgroup/cgroup.procs ] || mount -t cgroup2 none /sys/fs/cgroup
  echo "+memory +cpuset" > /sys/fs/cgroup/cgroup.subtree_control
  rm -rf /works/runs
  mkdir /works/runs
  exit 0
  ;;
esac
id=$2
g=/sys/fs/cgroup/work-$id
a=/works/runs/$id
x=/exchange/$id
ns=/run/areas/$id
case "$1" in
make)
  mkdir "$g"
  echo $(($3 * 1048576)) > "$g/memory.max"
  echo 1 > "$g/memory.oom.group"
  total=$(nproc)
  count=$4
  [ "$count" -le "$total" ] || count=$total
  i=0 cpus=
  while [ "$i" -lt "$count" ]; do
    cpus=$cpus,$((($5 * count + i) % total))
    i=$((i+1))
  done
  echo "${cpus#,}" > "$g/cpuset.cpus"
  mkdir -p "$a/upper" "$a/temp" "$a/root" "$a/home" "$a/tmp"
  chown "$8:" "$a/home"
  chmod 1777 "$a/tmp"
  # Clear only idle member caches when less than a quarter remains.
  if df -Pk /caches | awk 'NR == 2 {low = $4 * 4 < $2} END {exit !low}'; then
    for cache in /caches/*; do
      [ -d "$cache" ] || continue
      [ "${cache##*/}" != lost+found ] || continue
      for marker in /works/runs/*/using-"${cache##*/}"; do
        if [ -e "$marker" ]; then continue 2; fi
      done
      rm -rf "$cache"
    done
    trim /caches
  fi
  : > "$ns"
  shift 5
  exec unshare --mount="$ns" --propagation private sh -ec '
    a=$1 x=$2 home=$3 login=$4 user=$5
    shift 5
    mount -t overlay work -o "lowerdir=/,upperdir=$a/upper,workdir=$a/temp" "$a/root"
    cd "$a/root"
    for d in /proc /sys /dev "$login"; do
      mkdir -p ".$d"
      mount --rbind "$d" ".$d"
    done
    mount -t tmpfs none ./run
    for file in $(cut -d" " -f5 /proc/self/mountinfo | grep "^/etc/" || true); do
      mount --bind "$file" ".$file"
    done
    mount --bind "$a/home" ".$home"
    mount --bind "$a/tmp" ./tmp
    while [ "$#" -gt 0 ]; do
      dest=.$3
      case "$1" in
        ro|rw)
          src=$x/$2
          chmod -R a+rX "$src"
          if [ "$1" = rw ]; then chmod -R a+rwX "$src"; fi
          ;;
        keep|cache)
          src=/works/kept/$2
          if [ "$1" = cache ]; then src=/caches/$2; fi
          mkdir -p "$src"
          touch "$a/using-$2"
          ;;
        private) src=$a/$2; mkdir "$src" ;;
      esac
      mkdir -p "$dest"
      mount --bind "$src" "$dest"
      if [ "$1" = ro ]; then mount -o remount,bind,ro "$dest"; fi
      shift 3
    done
    mkdir .old
    pivot_root . .old
    umount -l /.old
    rmdir /.old
  ' sh "$a" "$x" "$@"
  ;;
enter)
  echo $$ > "$g/cgroup.procs"
  user=$3 cwd=$4
  shift 4
  exec nsenter --mount="$ns" sh -ec '
    cd "$1"
    user=$2; shift 2
    exec setpriv --reuid "$user" --regid "$user" --clear-groups -- "$@"
  ' sh "${cwd:-/}" "$user" "$@"
  ;;
usage)
  sed -n 's/^usage_usec //p' "$g/cpu.stat"
  cat "$g/memory.peak"
  ;;
remove)
  for marker in /works/runs/*/using-"$id"; do
    if [ -e "$marker" ]; then echo busy; exit 0; fi
  done
  rm -rf "/works/kept/$id" "/caches/$id"
  trim /caches
  trim /works
  ;;
stop)
  if [ -d "$g" ]; then
    echo 1 > "$g/cgroup.kill"
    until grep -qx "populated 0" "$g/cgroup.events"; do sleep 0.01; done
    rmdir "$g"
  fi
  if mountpoint -q "$ns"; then umount "$ns"; fi
  rm -f "$ns"
  rm -rf "$a" "$x"
  trim /works
  ;;
esac
