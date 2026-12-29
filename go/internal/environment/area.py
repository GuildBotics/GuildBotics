"""Run inside the VM, outside the writable work tree."""

import asyncio
import ctypes
import os
import re
import signal
import socket
import subprocess
import sys
from pathlib import Path

action, work, *args = sys.argv[1:]
area = "/run/areas/" + work
net = "/run/netns/" + work
group = "/sys/fs/cgroup/work-" + work
CAP_SETFCAP = 31  # Codex maps uid 0 into its sandbox.


def enter(cwd, *command):
    # The SDK signals this parent. setns(PID) affects only its next child.
    Path(group, "cgroup.procs").write_text(str(os.getpid()))
    init = Path(area + ".pid").read_text()
    proc = Path("/proc", init)
    if not (proc / "cgroup").read_text().strip().endswith("/work-" + work):
        raise RuntimeError("work init exited")
    root = os.open(proc / "root", os.O_DIRECTORY)
    for path in (net, proc / "ns/ipc", proc / "ns/uts", proc / "ns/pid", area):
        with open(path, "rb") as ns:
            os.setns(ns.fileno())
    # Defer an interrupt arriving between fork and handler installation.
    signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
    child = os.fork()
    if child:
        signal.signal(signal.SIGTERM, lambda sig, _: os.kill(child, sig))
        signal.pthread_sigmask(signal.SIG_UNBLOCK, {signal.SIGTERM})
        os._exit(os.waitstatus_to_exitcode(os.waitpid(child, 0)[1]) % 256)
    signal.pthread_sigmask(signal.SIG_UNBLOCK, {signal.SIGTERM})
    os.fchdir(root)
    os.chroot(".")
    os.close(root)
    os.chdir(cwd or "/")
    drop_privileges()
    os.execvp(command[0], command)


def drop_privileges():
    # Never execute a program in the overlay with VM privileges.
    prctl = ctypes.CDLL(None).prctl
    if prctl(38, 1, 0, 0, 0):  # PR_SET_NO_NEW_PRIVS
        raise OSError("no_new_privs")
    last = int(Path("/proc/sys/kernel/cap_last_cap").read_text())
    for cap in range(last + 1):
        if cap == CAP_SETFCAP:
            continue
        present = prctl(23, cap, 0, 0, 0)  # PR_CAPBSET_READ
        if present < 0 or (present and prctl(24, cap, 0, 0, 0)):  # PR_CAPBSET_DROP
            raise OSError("capability drop")


def isolate():
    libc = ctypes.CDLL(None)
    vm_proc = os.open("/proc", os.O_DIRECTORY)
    with open("/proc/self/ns/mnt", "rb") as vm, open(area, "rb") as ns:
        os.setns(ns.fileno())
        # Sandboxes write /proc/PID/uid_map. The rest controls the whole VM.
        proc = """mount -t proc proc /proc
for p in /proc/[!0-9]*; do [ -L "$p" ] || mount -o bind,ro "$p" "$p"; done"""
        subprocess.run(["sh", "-ec", proc], check=True)
        # A whole /proc or /sys, even one that the VM's root covers, would let
        # a nested namespace mount a writable one. Leave only the work's tree.
        # open_tree(AT_FDCWD, "/", AT_RECURSIVE | OPEN_TREE_CLONE)
        tree = libc.syscall(428, -100, b"/", 0x8001)
        while not libc.umount2(b"/", 2):  # MNT_DETACH
            os.setns(ns.fileno())
        with open(os.open("self/mountinfo", os.O_RDONLY, dir_fd=vm_proc)) as left:
            if any(re.search(" - (proc|sysfs) ", line) for line in left):
                raise OSError("VM mounts")
        # move_mount(tree, "", AT_FDCWD, "/", MOVE_MOUNT_F_EMPTY_PATH)
        if libc.syscall(429, tree, b"", -100, b"/", 4):
            raise OSError("work mounts")
        os.close(tree)
        os.setns(vm.fileno())
    os.close(vm_proc)


async def pipe(reader, writer):
    while data := await reader.read(65536):
        writer.write(data)
        await writer.drain()
    writer.write_eof()


async def relay(reader, writer, host, target):
    try:
        upstream, peer = await asyncio.open_connection(host, target)
        try:
            async with asyncio.TaskGroup() as tasks:
                tasks.create_task(pipe(reader, peer))
                tasks.create_task(pipe(upstream, writer))
        finally:
            peer.close()
    finally:
        writer.close()


async def serve(ready, host, listeners):
    servers = []
    for sock, port in listeners:
        server = await asyncio.start_server(
            lambda r, w, p=port: relay(r, w, host, p), sock=sock
        )
        servers.append(server)
    os.write(ready, b"1")
    os.close(ready)
    await asyncio.Future()


# The per-work PID namespace stays alive across the entry and Git commands.
REAPER = """
import os, sys, time
fd = int(sys.argv[1])
os.write(fd, b"1")
os.close(fd)
while True:
    try:
        os.wait()
    except ChildProcessError:
        time.sleep(0.1)
"""


def start(readonly, host, *routes):
    # Keep readiness synchronous even when a helper fails before exec.
    read, ready = os.pipe()
    if os.fork():
        os.close(ready)
        sys.exit(0 if os.read(read, 1) == b"1" else 1)
    os.close(read)
    os.setsid()
    with open(os.devnull, "r+b") as null:
        for fd in range(3):
            os.dup2(null.fileno(), fd)
    if readonly == "false":
        r, w = os.pipe()
        subprocess.Popen(
            [
                "slirp4netns",
                "--configure",
                "--mtu=65520",
                "--disable-host-loopback",
                f"--ready-fd={w}",
                "--netns-type=path",
                net,
                "tap0",
            ],
            pass_fds=(w,),
        )
        os.close(w)
        if os.read(r, 1) != b"1":
            sys.exit(1)
        os.close(r)
    # Only the listening sockets belong to the work network. Connections
    # out always use the leased ports, including TLS and read-only work.
    listeners = []
    with open("/proc/self/ns/net", "rb") as outer, open(net, "rb") as inner:
        os.setns(inner.fileno())
        for route in routes:
            local, remote = map(int, route.split(":"))
            listeners.append((socket.create_server((host, local)), remote))
        os.setns(outer.fileno())
    r, w = os.pipe()
    os.unshare(os.CLONE_NEWPID | os.CLONE_NEWIPC | os.CLONE_NEWUTS)
    init = os.fork()
    if not init:
        os.close(r)
        os.set_inheritable(w, True)
        isolate()
        os.execlp(
            "nsenter",
            "nsenter",
            "--net=" + net,
            "--mount=" + area,
            "setpriv",
            "--bounding-set=-all",
            "--no-new-privs",
            "/opt/guildbotics/venv/bin/python",
            "-I",
            "-c",
            REAPER,
            str(w),
        )
    os.close(w)
    if os.read(r, 1) != b"1":
        sys.exit(1)
    os.close(r)
    Path(area + ".pid").write_text(str(init))
    asyncio.run(serve(ready, host, listeners))


if action == "enter":
    enter(*args)
else:
    start(*args)
