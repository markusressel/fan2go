# Installing fan2go

fan2go uses the hwmon devices of the kernel for temperature and RPM sensor readings, as well as PWM controls.
[lm-sensors](https://github.com/lm-sensors/lm-sensors) helps to find and load the kernel modules for your hardware,
so you should [set it up first](https://wiki.archlinux.org/index.php/Lm_sensors#Installation). fan2go loads the
libsensors library of lm-sensors at runtime if it is installed (see [Device detection](../how-it-works.md#device-detection)).

## Arch Linux

Stable releases:

```shell
yay -S fan2go
```

Development version, built from the latest `master`. It contains unreleased changes, including breaking ones:

```shell
yay -S fan2go-git
```

Both packages install the [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml) as `/usr/share/fan2go/fan2go.yaml`. Copy it to
`/etc/fan2go/fan2go.yaml` and adapt it (see [First steps](first-steps.md)).

Both packages print upgrade notes when an update contains breaking changes. The full notes for every version are on
the [releases page](https://github.com/markusressel/fan2go/releases).

## Debian / Ubuntu

Releases after `0.16.0` have `.deb` packages for `amd64`, `arm64`, `ppc64el`, `s390x` and `riscv64`. There is no
package repository: download the package of the release and install it with apt, which also installs the recommended
`libsensors5`. The packages need glibc 2.34 or newer (Debian 12, Ubuntu 22.04 or newer):

```shell
VERSION=1.0.0 # the release you want to install
curl -LO "https://github.com/markusressel/fan2go/releases/download/${VERSION}/fan2go_${VERSION}_amd64.deb"
sudo apt install "./fan2go_${VERSION}_amd64.deb"
```

For a pre-release, the package version is e.g. `1.0.0~rc.1`, so the final `1.0.0` upgrades it; the file name is
`fan2go_1.0.0-rc.1_amd64.deb`.

## Fedora / openSUSE

Releases after `0.16.0` have `.rpm` packages for `x86_64`, `aarch64`, `ppc64le`, `s390x` and `riscv64`. They need
glibc 2.34 or newer (Fedora 35, RHEL 9, openSUSE Leap 15.6 or newer) and recommend `lm_sensors-libs` (Fedora/RHEL)
or `libsensors4` (openSUSE), which dnf and zypper install by default:

```shell
VERSION=1.0.0 # the release you want to install
curl -LO "https://github.com/markusressel/fan2go/releases/download/${VERSION}/fan2go-${VERSION}-1.x86_64.rpm"
# Fedora
sudo dnf install "./fan2go-${VERSION}-1.x86_64.rpm"
# openSUSE (the packages are not GPG-signed, see "Verify a download" below for how to check them instead)
sudo zypper install --allow-unsigned-rpm "./fan2go-${VERSION}-1.x86_64.rpm"
```

The `.deb` and `.rpm` packages install:

- the binary as `/usr/bin/fan2go` (with NVIDIA GPU support, see below),
- the [systemd unit](../guides/service.md#systemd) as `/usr/lib/systemd/system/fan2go.service`,
- the [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml) as `/usr/share/doc/fan2go/fan2go.yaml.example`, and an empty
  `/etc/fan2go` directory.

The packages don't install a configuration, and the service is not enabled or started. Copy the example and adapt it
to your hardware first (see [Configuration](../configuration/index.md)), then enable the service:

```shell
sudo cp /usr/share/doc/fan2go/fan2go.yaml.example /etc/fan2go/fan2go.yaml
sudo nano /etc/fan2go/fan2go.yaml
sudo systemctl enable --now fan2go
```

Minimal container images (e.g. the `ubuntu` Docker image) exclude `/usr/share/doc` from installed packages; there,
download [fan2go.yaml](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml) from the repository instead. Upgrades restart a running service, so it runs the
new version. Before that, the upgrade checks the service's config with `fan2go config validate`. If the new version
rejects it, the service is not restarted: the old version keeps running, and the upgrade prints a warning with the
error. Fix the config, then run `sudo systemctl restart fan2go`. The check covers only the config file, not whether
the `dbPath` is writable or the configured hardware can be found. Removing the package stops and disables the
service. Desktop notifications need `notify-send` (`libnotify-bin` on Debian/Ubuntu, `libnotify` on
Fedora/openSUSE).

## Binary

Every release also has the plain binaries:

- `fan2go-linux-<arch>`: with NVIDIA GPU support (NVML). It loads the NVIDIA driver's `libnvidia-ml.so.1` at
  runtime if it is installed and runs without it.
- `fan2go-linux-<arch>-no-nvml`: without NVIDIA GPU support.

`<arch>` is one of `amd64`, `arm64`, `ppc64le`, `s390x` and `riscv64`. The binaries need glibc 2.34 or newer (e.g.
Debian 12, Ubuntu 22.04, Fedora 35, RHEL 9, openSUSE Leap 15.6 or newer). The same binary runs on all of them.
libsensors is optional (`libsensors5` on Debian/Ubuntu, `lm_sensors-libs` on Fedora/RHEL, `libsensors4` on
openSUSE, `lm_sensors` on Arch Linux), see [Device detection](../how-it-works.md#device-detection). `notify-send` (libnotify) is
optional, for desktop notifications.

```shell
curl -L -o fan2go https://github.com/markusressel/fan2go/releases/latest/download/fan2go-linux-amd64
chmod +x fan2go
sudo cp ./fan2go /usr/bin/fan2go
fan2go -h
```

## Verify a download

From the first release after `0.16.0` on, every release asset (binaries, packages, source archive and `SHA256SUMS`)
has a signed [build provenance attestation](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations):
it proves that the file was built from this repository by its release workflow. Verify a file with the
[GitHub CLI](https://cli.github.com/):

```shell
gh attestation verify fan2go-linux-amd64 --repo markusressel/fan2go
# optionally, also require the release workflow as the signer
gh attestation verify fan2go-linux-amd64 --repo markusressel/fan2go \
  --signer-workflow markusressel/fan2go/.github/workflows/go.yml
```

Without the GitHub CLI, use [cosign](https://docs.sigstore.dev/cosign/) (2.4 or newer) and the attestation bundle
`fan2go-<version>.sigstore.json` of the release:

```shell
VERSION=1.0.0
curl -LO "https://github.com/markusressel/fan2go/releases/download/${VERSION}/fan2go-${VERSION}.sigstore.json"
cosign verify-blob-attestation \
  --bundle "fan2go-${VERSION}.sigstore.json" \
  --new-bundle-format \
  --type slsaprovenance1 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/markusressel/fan2go/.github/workflows/go.yml@refs/tags/${VERSION}" \
  fan2go-linux-amd64
```

`SHA256SUMS` lists the checksums of all other assets of a release: `sha256sum --ignore-missing -c SHA256SUMS`.

## Compile yourself

fan2go needs Go and a C compiler. It doesn't need the libsensors headers, because it loads libsensors at runtime:

```shell
git clone https://github.com/markusressel/fan2go.git
cd fan2go
make build
sudo cp ./bin/fan2go /usr/bin/fan2go
sudo chmod ug+x /usr/bin/fan2go
```

Use `make build-no-nvml` for a build without NVIDIA GPU support. A build without cgo
(`CGO_ENABLED=0 go build -tags disable_nvml`) works too, but always detects devices without libsensors. Releases after `0.16.0` also have a source archive
with all Go modules vendored (`fan2go-<version>-source.tar.gz`): with Go 1.26 or newer, it builds without network
access.

## Community maintained packages

These packages are maintained by others, not by the fan2go project.

### NixOS

- Nix with [Flakes](https://nixos.wiki/wiki/Flakes):

```shell
nix profile install nixpkgs#fan2go
```

- Nix stable:

```shell
nix-env -f '<nixpkgs>' -iA fan2go
```

### Debian / Ubuntu (johnwbyrd/fan2go-package)

See: https://github.com/johnwbyrd/fan2go-package/
