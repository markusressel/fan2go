<h1 align="center">
  <img src="screenshots/fan2go_icon.svg" width="144" height="144" alt="fan2go icon">
  <br>
  fan2go
  <br>
</h1>

<h4 align="center">A daemon to control the fans of your computer.</h4>

<div align="center">

[![Programming Language](https://img.shields.io/badge/Go-00ADD8?logo=go&logoColor=white)]()
[![Latest Release](https://img.shields.io/github/release/markusressel/fan2go.svg)](https://github.com/markusressel/fan2go/releases)
[![License](https://img.shields.io/badge/license-AGPLv3-blue.svg)](/LICENSE)

</div>

<p align="center"><img src="screenshots/graph.png" width=90% alt="Screenshot of Pyrra"></p>

# Features

* [x] Intuitive YAML based configuration
* [x] Massive range of supported devices
    * [x] lm-sensors (hwmon) based sensors and fans
    * [x] Fans and temperature sensor on NVIDIA GPUs ([nvml](https://developer.nvidia.com/management-library-nvml))
    * [x] File based fan/sensor for control/measurement of custom devices
    * [x] Command based fan/sensor
* [x] Per fan user-defined speed curves
* [x] Fully customizable and composable curve definitions
* [x] Works after resume from suspend
* [x] **Stable** device paths after reboot
* [x] Automatic analysis of fan properties, like:
    * [x] RPM curve
    * [x] minimum and maximum PWM
* [x] Error notifications
* [x] Prometheus exporter
* [x] (optional) REST API and event stream

# UI

fan2go is first and foremost a daemon that runs in the background. However, it also provides
a small set of CLI commands (see [CLI Commands](#cli-commands)) as well as an optional local HTTP API to allow
external programs to interact with it. This API can be used to create UI clients or other tools.

## UI Clients

[fan2go-tui](https://github.com/markusressel/fan2go-tui) - (Official) Terminal UI for fan2go.

[![asciicast](https://asciinema.org/a/1099673.svg)](https://asciinema.org/a/1099673)

# How to use

fan2go uses the hwmon devices of the kernel for temperature and RPM sensor readings, as well as PWM controls.
[lm-sensors](https://github.com/lm-sensors/lm-sensors) helps to find and load the kernel modules for your hardware,
so you should [set it up first](https://wiki.archlinux.org/index.php/Lm_sensors#Installation). fan2go loads the
libsensors library of lm-sensors at runtime if it is installed (see [Device detection](docs/how-it-works.md#device-detection)).

## Installation

### Arch Linux ![](https://img.shields.io/badge/Arch_Linux-1793D1?logo=arch-linux&logoColor=white)

Stable releases:

```shell
yay -S fan2go
```

Development version, built from the latest `master`. It contains unreleased changes, including breaking ones:

```shell
yay -S fan2go-git
```

Both packages install the [example configuration](/fan2go.yaml) as `/usr/share/fan2go/fan2go.yaml`. Copy it to
`/etc/fan2go/fan2go.yaml` and adapt it (see [Configuration](#configuration)).

Both packages print upgrade notes when an update contains breaking changes. The full notes for every version are on
the [releases page](https://github.com/markusressel/fan2go/releases).

<details>
<summary>Community Maintained Packages</summary>

### Nix OS ![](https://img.shields.io/badge/nixpkgs-5277C3?logo=nixos&logoColor=white)

- Nix with [Flakes](https://nixos.wiki/wiki/Flakes):

```shell
nix profile install nixpkgs#fan2go
```

- Nix stable:

```shell
nix-env -f '<nixpkgs>' -iA fan2go
```

### Debian / Ubuntu (community package)

See: https://github.com/johnwbyrd/fan2go-package/

</details>

### Debian / Ubuntu ![](https://img.shields.io/badge/.deb-A81D33?logo=debian&logoColor=white)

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

### Fedora / openSUSE ![](https://img.shields.io/badge/.rpm-51A2DA?logo=fedora&logoColor=white)

Releases after `0.16.0` have `.rpm` packages for `x86_64`, `aarch64`, `ppc64le`, `s390x` and `riscv64`. They need
glibc 2.34 or newer (Fedora 35, RHEL 9, openSUSE Leap 15.6 or newer) and recommend `lm_sensors-libs` (Fedora/RHEL)
or `libsensors4` (openSUSE), which dnf and zypper install by default:

```shell
VERSION=1.0.0 # the release you want to install
curl -LO "https://github.com/markusressel/fan2go/releases/download/${VERSION}/fan2go-${VERSION}-1.x86_64.rpm"
# Fedora
sudo dnf install "./fan2go-${VERSION}-1.x86_64.rpm"
# openSUSE (the packages are not GPG-signed, see "Verify a download" for how to check them instead)
sudo zypper install --allow-unsigned-rpm "./fan2go-${VERSION}-1.x86_64.rpm"
```

The `.deb` and `.rpm` packages install:

- the binary as `/usr/bin/fan2go` (with NVIDIA GPU support, see below),
- the [systemd unit](#systemd) as `/usr/lib/systemd/system/fan2go.service`,
- the [example configuration](/fan2go.yaml) as `/usr/share/doc/fan2go/fan2go.yaml.example`, and an empty
  `/etc/fan2go` directory.

The packages don't install a configuration, and the service is not enabled or started. Copy the example and adapt it
to your hardware first (see [Configuration](#configuration)), then enable the service:

```shell
sudo cp /usr/share/doc/fan2go/fan2go.yaml.example /etc/fan2go/fan2go.yaml
sudo nano /etc/fan2go/fan2go.yaml
sudo systemctl enable --now fan2go
```

Minimal container images (e.g. the `ubuntu` Docker image) exclude `/usr/share/doc` from installed packages; there,
download [fan2go.yaml](/fan2go.yaml) from the repository instead. Upgrades restart a running service, so it runs the
new version. Before that, the upgrade checks the service's config with `fan2go config validate`. If the new version
rejects it, the service is not restarted: the old version keeps running, and the upgrade prints a warning with the
error. Fix the config, then run `sudo systemctl restart fan2go`. The check covers only the config file, not whether
the `dbPath` is writable or the configured hardware can be found. Removing the package stops and disables the
service. Desktop notifications need `notify-send` (`libnotify-bin` on Debian/Ubuntu, `libnotify` on
Fedora/openSUSE).

### Binary

Every release also has the plain binaries:

- `fan2go-linux-<arch>`: with NVIDIA GPU support (NVML). It loads the NVIDIA driver's `libnvidia-ml.so.1` at
  runtime if it is installed and runs without it.
- `fan2go-linux-<arch>-no-nvml`: without NVIDIA GPU support.

`<arch>` is one of `amd64`, `arm64`, `ppc64le`, `s390x` and `riscv64`. The binaries need glibc 2.34 or newer (e.g.
Debian 12, Ubuntu 22.04, Fedora 35, RHEL 9, openSUSE Leap 15.6 or newer). The same binary runs on all of them.
libsensors is optional (`libsensors5` on Debian/Ubuntu, `lm_sensors-libs` on Fedora/RHEL, `libsensors4` on
openSUSE, `lm_sensors` on Arch Linux), see [Device detection](docs/how-it-works.md#device-detection). `notify-send` (libnotify) is
optional, for desktop notifications.

```shell
curl -L -o fan2go https://github.com/markusressel/fan2go/releases/latest/download/fan2go-linux-amd64
chmod +x fan2go
sudo cp ./fan2go /usr/bin/fan2go
fan2go -h
```

### Verify a download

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

### Compile yourself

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

## Configuration

Then configure fan2go by creating the YAML configuration file `/etc/fan2go/fan2go.yaml`. The systemd unit passes
this path with `-c`. Without `-c`, fan2go uses the first `fan2go.yaml` it finds in these directories, in this order:

1. the current directory (`./fan2go.yaml`)
2. the home directory of the user (`$HOME/fan2go.yaml`, e.g. `/root/fan2go.yaml` for root)
3. `/etc/fan2go/` (`/etc/fan2go/fan2go.yaml`, recommended)

So a `fan2go.yaml` in the current directory wins over `/etc/fan2go/fan2go.yaml` when you run a `fan2go` command
there. Other extensions viper can read (e.g. `fan2go.yml`, `fan2go.json`) are found too.

```shell
sudo mkdir -p /etc/fan2go
sudo nano /etc/fan2go/fan2go.yaml
```

The [example configuration](/fan2go.yaml) (installed by the `.deb` and `.rpm` packages as
`/usr/share/doc/fan2go/fan2go.yaml.example`, by the AUR packages as `/usr/share/fan2go/fan2go.yaml`) is a good
starting point. Without a configuration file, fan2go exits
with an error that names the expected location.

The most important configuration options you need to define are the `fans:`, `sensors:` and `curves:` sections.

Environment variables override single-value configuration keys. The name is `FAN2GO_` plus the key path in upper
case, with `_` between the levels, e.g. `FAN2GO_DBPATH` for `dbPath` or `FAN2GO_API_PORT` for `api.port`. The
`fans`, `sensors` and `curves` lists can't be set this way. Variables without the `FAN2GO_` prefix are ignored
(up to 0.16 they were used: write `FAN2GO_DBPATH` instead of `DBPATH`). fan2go logs a warning at startup for a
variable named like a top-level key without the prefix, e.g. `DBPATH`.

fan2go warns about unknown configuration keys, except for top-level keys starting with `x-` or `.`. Use such a key
to hold YAML anchors that you reuse elsewhere in the file:

```yaml
x-templates:
  gpu-pwm-map: &gpu-pwm-map
    values:
      0: 0
      255: 255

fans:
  - id: gpu
    setPwmToGetPwmMap: *gpu-pwm-map
```

### Durations

Write durations with a unit, e.g. `500ms`, `10s`, `1m` or `1m30s` (Go duration syntax: `ns`, `us`, `ms`, `s`, `m`,
`h`). For historical reasons, older keys also accept a plain number without a unit, and read it in different ways.
Newer keys reject a plain number (other than `0`) with an error, so a value like `sensorStaleTimeout: 10` can't
silently mean 10 milliseconds.

| Key                                                                  | A plain number (e.g. `10`) means |
|----------------------------------------------------------------------|----------------------------------|
| `fanResponseDelay`                                                   | seconds                          |
| `tempSensorPollingRate`, `rpmPollingRate`                            | milliseconds                     |
| `fanController.adjustmentTickRate`, `fanController.pwmSetDelay`      | milliseconds                     |
| `analysis.sampleDelay`, `analysis.settleTimeout`                     | milliseconds                     |
| `fans[].pwmSetDelay`                                                 | milliseconds                     |
| `fans[].sanityCheck.fanModeChangedByThirdParty.throttleDuration`     | milliseconds                     |
| `sensorStaleTimeout`                                                 | not allowed, a unit is required  |
| `fanController.sensorWaitTimeout`                                   | not allowed, a unit is required  |
| `sensors[].cmd.timeout`, `fans[].cmd.{setPwm,getPwm,getRpm}.timeout` | not allowed, a unit is required  |
| `fans[].kickStart.duration`                                          | not allowed, a unit is required  |
| `fans[].controlAlgorithm.direct.timeConstant`                        | not allowed, a unit is required  |

A quoted number (`"10"`) and an environment variable (`FAN2GO_TEMPSENSORPOLLINGRATE=10`) mean the same as the plain
number. A number too large for a duration (more than about 292 years) is an error.

### Global options

All global options are optional. These are their defaults; the [glossary](docs/daemon.md#glossary) explains the
values fan2go reports, and [docs/daemon.md](docs/daemon.md#configuration) has a table of all keys with their limits:

```yaml
# The database with the results of the fan analysis and the original states of the fans.
# Changing it needs a restart, and a new database makes fan2go analyze all fans again.
dbPath: /var/lib/fan2go/fan2go.db
# Analyze all new fans at the same time (true), or one after the other (false), see "Initialization" in docs/how-it-works.md.
runFanInitializationInParallel: true
# Fan analysis: the drift (in RPM) below which a fan counts as settled at a PWM value.
maxRpmDiffForSettledFan: 20
# Fan analysis: the time to wait for a fan to respond to a change, in seconds (or a duration like 500ms).
fanResponseDelay: 2
# How often the sensors are read, and the smoothing of their values (see "Monitoring" in docs/how-it-works.md).
tempSensorPollingRate: 200ms
tempRollingWindowSize: 10
# The age of the last successful reading after which a sensor value is stale (see "Sensor failures" in docs/how-it-works.md).
# Default: 10 x tempSensorPollingRate, but at least 10s. A unit is required.
# sensorStaleTimeout: 10s
# How often the RPM of the fans is read, and the smoothing of the RPM values (see "Monitoring" in docs/how-it-works.md).
rpmPollingRate: 1s
rpmRollingWindowSize: 10
# Fan analysis (see "Initialization" in docs/how-it-works.md).
analysis:
  # Step size (in distinct PWM values) of the coarse scans.
  coarseStep: 16
  # RPM samples per PWM value (their median is used), and the time between two samples.
  sampleCount: 3
  sampleDelay: 200ms
  # The longest wait for a fan to settle at a PWM value.
  settleTimeout: 30s
fanController:
  # The length of a control cycle (see "Cycle").
  adjustmentTickRate: 200ms
  # Minimum wait after a PWM write before it is read back (fan analysis).
  pwmSetDelay: 5ms
  # The longest wait for valid sensor data before a fan controller takes control (see "Sensor failures" in docs/how-it-works.md).
  sensorWaitTimeout: 60s
```

`statistics`, `api` and `profiling` are described in [Statistics](#statistics) and [API](#api); `profiling` (`enabled`,
`host`, `port`, default `false`, `127.0.0.1`, `6060`) serves Go's pprof endpoints. For the units of durations, see
[Durations](#durations).

### Fans

Under `fans:` you need to define a list of fan devices that you want to control using fan2go. To detect fans on your
system run `fan2go detect`, which will print a list of devices exposed by the hwmon filesystem backend:

```shell
$ fan2go detect
=========== hwmon: ============

> Platform: nct6798-isa-0290
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon4/fan1  0     153  Manual  -
          2      2            2            hwmon4/fan2  1223  104  Manual  -
          3      3            3            hwmon4/fan3  677   107  Manual  -
 Sensors  Channel  Label                  Value
          1        SYSTIN (temp1_input)   41000
          2        CPUTIN (temp2_input)   64000

> Platform: amdgpu-pci-0031
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon8/fan1  561   43   Manual  -
 Sensors  Channel  Label                  Value
          1        edge (temp1_input)     58000
          2        junction (temp2_input) 61000
          3        mem (temp3_input)      56000

=========== nvidia: ===========

> Device: nvidia-10DE2489-0800
  Fans     Index  Label  PWM  RPM   Mode
           1      Fan 1  36   1300  Auto
           2      Fan 2  36   1298  Auto
  Sensors  Index  Label        Value
           1      Temperature  59000
```

The `hwmon` fan index is based on device enumeration and is not stable for a given fan if hardware configuration
changes.
The Linux kernel hwmon channel is a better identifier for configuration as it is largely based on the fan headers
in use.

Fan RPM, PWM, and temperature sensors are independent and Linux does not associate them automatically. A given PWM
may control more than one fan, and a fan may not be under the control of a PWM. By default, fan2go guesses and sets
the pwm channel number for a given fan to the fan's RPM sensor channel. You can override this in the config.

For `nvidia` devices, the fan index *is* stable.

Note that it can happen that the hardware only gives limited control over a fan and it, for example,
always runs with at least 30% speed - even if in automatic mode the hardware may make it stop entirely
if the temperature is low enough.

#### HwMon

To use detected hwmon devices in your configuration, use the `hwmon` fan type:

```yaml
# A list of fans to control
fans:
  # A user defined ID. Used in logs, for the CLI (--id), in the API and metrics,
  # and as the key of the fan's saved analysis data (a new ID analyzes the fan again)
  - id: cpu
    # The type of fan configuration, one of: hwmon | nvidia | file | cmd
    hwmon:
      # A regex matching a controller platform displayed by `fan2go detect`, f.ex.:
      # "nouveau", "coretemp", "it8620", "corsaircpro-.*" etc.
      # The chip name printed by `sensors` (lm-sensors) works too, see "Platform names" below.
      platform: nct6798
      # The channel of this fan's RPM sensor as displayed by `fan2go detect`
      rpmChannel: 1
      # The pwm channel that controls this fan; fan2go defaults to same channel number as fan RPM
      pwmChannel: 1
    # Indicates whether this fan should never stop rotating, regardless of
    # how low the curve value is. An analysis of a fan with an RPM sensor stops
    # it anyway, see "Fans that must never stop" in the README.
    # File and cmd fans with neverStop need minPwm or startPwm, which the pwmMap
    # must not map to raw PWM 0.
    neverStop: true
    # The curve ID that should be used to determine the
    # speed of this fan
    curve: cpu_curve
```

##### Platform names

`platform` is matched against the platform name shown by `fan2go detect` and, if no fan (or sensor) matches that
way, against the chip name printed by `sensors` (lm-sensors). For most chips both names are identical. They differ
e.g. for PCI devices with an address of `0x1000` or higher: `fan2go detect` shows `nvme-pci-05a00` while `sensors`
prints `nvme-pci-5a00`. In that case `fan2go detect` shows both:

```shell
> Platform: nvme-pci-05a00 (sensors: nvme-pci-5a00)
```

Since `platform` is a regex that only has to match a part of the name, `nvme-pci-5a00` doesn't match
`nvme-pci-05a00`, but it does match the `sensors` name, so both work.

fan2go looks up the sysfs files of a hwmon fan or sensor itself. The keys it fills in at runtime, and that the REST
API shows (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `hwmonName` and `modalias` of fans, `tempInput`
of sensors), can't be set in the config file: fan2go refuses to start with an error that names the key (exit code
78). Older versions ignored them. Remove them from your config.

#### NVIDIA

To use detected NVIDIA GPUs in your configuration, use the `nvidia` fan type:

```yaml
fans:
  - id: gpufan1
    nvidia:
      # A regex matching a nvidia device as displayed by `fan2go detect`, must not be empty.
      # the following matches all nvidia devices in your system
      # (good enough if you only have one), otherwise you could
      # also use nvidia-10DE2489-0800 or similar
      device: nvidia
      # The fan's index as shown by `fan2go detect`
      index: 1
    curve: gpu_curve

  # same for the second fan
  - id: gpufan2
    nvidia:
      device: nvidia
      index: 2
    curve: gpu_curve
```

Note that the fan speed can only be controlled for GPUs of the "Maxwell" generation
(Geforce 9xx) and newer, and that reading the fan speed in RPM requires nvidia driver 565
or newer.

PWM values of nvidia fans (`minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, `pwmMap`,
`fan2go fan speed`) are in the range `0..255`, like for every other fan type. fan2go converts them to the percent
values of the driver (rounded up, so only `0` is 0 % and `255` is 100 %). Before 1.0.0, nvidia fans took percent
values (`maxPwm: 100` was full speed): multiply such values by 2.55 (e.g. `maxPwm: 100` becomes `255`, or remove it).
The same applies to curve values with `useUnscaledCurveValues: true`: a plain `50` is 20 % now, write `127` or `50%`.
Unscaled percent values (`50%`) used to be clamped (from `40%` on, the fan ran at full speed) and now give the speed
they name, so such fans run slower above 39 %. fan2go converts the saved analysis data of nvidia fans on the first
start.

#### File

```yaml
fans:
  - id: file_fan
    file:
      # Path to a file to get/set the PWM target for this fan
      path: /tmp/file_fan
      # Path to a file to read the current RPM value of this fan
      rpmPath: /tmp/file_fan_rpm
```

```shell
> cat /tmp/file_fan
255
> cat /tmp/file_fan_rpm
3421
```

A leading `~/` in `path` and `rpmPath` is expanded to the home directory of the user running fan2go (`~user/` is not
expanded).

#### CMD

Please also make sure to read the section about
[considerations for using the cmd sensor/fan](#using-external-commands-for-sensorsfans).

```yaml
fans:
  - id: cmd_fan
    cmd:
      # Command to apply a new PWM value (0..255)
      # Use "%pwm%" to specify where the target pwm value should be used within the arguments
      setPwm:
        exec: /usr/bin/some-program
        args: [ "--set", "%pwm%" ]
        # (optional) maximum time the command may run before it is killed and treated as failed,
        # default: 2s (available for setPwm, getPwm and getRpm).
        # A unit is required (see "Durations").
        timeout: 2s
      # (optional) Command to retrieve the current PWM value (0..255).
      # Without it, fan2go can't read the original PWM value, and sets the fan
      # to full speed when it exits (see controlMode.onExit to change that).
      getPwm:
        exec: /usr/bin/nvidia-settings
        args: [ "-a", "someargument" ]
      # (optional) Command to retrieve the current RPM value
      getRpm:
        exec: /usr/bin/nvidia-settings
        args: [ "-a", "someargument" ]
```

#### Advanced Options

If the automatic fan curve analysis doesn't provide a good enough estimation
for how the fan behaves, you can use the following configuration options (per fan definition)
to correct it:

```yaml
fans:
  - id: ...
    ...
    # (Optional) Override for the lowest PWM value at which the
    # fan is able to maintain rotation if it was spinning previously.
    minPwm: 30
    # (Optional) Override for the lowest PWM value at which the
    # fan will still be able to start rotating.
    # With kickStart.mode: auto (default), a stopped fan is kicked at this value if it is
    # above minPwm (instead of the value measured by the fan analysis). At or below minPwm,
    # it can't be a kick, and the kick uses the measured value.
    # Note: With a value that is too small, the fan may not start from standstill, and
    #       (without a configured minPwm) may stop at low curve values.
    startPwm: 30
    # (Optional) Override for the PWM value the highest curve value (255, 100%) is mapped to.
    # If not set, it is full speed (255), see maxPwmRule.
    # Fail-safe paths (onSensorFailure: max, a neverStop fan that stalls) use this
    # value if it is set, and full speed (255) otherwise.
    # Note: you can also use this to limit the max speed of a fan (every fan type).
    #       maxPwm is a value before the pwmMap (like minPwm and startPwm): with a pwmMap
    #       from 0..255 to a device range of 0..100, maxPwm: 100 limits the fan to the value
    #       the pwmMap writes for 100 (39), not to 100. fan2go warns about a maxPwm that
    #       looks like a raw value, about one the pwmMap changes on a file or cmd fan, and
    #       about one that keeps the fan from spinning (0, or mapped to 0).
    maxPwm: 255
    # (Optional) How fan2go determines maxPwm if it is not set (a configured maxPwm wins):
    #   fullRange (default): full speed (255), so 100% is full speed.
    #   saturation: the saturation point of the fan, the lowest PWM value at which it reaches
    #               98% of its peak RPM (higher values hardly make it faster), derived from the
    #               measured fan curve. A fan that is at full speed at PWM 150 then uses the
    #               whole curve range up to 150. The fan analysis measures the top of the curve
    #               again to make sure of it. If a fan was analyzed by fan2go 0.16 or older, or
    #               without this setting, fan2go logs whether to run `fan2go fan --id <id> init`.
    #               Only hwmon and nvidia fans are analyzed.
    maxPwmRule: fullRange
    # Note: minPwm, startPwm and maxPwm must be in [0..255], and minPwm and startPwm
    #       must not be greater than maxPwm. minPwm > startPwm only causes a warning.
    #       Values that aren't configured are derived from the measured fan curve. If a derived
    #       minPwm or startPwm is above maxPwm (e.g. maxPwm: 100 and the fan only starts at 120),
    #       fan2go logs a warning: a configured maxPwm wins, the derived values are lowered to it.
    #       Otherwise the derived maxPwm is raised to minPwm/startPwm.
    #       Without a configured minPwm, the (configured or derived) startPwm is also the minPwm,
    #       for every fan type. File and cmd fans aren't analyzed, and hwmon/nvidia fans without an
    #       RPM sensor have no fan curve: they use the configured values only. Their minPwm is the
    #       configured minPwm, else the configured startPwm, else 0, and their maxPwm the
    #       configured maxPwm, else full speed. File and cmd fans: startPwm defaults to minPwm
    #       (at least 1).
    # (Optional) How fan2go starts this fan from standstill, see "Kick start from standstill" in docs/how-it-works.md.
    kickStart:
      # auto (default): watch every start from standstill; kick fans with a working RPM sensor at
      #                 pwm, startPwm (if configured above minPwm) or the PWM value measured by the
      #                 fan analysis, until the fan spins. Raised if it doesn't. Without a measured
      #                 or configured value, only if the target doesn't start the fan. Fans without
      #                 a working RPM sensor are only kicked if pwm or startPwm (above minPwm) is
      #                 configured.
      # fixed:          kick at pwm (required) until the fan spins, or for duration without an RPM sensor
      # off:            no kick, the fan gets its target right away. Use this for pumps and other
      #                 devices that must never get a burst of a higher PWM value.
      mode: auto
      # (Optional) PWM value of the kick, 1..255 (at most maxPwm, if configured). Required for fixed;
      # with auto, the first kick value.
      # pwm: 120
      # (Optional) How long a kick is held if fan2go can't read the RPM of the fan (no RPM sensor, or
      # one that hasn't been seen working), at least 1s. With a working RPM sensor, a kick is held
      # until the fan spins, and this has no effect.
      # A unit is required (see "Durations"). Default: 3s
      # duration: 3s
    # (Optional) Override the global fanController.pwmSetDelay for this specific fan.
    # Useful when a fan requires more or less time to respond to PWM changes than the global default.
    # pwmSetDelay: 10ms
    # (Optional) What to do with this fan while its curve can't be evaluated, e.g. because a sensor
    # can't be read or its value is stale. See "Sensor failures" in docs/how-it-works.md.
    #   restore (default): hand the fan back like on exit (see controlMode.onExit), e.g. to the automatic
    #                      control of the BIOS; max if that would leave the fan at a fixed PWM value
    #   max:               set the fan to its configured maxPwm, or full speed (255) if none
    #                      is configured. Use this if you want full cooling whenever a sensor fails.
    onSensorFailure: restore
    # (Optional) Configure how fan2go maps the internal [0..255] PWM range to
    # hardware-specific PWM values. If omitted, fan2go auto-detects the mapping
    # during fan initialization.
    #
    # Modes:
    #
    # autodetect (default): auto-detect the PWM map during fan initialization.
    pwmMap: autodetect
    #
    # identity: assume a 1:1 mapping (0→0, 1→1, ..., 255→255).
    # Use this if your fan supports the full PWM range and you want to skip
    # the initialization measurement.
    # pwmMap: identity
    #
    # linear: linearly interpolate between user-specified control points.
    # Useful when you know the endpoints (or intermediate points) but want
    # smooth values in between.
    # Note: keys and values must be in [0..255], values must be strictly monotonically increasing.
    # pwmMap:
    #   linear:
    #     0: 0
    #     255: 255
    #
    # values: step-interpolate user-specified control points.
    # Use for fans that only support a limited set of discrete PWM values
    # (e.g. off / low / medium / high).
    # Note: keys and values must be in [0..255], values must be strictly monotonically increasing.
    # pwmMap:
    #   values:
    #     0: 0
    #     64: 128
    #     192: 255
    #
    # The points without linear or values (e.g. pwmMap: {0: 0, 255: 255}) were removed in 1.0.0.
    # fan2go refuses to start with them and shows the values block that replaces them.
    # (Optional) Configure how fan2go determines the mapping from a PWM value it sets
    # to the value the fan hardware reports back. Some fans do not echo the exact value
    # written due to hardware or driver quirks. If omitted, fan2go auto-detects this
    # during fan initialization.
    #
    # Modes:
    #
    # autodetect (default): sweep all PWM values and record what the fan reports back.
    setPwmToGetPwmMap: autodetect
    #
    # identity: assume the fan reports back exactly what was set (1:1 mapping).
    # Equivalent to the --assume-pwm-map-identity flag on `fan2go fan init`.
    # setPwmToGetPwmMap: identity
    #
    # linear: linearly interpolate between user-specified control points.
    # setPwmToGetPwmMap:
    #   linear:
    #     0: 0
    #     255: 255
    #
    # values: step-interpolate user-specified control points.
    # setPwmToGetPwmMap:
    #   values:
    #     0: 0
    #     128: 128
    #     255: 255
    #
    # For some devices fan2go knows the readback formula of the driver (see "Known hardware quirks"),
    # and uses it instead of the sweep when setPwmToGetPwmMap is omitted or autodetect.
    # (Optional) Known hardware quirks of the device that fan2go applies to this fan (hwmon fans only),
    # see "Known hardware quirks". Set enabled: false to not apply them.
    # quirks:
    #   enabled: false
    # (Optional) Configure the control mode fan2go uses while running and on exit.
    # Both fields are optional; omitting controlMode entirely preserves existing behavior.
    #
    # active: the control mode to set when fan2go takes control of this fan.
    #   Accepts: "pwm" (default), "disabled", "auto", or an integer. If the mode can't be set,
    #   fan2go doesn't control the fan (there is no fallback to another mode).
    #   On hwmon fans, integers >= 3 are written to pwmX_enable as is (e.g. a driver specific mode like 5);
    #   0, 1 and 2 mean disabled, pwm and auto. Negative integers, and integers >= 3 on nvidia fans,
    #   are rejected when the config is validated. The same applies to onExit.mode.
    # onExit: what to do when fan2go exits.
    #   This also applies when a fan controller stops because of an error, and to onSensorFailure: restore.
    #   Further SIGINT/SIGTERM/SIGHUP
    #   signals during shutdown are ignored until all fans are handled; use SIGKILL to force an exit.
    #   The original state is also saved in the database (dbPath) while fan2go controls the fan. If fan2go
    #   is killed (SIGKILL, OOM, crash), the fan is handed back like on exit (to that saved state): by the
    #   fan's controller when it stops the next time, or right at the next start if that start fails (e.g.
    #   an invalid config) or the fan was removed from the config.
    #   If the start fails because of a config error, the database at the dbPath of that config is
    #   only used if the config file is owned by root and not writable by group or others; otherwise
    #   (and if the file is missing or can't be parsed) the database at the default dbPath
    #   (/var/lib/fan2go/fan2go.db) is checked.
    #   cmd and file fans are only handed back from the saved config if the database file and its
    #   directory are owned by root or the user fan2go runs as, and not writable by group or others.
    #   String shorthand:
    #     onExit: restore   # restore original control mode and PWM value (default).
    #                       # A control mode fan2go could not read when it started is not restored.
    #                       # If the original PWM value is unknown (e.g. a cmd fan without getPwm),
    #                       # the fan is set to full speed (255, through the pwmMap) instead, unless
    #                       # it is handed back to automatic control. Set speed (below) to choose
    #                       # another speed.
    #                       # After fan2go was killed, the next start sets a configured fan to its
    #                       # saved original state until its controller takes over (never lower than
    #                       # it runs already). If its original PWM is unknown, onExit: none leaves
    #                       # the fan as it is and onExit.speed is used, instead of full speed.
    #                       # If the original control mode is unknown, but fan2go can set it, the
    #                       # fan is switched to automatic control instead. Only if that fails, it
    #                       # is set back to its original PWM value (if known) in manual mode.
    #     onExit: none      # leave fan at last speed set by fan2go (useful for hardware controllers
    #                       # that remember PWM settings — see issue #416)
    #   Map form (set explicit values on exit):
    #     onExit:
    #       mode: auto      # set a specific control mode on exit
    #       speed: 128      # set a fixed speed on exit (0..255). It is mapped through the
    #                       # pwmMap of the fan (not scaled to minPwm..maxPwm) before it is written,
    #                       # like minPwm or an unscaled curve value; minPwm, startPwm and neverStop
    #                       # are not applied.
    #                       # If fan2go stops before the pwmMap of the fan is known (e.g. during the
    #                       # first analysis of a fan without a configured pwmMap or setPwmToGetPwmMap,
    #                       # or if the database couldn't be read), it writes full speed instead.
    #     # mode and speed can be combined or used independently.
    controlMode:
      active: pwm
      onExit: restore
    # By default (useUnscaledCurveValues: false) speed values from the curve are scaled
    # from 1..255 (or 1%..100%) to MinPwm..MaxPwm  and speed values < 1(%) are set to 0,
    # before they're mapped with pwmMap (the value looked up in pwmMap is then used to
    # actually set the speed in the fan's controlling device).
    # If useUnscaledCurveValues is set to true, the values from the curve for a specific temperature
    # are directly mapped with PwmMap, *without* scaling them first.
    # Note: Values between 1 and MinPwm are replaced with MinPwm, 0 stops the fan (if neverStop is
    #   also set to true, 0 is replaced with MinPwm too). All values >= MinPwm are used as is,
    #   a configured MaxPwm doesn't limit them.
    useUnscaledCurveValues: true
    # (Optional) Configuration options for sanity checks
    sanityCheck:
      # (Optional) Control the behavior of the "pwmValueChangedByThirdParty" sanity check
      # fan2go writes its PWM value again on the next update if the fan reports another one (right after a write
      # of fan2go, higher values wait until the driver's measured readback delay has passed), whether this
      # check is enabled or not. The check only reports it: it logs a warning if the value is still wrong about
      # 2 seconds later, or if fan2go had to restore it 3 times within 60 seconds. That usually means that an
      # external program (or the BIOS) is trying to control the fan at the same time as fan2go.
      pwmValueChangedByThirdParty:
        # (Optional) Whether to enable this check or not
        enabled: true
      # (Optional) Control the behavior of the "fanModeChangedByThirdParty" sanity check
      # This check reads the fan mode (automatic/manual) every throttleDuration, and right after a failed PWM write.
      # If an external program or the BIOS changed it, fan2go sets the expected mode again, once a second read
      # (after about 1.5 seconds) shows the change too. The restore is only logged at debug level.
      fanModeChangedByThirdParty:
        # (Optional) Whether to enable this check or not
        enabled: true
        # (Optional) Throttle duration for the execution of this check.
        throttleDuration: 10s
      # (Optional) Control the behavior of the "fanStalled" sanity check
      # This check warns (and notifies) once when a fan without neverStop doesn't spin (avg. RPM < 50),
      # although fan2go has set a PWM value of at least its minPwm for a few RPM polling periods.
      # It only applies to fans with an RPM sensor whose tach has been seen working (RPM >= 50 in the
      # measured fan curve data of a hwmon or nvidia fan, or since fan2go started controlling the fan or
      # reloaded its config).
      # fan2go doesn't change the PWM value because of it.
      # Default: true
      fanStalled:
        # (Optional) Whether to enable this check or not
        enabled: true
```

### Sensors

Under `sensors:` you need to define a list of temperature sensor devices that you want to monitor and use to adjust
fanspeeds. Like with fans, you can find usable devices using `fan2go detect`.

#### HwMon

```yaml
# A list of sensors to monitor
sensors:
  # A user defined ID, which is used to reference
  # a sensor in a curve configuration (see below)
  - id: cpu_package
    # The type of sensor configuration, one of: hwmon | nvidia | file | cmd | disk
    hwmon:
      # A regex matching a controller platform displayed by `fan2go detect`, f.ex.:
      # "coretemp", "it8620", "corsaircpro-*" etc.
      # The chip name printed by `sensors` (lm-sensors) works too, see "Platform names" in the fan section.
      platform: coretemp
      # The channel of this sensor as displayed by `fan2go detect`
      # (the N of its tempN_input file)
      channel: 1
```

The `index` of older versions was removed in 1.0.0, because it counted the temperature inputs of the chip and could
resolve to a different input (see [docs/sensors.md](docs/sensors.md)). fan2go refuses to start with it. Use the
number in the `Channel` column of `fan2go detect` instead: it is the N of `tempN_input` and can differ from the old
index.

#### NVIDIA

```yaml
sensors:
  - id: gpu_temp
    nvidia:
      # A regex matching a nvidia device as displayed by `fan2go detect`, must not be empty
      device: nvidia-10DE2489-0800
      # The index of this sensor as displayed by `fan2go detect`
      # (currently NVIDIA/nvml exposes only a single temperature sensor per GPU)
      index: 1
```

#### File

```yaml
sensors:
  - id: file_sensor
    file:
      # Path to the file containing sensor values
      path: /tmp/file_sensor
```

The file contains a value in milli-units, like f.ex. milli-degrees.

```bash
> cat /tmp/file_sensor
10000
```

#### CMD

Please also make sure to read the section about
[considerations for using the cmd sensor/fan](#using-external-commands-for-sensorsfans).

Just like the `file` sensor, the command must output the sensor value in milli-units,
like f.ex. milli-degrees.

```yaml
sensors:
  - id: cmd_fan
    cmd:
      # Path to the executable to run to retrieve the current sensor value
      exec: /usr/bin/bash
      # (optional) arguments to pass to the executable
      args: [ '/home/markus/myscript.sh' ]
      # (optional) maximum time the command may run before it is killed and treated as failed, default: 2s.
      # A unit is required (see "Durations").
      timeout: 2s
```

#### Disk

Reads the temperature of a block device (SATA, NVMe, etc.) using a stable device path instead of an
hwmon platform index that can change across reboots.

```yaml
sensors:
  - id: ssd_temp
    disk:
      # Full path (recommended for clarity)
      device: /dev/disk/by-id/ata-Samsung_SSD_870_EVO_1TB_S1234567890
      # Short form also accepted (prefix /dev/disk/by-id/ is auto-applied):
      # device: ata-Samsung_SSD_870_EVO_1TB_S1234567890
      # The /dev/ prefix is also optional (e.g. just "sda"):
      # device: sda

  - id: nvme_temp
    disk:
      device: /dev/disk/by-id/nvme-Samsung_SSD_980_1TB_S1234567890
      # Short form: device: nvme-Samsung_SSD_980_1TB_S1234567890
```

Requires the `drivetemp` kernel module for SATA drives (standard since kernel 5.6) or `nvme-hwmon`
for NVMe (standard since kernel 4.15). Falls back to a direct ATA SMART ioctl for SATA drives
without `drivetemp` loaded.

### Curves

Under `curves:` you need to define a list of fan speed curves, which represent the speed of a fan based on one or more
temperature sensors.

> **Speed values:** Curve values range from `0` to `255` (equivalently `0%` to `100%`).
> By default, fan2go scales these to the fan's detected (or configured) `minPwm`..`maxPwm` range.
> Without a configured `maxPwm`, `100%` is full speed (PWM `255`), unless the fan uses its
> saturation point (`maxPwmRule: saturation`).
> Fans without a measured fan curve (file and cmd fans, and fans without an RPM sensor) use the configured `minPwm`
> (else the configured `startPwm`, else 0) and the configured `maxPwm` (else full speed).
> - `0` / `0%` → fan off (unless `neverStop: true`, in which case the fan is held at `minPwm`; file and cmd fans
>   with `neverStop` need a `minPwm` or `startPwm` that isn't written as raw PWM 0, see [Fans that must never stop](docs/how-it-works.md#fans-that-must-never-stop))
> - `1`..`255` / `1%`..`100%` → linearly mapped to `minPwm`..`maxPwm`
>
> To use curve values as raw PWM values without scaling, set `useUnscaledCurveValues: true` in the fan config.
> Values between `1` and `minPwm` are then raised to `minPwm`, only `0` stops the fan.
>
> fan2go uses three kinds of values. Curve values (and `deadband`, `rampUp`, `rampDown`) are scaled as above.
> `minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed` and unscaled curve values are
> target values: fan2go maps them through the `pwmMap` of the fan before it writes them, and so are `targetPwm` of
> the API and the metric `fan2go_fan_target_pwm`. The values of the `pwmMap`, `setPwmToGetPwmMap`,
> `fan2go fan speed <value>`, `pwm` of the API and the metric `fan2go_fan_pwm` are raw values, written to (or read
> from) the device as they are.

#### Linear

To create a linear speed curve, use a curve of type `linear`.

This curve type can be used with a min/max sensor value, where the min temp will result in a curve value of `0` and the
max temp will result in a curve value of `255`:

```yaml
curves:
  - id: cpu_curve
    # The type of the curve, one of: linear | staircase | pid | function
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Sensor input value (in degrees Celsius)
      # at which the curve is at minimum speed
      min: 40
      # Sensor input value at which the curve is at maximum speed
      max: 80
```

Without `steps`, `max` must be greater than `min`. If `steps` are set too, `min` and `max` are ignored (with a
warning).

You can also define the curve in multiple, linear sections using the `steps` parameter,
where the left side refers to the sensor input value and the right side refers to the curve value at that sensor input.

```yaml
curves:
  - id: cpu_curve
    # The type of the curve
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Steps to define a section-wise defined speed curve function.
      steps:
        # Sensor value (in degrees Celsius) -> Speed
        - 40: 0%   #   0% and speed value 0 are the same
        - 41: 1%   #   1% and speed value 1 are the same and mean "run at minimum speed" (MinPwm)
          # Note: between 41 and 50°C the fan speed will be interpolated between 1% and 20%
        - 50: 20%  #  20% is equivalent to speed value ≈ 50
          # Note: between 50 and 80°C the fan speed will be interpolated between 20% and 100%
          #       for example, at 65°C it'll run at 60% speed
        - 80: 100% # 100% is equivalent to speed value 255
```

> NOTE: When using `useUnscaledCurveValues` in the fan configuration, the values specified in the curve are **not
> scaled** to the [MinPwm..MaxPwm] range of the fan, but are directly mapped with the `pwmMap` of the fan (which is
> the identity for most hwmon fans).
> In this case, it is recommended to specify curve values in the same range as the expected PWM values after scaling to
> avoid confusion.
> So if your fan has a MinPwm of 30 and a MaxPwm of 255, you should specify curve values in the [30..255] range.

Alternatively the speeds can be specified in [0..255] range:

```yaml
curves:
  - id: cpu_curve
    # The type of the curve
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Steps to define a section-wise defined speed curve function.
      steps:
        # Sensor value (in degrees Celsius) -> Speed (0-255)
        - 40: 0
        - 41: 1
        - 50: 50
        - 80: 255
```

To keep the fan from speeding up and slowing down while the temperature hovers around a steep part of the curve, a
linear curve can ignore small temperature drops (in degrees Celsius, both forms of the curve):

```yaml
curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      # (Optional) default: 0 (off)
      hysteresis:
        # The curve value only decreases once the temperature has dropped by more than 3°C,
        # and then follows the temperature 3°C later. A temperature above the last one used is followed at once.
        down: 3
      min: 40
      max: 80
```

`hysteresis.down` is in the unit of the sensor value divided by 1000, which is °C for temperature sensors (`cmd` and
`file` sensors report millidegrees).

#### Staircase

To create a staircase speed curve, use a curve of type `staircase`.

It maintains static fan speeds at defined temperature ranges.
This prevents fans from constantly ramping up and down (oscillating) in response to minor,
rapid fluctuations in sensor temperature, offering a more consistent acoustic profile.

```yaml
curves:
  - id: staircase_curve
    staircase:
      sensor: cpu_package
      # (Optional) default: 0 (off)
      hysteresis:
        # Only step down once the temperature has dropped at least 6°C below the temperature of the current
        # step (e.g. from the 80°C step at 74°C or lower).
        # A float >= 0, in the same unit as linear hysteresis.down.
        down: 6
      steps:
        # Sensor value (in degrees Celsius) -> Speed (0-255)
        - 40: 1
        - 50: 50
        - 80: 255
```

#### PID

If you want to get your hands dirty and use a PID based curve, you can use `pid`:

```yaml
curves:
  - id: pid_curve
    pid:
      sensor: cpu_package
      setPoint: 60
      p: -0.05
      i: -0.005
      d: -0.005
```

Unlike the other curve types, this one does not use the average of the sensor data
to calculate its value, which allows you to create a completely custom behaviour.
It uses the last successful (raw) reading of the sensor monitor, which is at most one
`tempSensorPollingRate` old, and only advances when a new reading has arrived, using the time
between two readings for its I and D terms. Evaluating the curve more often than the sensor is
polled therefore doesn't change its result. The curve is evaluated once per [cycle](docs/how-it-works.md#cycle), even if
several fans (or `function` curves) use it.
Keep in mind though that the control algorithm of the fan also smooths the curve value (the default one has a time
constant of 2 seconds), which adds lag to the PID loop. Use `controlAlgorithm: direct` for fans with a PID curve to
apply its value directly.

`setPoint` is the target temperature.

The curve computes its error as `setPoint - temperature`, so a temperature above the `setPoint` gives a negative
error. To cool, the gains must therefore be negative, like in the example above: then the curve value rises with the
temperature. fan2go warns if all non-zero gains are positive (the curve value then falls when it gets hotter), but
accepts it for heating use cases.

See: [PID controller on Wikipedia](https://en.wikipedia.org/wiki/Proportional%E2%80%93integral%E2%80%93derivative_controller)
for more information on what a PID controller is.

#### Function

To create more complex curves you can combine existing curves using a curve of type `function`:

```yaml
curves:
  - id: case_avg_curve
    function:
      # Type of aggregation function to use, one of: minimum | maximum | average | delta | sum | difference
      type: average
      # A list of curve IDs to use
      curves:
        - cpu_curve
        - mainboard_curve
        - ssd_curve
```

### Example

An example configuration file including more detailed documentation can be found in [fan2go.yaml](/fan2go.yaml).

### Verify your Configuration

To check whether your configuration is correct before actually running fan2go you can use:

```shell
> sudo fan2go config validate
 INFO  Using configuration file at: /etc/fan2go/fan2go.yaml
 SUCCESS  Config looks good! :)
```

or to validate a specific config file:

```shell
> fan2go -c "./my_config.yaml" config validate
 INFO  Using configuration file at: ./my_config.yaml
 WARNING  Unused curve configuration: m2_first_ssd_curve
Error: configuration validation failed: curve m2_ssd_curve: no curve definition with id 'm2_first_ssd_curve123' found
```

Warnings (e.g. about an unused curve) don't make the validation fail. An invalid config makes the command exit with
code 78 (see [Exit codes](#exit-codes)).

For hwmon fans of a device with [known hardware quirks](docs/how-it-works.md#known-hardware-quirks), `config validate` also prints tips
and warnings about settings that don't work well with that device (e.g. a `deadband` that is finer than the 8 fan
levels of a ThinkPad). They don't change the result of the validation.

## Using external commands for sensors/fans

fan2go supports using external executables for use as both sensor input, as well as fan output (and rpm input). There
are some considerations you should take into account before using this feature though:

### Security

Since fan2go requires root permissions to interact with lm-sensors, executables run by fan2go are also executed as root.
To prevent some malicious actor from taking advantage of this fan2go will only allow the execution of files that only
allow the root user (UID 0) to modify the file.

### Side effects

Running external commands repeatedly through fan2go can have unintended side effects. F.ex., on a laptop using hybrid
graphics, running `nvidia-settings` can cause the dedicated GPU to wake up, resulting in substantial increase in power
consumption while on battery. Also, fan2go expects to be able to update sensor values with a minimal delay, so using a
long running script or some network call with a long timeout could also cause problems. Each command is killed and
treated as failed after its `timeout` (default: 2s). fan2go warns if the `timeout` of a sensor command is not shorter
than the [`sensorStaleTimeout`](docs/how-it-works.md#sensor-failures): the sensor value would become stale while the command is still
running. Each command runs in its own process group: on timeout, the whole
process group is killed, including processes the command started in the background. A command that starts a
long-running background process (e.g. a daemon) and exits in time is not killed. If the background process keeps the
command's output open, fan2go uses the output shortly after the command itself has exited and closes its end of it, so
the background process should redirect its output (e.g. to `/dev/null`). With great power comes great responsibility, always
remember that :)

### Running under systemd

Commands run by the [systemd unit](#systemd) run in its sandbox, so a script that works in a shell may fail there. See
[As a Service](#systemd) for the restrictions and how to lift them with a drop-in.

## Run

After successfully verifying your configuration you can launch fan2go from the CLI and make sure the initial setup is
working as expected. Assuming you put your configuration file in `/etc/fan2go/fan2go.yaml` run:

```shell
> fan2go help
fan2go is a simple daemon that controls the fans
on your computer based on temperature sensors.

Usage:
  fan2go [flags]
  fan2go [command]

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  config      Configuration related commands
  curve       Curve related commands
  detect      Detect fans and sensors
  fan         Fan related commands
  help        Help about any command
  sensor      Print the current value of a sensor
  version     Print the version number of fan2go

Flags:
  -c, --config string           config file (default: the first fan2go.yaml found in ./, $HOME/ and /etc/fan2go/)
  -h, --help[=true|false]       help for fan2go
      --no-color[=true|false]   Disable all terminal output coloration
      --no-style[=true|false]   Disable all terminal output styling
  -v, --verbose[=true|false]    More verbose output

Use "fan2go [command] --help" for more information about a command.
> sudo fan2go
```

Alternatively you can specify the path to your configuration file like this:

```shell
> sudo fan2go -c /home/markus/my_fan2go_config.yaml
```

### Reloading the configuration

fan2go reloads its configuration when the content of the config file changes, or when it receives `SIGHUP`
(e.g. `sudo systemctl kill -s HUP fan2go`):

- The new config is validated first. If it is invalid, the error is logged and sent as a notification, and fan2go
  keeps running with the current config without touching the fans.
- A valid config replaces all fan controllers: each fan is handed back for a few seconds and then controlled with
  the new config.
- While a fan is being analyzed for the first time, the reload waits until the analysis has finished, so the
  analysis isn't started over.
- `dbPath` and `profiling` only take effect after a restart; a reload that changes them logs a warning.
- If the config file can't be watched (e.g. because the inotify limits are reached, or the config directory was
  replaced), fan2go warns once and keeps running; `SIGHUP` still works.

## As a Service

### Systemd

When installing fan2go using a package, it comes with a [systemd unit file](./fan2go.service). To enable it simply run:

```shell
sudo systemctl daemon-reload
sudo systemctl enable --now fan2go
# follow logs
journalctl -u fan2go -f
```

> NOTE: If you want to use a config path that differs from the default one, override `ExecStart` in a drop-in
> (`sudo systemctl edit fan2go`) instead of editing the unit file, which is replaced on the next package upgrade:
>
> ```ini
> [Service]
> # an empty ExecStart= removes the one of the unit
> ExecStart=
> ExecStart=/usr/bin/fan2go -c /path/to/fan2go.yaml --no-style
> ```

The unit restarts fan2go 10 seconds after it exited, unless it exited because of a config error (exit code 78, see
[Exit codes](#exit-codes)). After fixing the config, start it again with `sudo systemctl restart fan2go`.

The unit restricts what fan2go can access. Two restrictions can affect your config:

- **Network:** only connections from and to localhost are allowed (`IPAddressDeny=any`, `IPAddressAllow=localhost`).
  Setting `statistics.host` or `api.host` to `0.0.0.0` is not enough to reach them from another machine; packets from
  other addresses are dropped silently.
- **Filesystem:** the system is read-only for fan2go (`ProtectSystem=strict`), except for `/sys/class/hwmon`,
  `/sys/class/thermal`, `/sys/devices` and the unit's directories `/var/lib/fan2go`, `/etc/fan2go`,
  `/var/log/fan2go` and `/run/fan2go`. A `dbPath` outside these directories can't be written, so fan2go doesn't
  start: it needs to write its lock file (`<dbPath>.lock`) and the database. It exits with a config error (exit
  code 78) that names the directory. Keep the database in `/var/lib/fan2go` (the default): `/run/fan2go` is emptied
  at every boot.

To lift one of them, add a drop-in with `sudo systemctl edit fan2go`, for example:

```ini
[Unit]
# a custom dbPath on another file system: start fan2go after it is mounted
RequiresMountsFor=/srv/fan2go

[Service]
# allow remote Prometheus scrapes and API clients from the local network
# (statistics.host / api.host must be set to 0.0.0.0 or that interface's address, too)
IPAddressAllow=192.168.1.0/24
# make a custom dbPath writable
ReadWritePaths=/srv/fan2go
```

A directory in `ReadWritePaths=` must exist: create it first (e.g. `sudo mkdir -p /srv/fan2go`). Otherwise systemd
can't set up the sandbox, and the start fails with `status=226/NAMESPACE` before fan2go runs, every 10 seconds.

Then restart fan2go with `sudo systemctl restart fan2go`.

#### External commands

[External commands](#using-external-commands-for-sensorsfans) of `cmd` fans and sensors run inside the same sandbox, so
a script that works in a shell may fail under the unit. These restrictions may affect them:

- `PrivateTmp=true` gives fan2go its own, empty `/tmp`, and `ProtectHome=true` hides `/home`, `/root` and
  `/run/user`. Scripts that need the X server (e.g. `nvidia-settings`, which needs `/tmp/.X11-unix` and an
  `.Xauthority` file) or files in a home directory may fail.
- Device access is limited to the devices the unit allows (`DeviceAllow=`). Tools that talk to USB or HID devices,
  e.g. `liquidctl`, need access to them (e.g. `DeviceAllow=char-hidraw rw` and `DeviceAllow=char-usb_device rw`).
  `ipmitool` on the local BMC (in-band, `/dev/ipmi0`) needs `DeviceAllow=char-ipmidev rw`.
- The network restriction above applies to commands, too, e.g. to `ipmitool -I lanplus`.
- `NoNewPrivileges=true` and the limited capabilities (`CapabilityBoundingSet=`) keep commands from gaining
  privileges: `sudo`, `su` or `runuser` don't work in scripts.
- The system call filter (`SystemCallFilter=`) and `MemoryDenyWriteExecute=true` may break some tools, e.g. runtimes
  with a JIT compiler or code that uses libffi closures.
- The system is read-only except for the paths above, and `MemoryMax=256M` and `TasksMax=512` include the commands.

Lift what your commands need with the same kind of drop-in (`sudo systemctl edit fan2go`), not by editing the unit
file, which is replaced on the next package upgrade. For example:

```ini
[Service]
# scripts in /root or /home
ProtectHome=false
# liquidctl
DeviceAllow=char-hidraw rw
DeviceAllow=char-usb_device rw
# ipmitool on the local BMC
DeviceAllow=char-ipmidev rw
```

Then restart fan2go with `sudo systemctl restart fan2go`.

### Exit codes

| Code | Meaning                                                                                                    |
|------|------------------------------------------------------------------------------------------------------------|
| 0    | fan2go stopped normally (e.g. after `SIGINT` or `SIGTERM`), or the command succeeded                       |
| 1    | Any other error, e.g. no configured fan could be found, or an invalid command line                         |
| 69   | Not supported: a command that prints a single value can't read it because the device doesn't provide it, e.g. `fan2go fan --id <id> rpm` for a fan without an RPM sensor |
| 78   | Config error: the config file can't be found, read, parsed or validated, its curves can't be set up (e.g. a curve dependency cycle), the `dbPath` directory isn't writable, or the daemon finds a database written by a newer fan2go version |

The codes are the same for the daemon and for the other commands, e.g. `fan2go config validate` exits with 78 for an
invalid config. fan2go isn't restarted by systemd after a config error, since a restart can't fix it. "No fan could be
found" is not a config error: the hardware may just not be available yet (e.g. a driver that is loaded late), so
systemd restarts fan2go after it.

## CLI Commands

Although fan2go is a fan controller daemon at heart, it also provides some handy cli commands to interact with the
devices that you have specified within your config.

### Fans interaction

```shell
> fan2go fan --id cpu speed 100

> fan2go fan --id cpu speed
100 (39 %)

> fan2go fan --id cpu rpm
546 RPM

> fan2go fan --id cpu mode
No control, 100% all the time (0)

> fan2go fan --id cpu mode auto
Automatic control by integrated hardware (2)
```

`fan speed <value>` and `fan mode <value>` refuse to run while the fan2go daemon runs with the same `dbPath`: the
daemon controls the fans and would overwrite the value on its next update. Stop the daemon first (e.g.
`sudo systemctl stop fan2go`), or change the config of the fan (its curve, `minPwm`/`maxPwm` or `controlMode`)
instead. Reading values works while the daemon runs: `fan speed` and `fan mode` without a value, `fan rpm` and
`fan curve`.

`fan speed` (without a value), `fan rpm` and `sensor` print the value with its unit, e.g. `128 (50 %)`, `1200 RPM`
and `46.0 °C`. `fan speed` reads and writes raw PWM values (0..255, the percentage is of 255): a value is written as it
is, without the `minPwm`..`maxPwm` scaling and the `pwmMap` of the fan. `fan mode <value>` takes `auto`, `pwm`,
`disabled` or the `pwm_enable` value `0` (disabled), `1` (pwm) or `2` (auto). The output of the CLI is meant for humans and can change in any release (see
[RELEASING.md](RELEASING.md)); for programs, use the [REST API](#api) or the event stream. If the fan can't provide the
value (`fan rpm` for a fan without an RPM sensor, `fan speed` for a fan whose PWM value can't be read back), the
command prints an error to stderr and exits with code 69 (see [Exit codes](#exit-codes)); a failed read exits with 1.

### Sensors

```shell
> fan2go sensor --id cpu_package
46.0 °C
```

`sensor` reads the sensor once and prints the value in degrees Celsius (the raw value in millidegrees divided by
1000), not the moving average the curves use.

### Print curves

`fan2go curve list` prints the configuration of all curves, or of the curve given with `--id`.

### Print fan curve data

For each newly configured fan **fan2go** measures its fan curve and stores it in a db for future reference. You can take
a look at this measurement using the following command:

```shell
> sudo fan2go fan --id cpu curve
cpu

  Min PWM             30
  Start PWM           30
  Max PWM             255
  Max PWM Rule        fullRange: the full range
  Measured Start PWM  -
  Measured Max PWM    -

No fan curve data yet...

> sudo fan2go fan --id in_front curve
in_front

  Min PWM             0
  Start PWM           0
  Max PWM             194
  Max PWM Rule        saturation: the lowest PWM value with 98% of the peak RPM
  Measured Start PWM  0
  Measured Max PWM    194

 1994 ┤                                                                          ╭────────────────────────
 1900 ┤                                                                       ╭──╯
 1805 ┤                                                                  ╭────╯
 1711 ┤                                                             ╭────╯
 1616 ┤                                                        ╭────╯
 1522 ┤                                                    ╭───╯
 1427 ┤                                               ╭────╯
 1333 ┤                                          ╭────╯
 1238 ┤                                    ╭─────╯
 1144 ┤                               ╭────╯
 1049 ┤                         ╭─────╯
  955 ┤                   ╭─────╯
  860 ┤             ╭─────╯
  766 ┤       ╭─────╯
  671 ┤ ╭─────╯
  577 ┼─╯
                                               RPM / PWM (256 points)
```

The PWM values in the table and the x axis of the graph are target values (before the `pwmMap`, see the
[glossary](docs/daemon.md#glossary)), the y axis is RPM. With `--verbose`, the command also prints the saved RPM curve
as JSON.

## Statistics

fan2go has a prometheus exporter built in, which you can use to extract data over time. Simply enable it in your
configuration and you are good to go:

```yaml
statistics:
  # Whether to enable the prometheus exporter or not
  enabled: true
  # The host to listen for connections (default: 127.0.0.1, i.e. only local scrapes),
  # use 0.0.0.0 to allow remote scrapes
  host: 127.0.0.1
  # The port to expose the exporter on
  port: 9000
```

You can then see the metrics on [http://localhost:9000/metrics](http://localhost:9000/metrics) while the fan2go daemon
is
running.

> [!NOTE]
> Before fan2go 1.0.0, the exporter listened on all interfaces by default. If a Prometheus server on another machine
> scrapes fan2go, set `host: 0.0.0.0` (or the address of a specific interface).
> When fan2go runs with the provided systemd unit, remote scrapes also need a drop-in that allows them, see
> [As a Service](#systemd).

The exported values are the ones fan2go maintains anyway, so a scrape doesn't read any sensor or fan. All metrics
have the label `id` (of the sensor, curve or fan), except the `fan2go_stream_*` metrics:

- `fan2go_sensor_value`: the moving average of the sensor (`tempRollingWindowSize`), which is also what the curves
  use, in millidegrees Celsius (`46000` is 46 °C; `file` and `cmd` sensors report their values in this unit too);
  missing until the first successful reading of the sensor,
- `fan2go_sensor_stale`: 1 while the sensor value is stale (no successful reading yet, or the last one is older than
  `sensorStaleTimeout`), so the curves that use it fail; 0 otherwise,
- `fan2go_sensor_last_reading_timestamp_seconds`: the Unix time (in seconds) of the last successful reading of the
  sensor; missing until the first one,
- `fan2go_sensor_read_failures_total`: the number of failed readings of the sensor since fan2go started (or
  reloaded its config),
- `fan2go_fan_pwm`: the PWM value (0-255) the fan reported when fan2go read it last (raw value, after the `pwmMap`,
  like `pwm` of the API); missing if the fan can't report its PWM value (e.g. nvidia fans, cmd fans without `getPwm`),
- `fan2go_fan_target_pwm`: the PWM value (0-255) fan2go last chose for the fan (target value, before the `pwmMap`, in
  the same range as `minPwm` and `maxPwm`, like `targetPwm` of the API); missing while fan2go doesn't control the fan
  (e.g. during the fan initialization, or after it handed the fan back),
- `fan2go_fan_rpm`: the RPM (revolutions per minute) the fan reported when fan2go read it last (like `rpm` of the
  API); missing if the fan has no RPM sensor,
- `fan2go_fan_rpm_moving_avg`: the moving average of the fan's RPM (`rpmRollingWindowSize`), which fan2go uses for
  its decisions (like `rpmMovingAvg` of the API); missing if the fan has no RPM sensor,
- `fan2go_curve_value`: the value of the curve, 0-255 (curve units: `255` is 100 %, before the scaling to the
  `minPwm`..`maxPwm` of a fan); missing while the curve can't be evaluated (e.g. a sensor is
  stale), since the fans don't follow it then,
- `fan2go_curve_failing`: 1 while the curve can't be evaluated (the fans that use it apply their `onSensorFailure`
  action), 0 otherwise; missing before the first evaluation,
- `fan2go_controller_stalls_total`: the number of stalls of the fan, with or without `neverStop`: times it stopped
  spinning although fan2go set a PWM value at which it should spin. A stall counts once until the fan spins again,
  however often fan2go raises the `minPwm` of a `neverStop` fan meanwhile (see [Monitoring](docs/how-it-works.md#monitoring)),
- `fan2go_controller_kick_starts_total`, `fan2go_controller_failed_kick_starts_total`: the number of kicks that
  should start a fan from standstill, and of those that didn't start it (see [Kick start](docs/how-it-works.md#kick-start-from-standstill)),
- `fan2go_controller_kick_start_pwm`: the PWM value (0-255) of the last kick (0 if there was none since fan2go started or
  reloaded its config). Like `fan2go_fan_target_pwm`, this is the value *before* applying the `pwmMap`, in the same
  range as `minPwm`, `startPwm` and `kickStart.pwm`,
- `fan2go_controller_unexpected_pwm_values_total`: the number of PWM changes by a third party that fan2go confirmed,
  by a second read or by 3 restores within 60 seconds (see [PWM of `<fan>` was changed by third party](#warning-pwm-of-fan-was-changed-by-third-party)),
- `fan2go_controller_pwm_read_glitches_total`, `fan2go_controller_control_mode_read_glitches_total`: unexpected PWM
  values and control modes that a second read didn't confirm (read glitches),
- `fan2go_controller_pwm_restores_total`: the number of times the fan reported another PWM value than fan2go set
  (lower or higher), and fan2go set its value again at once, before a second read could confirm a third party
  change (a read glitch, or a third party). Repeated restores shortly after one write count once,
- `fan2go_controller_min_pwm_increases_total`, `fan2go_controller_min_pwm_offset`: the number of times fan2go raised
  the `minPwm` of a `neverStop` fan because it stalled, and the current total offset (in target PWM steps, added to
  `minPwm`),
- `fan2go_controller_state{id, state}`: 1 for the current state of the fan controller, 0 for the others. The states
  are `initializing`, `waitingForSensors` (the controller waits for its curve before it takes control of the
  fan, see [Sensor failures](docs/how-it-works.md#sensor-failures)), `running`, `sensorFailureMax` (the curve fails, the fan runs at its max PWM),
  `sensorFailureRestored` (the curve fails, the fan was handed back), `stoppedPwmWriteFailed`,
  `stoppedStalled` (a `neverStop` fan didn't spin even at its max PWM), `stoppedError` and `stopped`,
- `fan2go_stream_clients`, `fan2go_stream_events_total{type}`, `fan2go_stream_values_dropped_total`,
  `fan2go_stream_disconnects_total{reason}`, `fan2go_stream_rejected_total` and `fan2go_stream_encode_errors_total`:
  the clients of the [event stream](docs/api.md#event-stream), the events sent to them, the `values` events slow clients
  skipped, why streams ended (`client`, `writeTimeout` or `closed`), the streams refused because
  `api.maxStreamClients` clients were connected, and how often data of the stream couldn't be encoded (should stay
  0, see the log). They count since fan2go started.

Metrics that are `0` or `1` (`fan2go_sensor_stale`, `fan2go_curve_failing`, `fan2go_controller_state`) are gauges;
the `_total` metrics are counters. Counters end in `_total`, names are snake_case, and label values (states, reasons) are camelCase, like the values in
the config and the API. A metric has the same name and meaning as the field of the API (see the
[glossary](docs/daemon.md#glossary)).

> [!NOTE]
> fan2go 1.0.0 renamed metrics of 0.16: `fan2go_controller_unexpected_pwm_value_count` is
> `fan2go_controller_unexpected_pwm_values_total`, `fan2go_controller_increased_minPwm_count` is
> `fan2go_controller_min_pwm_increases_total`, `fan2go_controller_minPwm_offset` is
> `fan2go_controller_min_pwm_offset`. `fan2go_fan_pwm` was the raw value fan2go wrote and is the value it read now
> (use `fan2go_fan_target_pwm` for what fan2go chose), and `fan2go_fan_rpm` was the moving average and is the last
> reading now (the average is `fan2go_fan_rpm_moving_avg`). The controller states are camelCase
> (`sensorFailureMax` instead of `sensor_failure_max`).

For example, `fan2go_sensor_stale == 1`, `fan2go_controller_state{state=~"stopped.+|sensorFailure.+"} == 1` or
`increase(fan2go_controller_stalls_total[15m]) > 0` can be used as alerts.

## API

fan2go has a read-only HTTP API for tools like [fan2go-tui](https://github.com/markusressel/fan2go-tui). It is off by
default:

```yaml
api:
  # Whether to enable the API or not
  enabled: false
  # The host to listen for connections
  host: 127.0.0.1
  # The port to listen for connections
  port: 9001
  # (Optional) default: 10. The maximum number of clients of the event stream (/stream) at the same time.
  # More are answered with 503 Service Unavailable. Each one can hold up to 8 MiB while it reads its first events.
  maxStreamClients: 10
```

When fan2go runs with the provided systemd unit, clients on other machines also need a drop-in that allows them, see
[As a Service](#systemd).

It has REST endpoints (`/fan`, `/sensor`, `/curve`, `/controller`, `/warnings`) and an event stream (`/stream`) that
pushes every change. The endpoints, the event stream, the data formats and what stays stable across releases are
described in [docs/api.md](docs/api.md).

# How it works

A short overview. The full explanation, with all the details, is in [docs/how-it-works.md](docs/how-it-works.md).

- **Detection:** fan2go finds hwmon chips, sensors and fans through libsensors, or by scanning `/sys/class/hwmon`
  itself if libsensors isn't installed. A few devices have [known hardware quirks](docs/how-it-works.md#known-hardware-quirks)
  that fan2go handles automatically.
- **Initialization:** the first time fan2go sees a fan, it measures the fan's RPM curve and its start and maximum PWM
  values. This takes a few minutes per fan and **stops the fan** if it is a hwmon or nvidia fan with an RPM
  sensor, also with `neverStop: true`
  ([how to avoid that](docs/how-it-works.md#fans-that-must-never-stop)). The results are saved in the database at
  `dbPath`; `fan2go fan --id <id> init` measures a fan again.
- **Monitoring:** sensors and fan RPM are read continuously and smoothed. A stopped fan gets a short
  [kick](docs/how-it-works.md#kick-start-from-standstill) to start it. A `neverStop` fan that stalls gets more power.
- **Sensor failures:** when a fan's curve can't be evaluated (e.g. a sensor stopped delivering values), the fan is
  handed back like on exit, usually to the BIOS (`onSensorFailure: restore`, the default), or set to full speed
  (`max`, also used by `restore` when the hand back would leave the fan at a fixed PWM value). See
  [Sensor failures](docs/how-it-works.md#sensor-failures).
- **Control:** every `fanController.adjustmentTickRate` (200 ms), fan2go evaluates all curves, smooths each fan's
  target with its control algorithm ([direct](docs/how-it-works.md#direct-control-algorithm) by default, or
  [pid](docs/how-it-works.md#pid-control-algorithm)), and writes the PWM values.

# FAQ

## Why are my SATA HDD drives not detected?

**TL;DR**: `modprobe drivetemp`

While _lm-sensors_ doesn't provide temperature sensors of SATA drives by default, you can use the kernel module
`drivetemp` to enable this. See [here](https://wiki.archlinux.org/title/Lm_sensors#S.M.A.R.T._drive_temperature)

## WARNING: PWM of `<fan>` was changed by third party!

If you see this log message while running fan2go, fan2go detected a change of the PWM value for the given fan
that was not caused by fan2go itself. This usually means that fan2go is not the only program controlling the fan
and something else (like f.ex. the mainboard or another fan control software) is also running and changing the speed
of the fan, competing with fan2go. Since fan2go cannot figure out what other software is, you have to investigate
this yourself.

fan2go writes its own value again on the next update whenever the fan reports another one, whether this check is
enabled or not (right after a write of fan2go, a higher value waits until the measured readback delay of the driver,
at most 2 seconds, has passed). It only warns once the change is confirmed: the PWM value still doesn't match about 2 seconds later,
it changed again after fan2go restored it, or fan2go had to restore it 3 times within 60 seconds. A single wrong
reading (e.g. when the BIOS and the kernel driver access the same chip at the same time) is restored too, but not
reported, and neither is a reported value that is still on its way from the previous value of fan2go to the new
one. Every restore is counted in the `fan2go_controller_pwm_restores_total` metric: if a fan
runs slower or faster than expected now and then without a warning, check it.

While the PWM value keeps being changed, only the first change, every 25th change in a row and the recovery are
logged. Every confirmed change is counted in the `fan2go_controller_unexpected_pwm_values_total` metric
(see [Statistics](#statistics)).

Another common reason this message can occur is when the driver of the fan in question does not actually support
setting the PWM directly and uses some kind of virtual PWM instead. This has been a problem mostly on AMD graphics
cards but is probably not limited to them. See #64 for more detail.

If you are sure that this warning is not justified, you can disable this check on a per-fan basis.
See the `sanityCheck` section in the [fan configuration](#advanced-options) for more details.

## Why doesn't my fan get faster in the upper part of the curve?

Many fans reach their top speed well below PWM 255. By default, curve value `100%` is full speed (PWM 255), like
in fan2go 0.16, so such a fan runs at the same speed in the upper part of the curve. To use the whole
curve range for speed changes, set `maxPwmRule: saturation` for the fan (and run `fan2go fan --id <id> init` if fan2go
asks for it), or set `maxPwm` to the PWM value at which the fan reaches its top speed. `fan2go fan --id <id> curve`
shows the saturation point that fan2go measured ("Measured Max PWM"; marked "unverified" until an analysis with
`maxPwmRule: saturation` has verified it).

## My components are overheating during initialization, what can I do about this?

**TL;DR**: Analyze the fans while the system is idle, one fan at a time.

The initialization phase measures the RPM curve of each fan with an RPM sensor (hwmon and nvidia fans). It takes a few
minutes per fan and stops the fan several times, which can lead to overheating of components that are under load.
Normally it runs only once per fan: the result is saved and used on every later start (see
[Initialization](docs/how-it-works.md#initialization)).

Configuring `minPwm`, `startPwm` or `maxPwm` does not skip it: fan2go analyzes a hwmon or nvidia fan without saved data
whether these options are set or not. To reduce the risk:

- Set `runFanInitializationInParallel: false`, so only one fan at a time is analyzed. The other fans stay as they
  are (e.g. under the control of the BIOS) until it is their turn.
- Run the first start, or `fan2go fan --id <id> init` for one fan at a time with the daemon stopped, while the system is
  idle, and watch the temperatures.
- For a fan that must keep spinning during the analysis, see [Fans that must never stop](docs/how-it-works.md#fans-that-must-never-stop).

# Dependencies

See [go.mod](go.mod)

# Similar Projects

* [nbfc-linux](https://github.com/nbfc-linux/nbfc-linux)
* [thinkfan](https://github.com/vmatare/thinkfan)

# License

```
fan2go
Copyright (C) 2021  Markus Ressel

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published
by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
```
