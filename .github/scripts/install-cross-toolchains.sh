#!/usr/bin/env bash
# Installs everything the GoReleaser build needs on an amd64 Ubuntu machine (in CI: an Ubuntu container):
# the native and cross C toolchains (cgo), binutils (readelf, for the binary checks), qemu-user (static) and libsensors5
# for every target architecture (to smoke test the binaries, which load libsensors at runtime), and rpm (to check the
# versions of the .rpm packages).
#
# Usage: sudo .github/scripts/install-cross-toolchains.sh
# UBUNTU_MIRROR overrides the amd64 archive mirror (default: the Azure mirror GitHub-hosted runners use),
# PORTS_MIRROR the mirror for the foreign architectures (default: ports.ubuntu.com).
set -euo pipefail

# The script replaces the apt sources, so only run it where that is intended
# shellcheck source=/dev/null
. /etc/os-release
if [ "${ID:-}" != "ubuntu" ] || [ -z "${VERSION_CODENAME:-}" ]; then
  echo "install-cross-toolchains.sh: needs Ubuntu, e.g. a container (this is ${PRETTY_NAME:-unknown})" >&2
  exit 1
fi
# apt suites of this Ubuntu release (e.g. resolute for 26.04)
release="${VERSION_CODENAME}"

UBUNTU_MIRROR="${UBUNTU_MIRROR:-http://azure.archive.ubuntu.com/ubuntu}"
PORTS_MIRROR="${PORTS_MIRROR:-http://ports.ubuntu.com/ubuntu-ports}"
# Debian architecture names of the foreign targets (Go: arm64, ppc64le, s390x, riscv64)
FOREIGN_ARCHES=(arm64 ppc64el s390x riscv64)

for arch in "${FOREIGN_ARCHES[@]}"; do
  dpkg --add-architecture "${arch}"
done

# Pin the main archive to amd64 only. The default sources also serve foreign-arch requests to
# security.ubuntu.com, which returns 404 for them; foreign arches come from ports.ubuntu.com instead.
# Security updates come from security.ubuntu.com: multiarch packages (libc6 & co.) must have the same version for all
# architectures, and a mirror that lags behind ports.ubuntu.com makes the foreign ones uninstallable.
rm -f /etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list
cat > /etc/apt/sources.list.d/ubuntu.sources << SOURCES
Types: deb
URIs: ${UBUNTU_MIRROR}
Suites: ${release} ${release}-updates ${release}-backports
Components: main restricted universe multiverse
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://security.ubuntu.com/ubuntu
Suites: ${release}-security
Components: main restricted universe multiverse
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: ${PORTS_MIRROR}
Suites: ${release} ${release}-updates ${release}-security
Components: main restricted universe multiverse
Architectures: ${FOREIGN_ARCHES[*]}
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
SOURCES

apt_opts=(-o Acquire::Retries=3 -o Acquire::http::Timeout=30)
apt-get "${apt_opts[@]}" update

# qemu-user has static binaries since 1:9.1 (Ubuntu 25.04), before that they came with qemu-user-static
qemu_pkg="qemu-user"
qemu_version="$(apt-cache show qemu-user 2>/dev/null | sed -n 's/^Version: //p' | head -n 1 || true)"
dpkg --compare-versions "${qemu_version}" ge 1:9.1 2>/dev/null || qemu_pkg="qemu-user-static"
packages=(build-essential binutils file libsensors5 "${qemu_pkg}" rpm)
for arch in "${FOREIGN_ARCHES[@]}"; do
  packages+=("crossbuild-essential-${arch}" "libsensors5:${arch}")
done

DEBIAN_FRONTEND=noninteractive apt-get "${apt_opts[@]}" install -y --no-install-recommends "${packages[@]}"
