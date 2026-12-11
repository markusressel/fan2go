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

# Multi-Arch: same packages (libc6, libgcc-s1, ...) must have the same version on all architectures. Updates are
# published per architecture, and riscv64 builds often come days later: until then, apt finds no installable set
# (e.g. libgcc-s1 16-20260322-1ubuntu1.1 on all architectures except riscv64). Pin the source packages of such
# packages to the newest version that every architecture has. The whole source package, because its other packages
# (e.g. libhwasan0, only built for amd64 and arm64) depend on exactly that version of the skewed ones.
pin_common_multiarch_versions() {
  local prefs=/etc/apt/preferences.d/multiarch-common-version
  rm -f "${prefs}"
  # "source package version" for every version that all architectures with the package have, of the Multi-Arch: same
  # packages whose architectures don't all have the same versions
  # shellcheck disable=SC2016 # $(FILENAME) is a field of apt-get indextargets, not a shell expansion
  apt-get indextargets --format '$(FILENAME)' 'Created-By: Packages' |
    while read -r list; do
      [ -e "${list}" ] && /usr/lib/apt/apt-helper cat-file "${list}"
    done |
    awk 'BEGIN { RS = ""; FS = "\n" }
      {
        p = a = v = m = src = ""
        for (i = 1; i <= NF; i++) {
          if ($i ~ /^Package: /) p = substr($i, 10)
          else if ($i ~ /^Architecture: /) a = substr($i, 15)
          else if ($i ~ /^Version: /) v = substr($i, 10)
          else if ($i ~ /^Multi-Arch: /) m = substr($i, 13)
          else if ($i ~ /^Source: /) { src = substr($i, 9); sub(/ .*/, "", src) }
        }
        if (m != "same" || a == "all" || seen[p, a, v]++) next
        source[p] = (src == "" ? p : src)
        if (!((p, a) in arches)) { arches[p, a] = 1; narch[p]++ }
        if (!((p, v) in count)) versions[p] = versions[p] " " v
        count[p, v]++
      }
      END {
        for (p in narch) {
          n = split(substr(versions[p], 2), vs, " ")
          skew = 0
          for (i = 1; i <= n; i++) if (count[p, vs[i]] < narch[p]) skew = 1
          if (!skew) continue
          for (i = 1; i <= n; i++) if (count[p, vs[i]] == narch[p]) print source[p], p, vs[i]
        }
      }' |
    sort -k1,2 |
    {
      # the newest common version of each package, and of those the oldest per source package
      local src package version best="" current="" source_best="" current_source=""
      # ":any": without an architecture, the pin only applies to the native one
      emit_source() {
        [ -n "${source_best}" ] || return 0
        echo "pinning source package ${current_source} to ${source_best}, the newest version all architectures have" >&2
        printf 'Package: src:%s:any\nPin: version %s\nPin-Priority: 1001\n\n' "${current_source}" "${source_best}" >> "${prefs}"
      }
      end_package() {
        [ -n "${best}" ] || return 0
        if [ -z "${source_best}" ] || dpkg --compare-versions "${best}" lt "${source_best}"; then
          source_best="${best}"
        fi
      }
      while read -r src package version; do
        if [ "${src} ${package}" != "${current_source} ${current}" ]; then
          end_package
          best=""
          current="${package}"
        fi
        if [ "${src}" != "${current_source}" ]; then
          emit_source
          source_best=""
          current_source="${src}"
        fi
        if [ -z "${best}" ] || dpkg --compare-versions "${version}" gt "${best}"; then
          best="${version}"
        fi
      done
      end_package
      emit_source
    }
}
pin_common_multiarch_versions

# qemu-user has static binaries since 1:9.1 (Ubuntu 25.04), before that they came with qemu-user-static
qemu_pkg="qemu-user"
qemu_version="$(apt-cache show qemu-user 2>/dev/null | sed -n 's/^Version: //p' | head -n 1 || true)"
dpkg --compare-versions "${qemu_version}" ge 1:9.1 2>/dev/null || qemu_pkg="qemu-user-static"
packages=(build-essential binutils file libsensors5 "${qemu_pkg}" rpm)
for arch in "${FOREIGN_ARCHES[@]}"; do
  packages+=("crossbuild-essential-${arch}" "libsensors5:${arch}")
done

DEBIAN_FRONTEND=noninteractive apt-get "${apt_opts[@]}" install -y --no-install-recommends "${packages[@]}"
