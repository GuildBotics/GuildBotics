set -eu
rm -rf /etc/apt/sources.list.d
echo "deb https://snapshot.debian.org/archive/debian/20261231T010000Z trixie main" > /etc/apt/sources.list
# Only the archived security index can expire. Pin both signed indexes before installation.
echo "deb [check-valid-until=no signed-by=/usr/share/keyrings/debian-archive-trixie-security-automatic.gpg] https://snapshot.debian.org/archive/debian-security/20261231T010000Z trixie-security main" >> /etc/apt/sources.list
apt-get update --error-on=any
echo "bfacad4ca61899ce20d4a0d439f29339f66541561b67506364efb88e27dee870  $(echo /var/lib/apt/lists/*_dists_trixie_InRelease)" | sha256sum -c -
echo "32b172a24c11398596dfd8541f8555728f98d0b91a50242bee18d4886fcc10bf  $(echo /var/lib/apt/lists/*_dists_trixie-security_InRelease)" | sha256sum -c -
set -- gcc-mingw-w64-x86-64
if [ "$(dpkg --print-architecture)" != amd64 ]; then
    set -- "$@" gcc-x86-64-linux-gnu libc6-dev-amd64-cross
fi
apt-get install -y --no-install-recommends "$@"
apt-get upgrade -y --no-install-recommends
rm -rf /var/lib/apt/lists/*
