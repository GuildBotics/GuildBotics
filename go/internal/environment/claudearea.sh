# Invoked as root in the dedicated VM. Never pass work paths as shell code.
set -eu
# Deleted blocks are reusable inside the VM even without host discard.
# Keep diagnostics off stdout, which carries the removal status.
trim() {
  fstrim "$1" >&2 || :
}
case "$1" in
boot)
  echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6
  mkdir -p /run/areas /works/kept
  mount --bind /run/areas /run/areas
  mount --make-private /run/areas
  if [ -n "$2" ]; then
    mkdir -p /login/projects "$2"
    mount -t tmpfs login "$2"
    mkdir "$2/.claude"
    mount --bind /login "$2/.claude"
    chown "$3:" "$2" /login
  else
    # Work runs as root here, which in namespaces of its own could mount its
    # cgroup and lift the limits.
    echo 0 > /proc/sys/user/max_cgroup_namespaces
  fi
  [ -e /sys/fs/cgroup/cgroup.procs ] || mount -t cgroup2 none /sys/fs/cgroup
  echo "+memory +cpuset" > /sys/fs/cgroup/cgroup.subtree_control
  rm -rf /works/runs
  mkdir /works/runs
  exit 0
  ;;
esac
id=$2
g=/sys/fs/cgroup/work-$id
probe=/sys/fs/cgroup/probe-$id
a=/works/runs/$id
x=/exchange/$id
ns=/run/areas/$id
case "$1" in
make)
  mkdir "$g"
  # A missing probe group disables only the optional reading.
  command -v flock >/dev/null && mkdir "$probe" || :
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
    mount -t tmpfs none ./run
    if [ -n "$login" ]; then
      for d in /proc /sys /dev "$login"; do
        mkdir -p ".$d"
        mount --rbind "$d" ".$d"
      done
      for file in $(cut -d" " -f5 /proc/self/mountinfo | grep "^/etc/" || true); do
        mount --bind "$file" ".$file"
      done
    else
      # util-linux umount reads mountinfo even for a lazy detach.
      mount --bind /proc ./proc
      mount -t tmpfs none ./dev
      for d in null zero full random urandom tty; do
        touch "./dev/$d"
        mount --bind "/dev/$d" "./dev/$d"
      done
      mkdir ./dev/pts ./dev/shm
      mount -t devpts devpts -o newinstance,ptmxmode=0666,mode=0620 ./dev/pts
      ln -s pts/ptmx ./dev/ptmx
      ln -s /proc/self/fd ./dev/fd
      ln -s fd/0 ./dev/stdin
      ln -s fd/1 ./dev/stdout
      ln -s fd/2 ./dev/stderr
      chmod 1777 ./dev/shm
      cp -L /etc/hosts ./etc/hosts
      getent ahostsv4 host.microsandbox.internal | head -1 | cut -d" " -f1 | sed "s/$/ host.microsandbox.internal/" >> ./etc/hosts
      echo "nameserver 10.0.2.3" > ./etc/resolv.conf
    fi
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
      if [ -f "$src" ]; then
        mkdir -p "$(dirname "$dest")"
        touch "$dest"
      else
        mkdir -p "$dest"
      fi
      mount --bind "$src" "$dest"
      if [ "$1" = ro ]; then mount -o remount,bind,ro "$dest"; fi
      shift 3
    done
    mkdir .old
    pivot_root . .old
    umount -l /.old
    if [ -z "$login" ]; then umount /proc; fi
    rmdir /.old
  ' sh "$a" "$x" "$@"
  ;;
network)
  ip netns add "$id"
  host=$(getent ahostsv4 host.microsandbox.internal | head -1 | cut -d" " -f1)
  test -n "$host"
  ip netns exec "$id" sh -ec "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6; ip link set lo up"
  ip -n "$id" addr add "$host/32" dev lo
  # Keep every helper, including the namespace init, in this work group.
  mode=$3 helper=$4
  shift 4
  echo $$ > "$g/cgroup.procs"
  exec /opt/guildbotics/venv/bin/python -I -c "$helper" start "$id" "$mode" "$host" "$@"
  ;;
enter|probe)
  if [ "$1" = probe ]; then
    # Serialize admission with teardown, never with the member process.
    exec 9<"$a"
    flock 9
    g=$probe
    echo $((384 * 1048576)) > "$g/memory.max"
    echo 1 > "$g/memory.oom.group"
    echo 1000 > /proc/self/oom_score_adj
  fi
  echo $$ > "$g/cgroup.procs"
  if [ "$1" = probe ]; then exec 9<&-; fi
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
  # Terminate work first. A failing kill must not leave the other group
  # running, and neither wait may delay the other kill.
  failed=0
  if [ -d "$g" ]; then echo 1 > "$g/cgroup.kill" || failed=1; fi
  if [ -d "$probe" ]; then
    if [ -d "$a" ]; then
      exec 9<"$a"
      flock 9 || failed=1
    fi
    echo 1 > "$probe/cgroup.kill" || failed=1
  fi
  [ "$failed" = 0 ] || exit 1
  for group in "$g" "$probe"; do
    [ -d "$group" ] || continue
    until grep -qx "populated 0" "$group/cgroup.events"; do sleep 0.01; done
    rmdir "$group"
  done
  if [ -e "/run/netns/$id" ]; then ip netns del "$id"; fi
  rm -f "$ns.pid"
  if mountpoint -q "$ns"; then umount "$ns"; fi
  rm -f "$ns"
  rm -rf "$a" "$x"
  trim /works
  ;;
esac
