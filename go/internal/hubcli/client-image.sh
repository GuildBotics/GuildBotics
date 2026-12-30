set -eu
rm -rf /etc/apt/sources.list.d
echo "deb https://snapshot.debian.org/archive/debian/20261219T203502Z bookworm main" > /etc/apt/sources.list
apt-get update --error-on=any
echo "77737fa4b34f2693e982cc9ee35736816c35a7778fc2d326cc1bbf5b301fe1aa  $(echo /var/lib/apt/lists/*_InRelease)" | sha256sum -c -
apt-get install -y --no-install-recommends gcc-mingw-w64-x86-64
if [ "$(uname -m)" != x86_64 ]; then
    apt-get install -y --no-install-recommends gcc-x86-64-linux-gnu libc6-dev-amd64-cross
fi
rm -rf /var/lib/apt/lists/*

# The archived security index expires. Keep signature verification and
# pin each downloaded binary independently of the snapshot timestamp.
echo "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian-security/20261230T220000Z bookworm-security main" > /etc/apt/sources.list
apt-get update --error-on=any
arch=$(dpkg --print-architecture)
case "$arch" in
    amd64)
        headers=6dc6ba4313af2dd04b2ad152dfc2725c0b0c6a686a6c01e39ef00823a9752f6c
        lib=ab185e13e7c2d81f727424f3d9df1437ddf514ecff897783f02d736d98979ee6
        tool=15f67bbfb4ffdaba3f6d182c426adc69960233d054432f82b7389bf4f9e89f2d ;;
    arm64)
        headers=5d9d76333c9ea9589755b53d124ff304838b84bdcb82dd9a3955c7c1e7320abf
        lib=25f67f09d3088ac28bbb69147a8bc13d5aa01321e7b255cc86f469200f2d5440
        tool=d50d0a6d5d2faa7842c08e0b593d2f8017f140cb738959db87b1a90af3c17de6 ;;
    *) exit 1 ;;
esac
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
install_fix() {
    version=$2
    current=$(dpkg-query -W -f='${Version}' "$1")
    if dpkg --compare-versions "$current" ge "$version"; then return; fi
    (cd "$dir" && apt-get download "$1=$version")
    file="$dir/${1}_${version}_${arch}.deb"
    echo "$3  $file" | sha256sum -c -
    dpkg -i "$file"
}
install_fix linux-libc-dev 6.1.196-1 "$headers"
expat_version=2.5.0-1+deb12u6
install_fix libexpat1 "$expat_version" "$lib"
# expat may only be the source name in the SBOM.
if dpkg-query -W expat >/dev/null 2>&1; then install_fix expat "$expat_version" "$tool"; fi
rm -rf /var/lib/apt/lists/*
