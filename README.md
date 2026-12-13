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
[![Documentation](https://img.shields.io/badge/docs-markusressel.github.io%2Ffan2go-blue)](https://markusressel.github.io/fan2go/)
[![License](https://img.shields.io/badge/license-AGPLv3-blue.svg)](/LICENSE)

</div>

<p align="center"><img src="docs/images/tui.png" width=90% alt="fan2go-tui showing the RPM curves that fan2go measured for two fans, with the current PWM value and speed of each"></p>

fan2go controls the fans of your computer. You tell it which temperature each fan should follow, and it sets the fan
speeds from curves you define. It runs on Linux, usually as a systemd service.

**Documentation: [markusressel.github.io/fan2go](https://markusressel.github.io/fan2go/)**

# Features

* [x] Intuitive YAML based configuration
* [x] Massive range of supported devices
    * [x] lm-sensors (hwmon) based sensors and fans
    * [x] Fans and temperature sensor on NVIDIA GPUs ([nvml](https://developer.nvidia.com/management-library-nvml))
    * [x] File based fan/sensor for control/measurement of custom devices
    * [x] Command based fan/sensor
* [x] Per fan user-defined speed curves
* [x] Fully customizable and composable curve definitions
* [x] **Stable** device paths after reboot
* [x] Takes the fans back after a resume from suspend, when the BIOS has reset them
* [x] Automatic analysis of fan properties, like:
    * [x] RPM curve
    * [x] minimum and maximum PWM
* [x] Error notifications
* [x] Prometheus exporter
* [x] (optional) REST API and event stream

# UI Clients

fan2go is first and foremost a daemon that runs in the background. It also has a few
[CLI commands](https://markusressel.github.io/fan2go/reference/cli/) and an optional local HTTP
[API](https://markusressel.github.io/fan2go/reference/api/) that other programs, e.g. UI clients, can use.

[fan2go-tui](https://github.com/markusressel/fan2go-tui) - (Official) Terminal UI for fan2go.

[![asciicast](https://asciinema.org/a/1099673.svg)](https://asciinema.org/a/1099673)

# Installation

fan2go uses the hwmon devices of the kernel. Set up [lm-sensors](https://wiki.archlinux.org/index.php/Lm_sensors#Installation)
first, so the kernel modules for your hardware are loaded.

## Arch Linux ![](https://img.shields.io/badge/Arch_Linux-1793D1?logo=arch-linux&logoColor=white)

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

When an update of `fan2go` contains breaking changes, it prints upgrade notes. `fan2go-git` gets breaking changes
before they are released, and their notes only after the release. The full notes for every version are on the
[releases page](https://github.com/markusressel/fan2go/releases).

## Other distributions

- ![](https://img.shields.io/badge/.deb-A81D33?logo=debian&logoColor=white) [Debian / Ubuntu](https://markusressel.github.io/fan2go/getting-started/install/#debian-ubuntu): `.deb` packages of every release
- ![](https://img.shields.io/badge/.rpm-51A2DA?logo=fedora&logoColor=white) [Fedora / openSUSE](https://markusressel.github.io/fan2go/getting-started/install/#fedora-opensuse): `.rpm` packages of every release
- ![](https://img.shields.io/badge/binary-333333?logo=linux&logoColor=white) [Other Linux systems](https://markusressel.github.io/fan2go/getting-started/install/#binary): plain binaries for `amd64`, `arm64`, `ppc64le`, `s390x` and `riscv64`
- ![](https://img.shields.io/badge/nixpkgs-5277C3?logo=nixos&logoColor=white) [NixOS and other community packages](https://markusressel.github.io/fan2go/getting-started/install/#community-maintained-packages)
- [Verify a download](https://markusressel.github.io/fan2go/getting-started/install/#verify-a-download) · [Build from source](https://markusressel.github.io/fan2go/getting-started/install/#compile-yourself)

# Configuration

fan2go reads `/etc/fan2go/fan2go.yaml`. It has three lists: the **fans** to control, the **sensors** to read, and
the **curves** that turn a temperature into a fan speed:

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798   # the chip on the mainboard: part of its name in `fan2go detect`
      rpmChannel: 1
    neverStop: true       # never stop this fan
    curve: cpu_curve

sensors:
  - id: cpu_package
    hwmon:
      platform: coretemp
      channel: 1

curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      min: 40             # at 40 °C and below, the fan runs at its lowest speed
      max: 80             # at 80 °C and above, it runs at full speed
```

> [!WARNING]
> The first time fan2go sees a fan with an RPM sensor, it measures the fan for a few minutes and **stops it** several
> times, also with `neverStop: true`. See [Fans that must never stop](https://markusressel.github.io/fan2go/how-it-works/#fans-that-must-never-stop).

[First steps](https://markusressel.github.io/fan2go/getting-started/first-steps/) walks you through it: finding your fans with `fan2go detect`,
checking the config with `fan2go config validate`, and running fan2go as a service. Every option is described in
[Configuration](https://markusressel.github.io/fan2go/configuration/), and the [example configuration](fan2go.yaml) has comments on each.

# Documentation

| | |
|---|---|
| [Getting started](https://markusressel.github.io/fan2go/getting-started/install/) | Install, first steps |
| [How it works](https://markusressel.github.io/fan2go/how-it-works/) | What fan2go does with a fan, from detection to control |
| [Configuration](https://markusressel.github.io/fan2go/configuration/) | Every option of fans, sensors and curves, with defaults |
| [Guides](https://markusressel.github.io/fan2go/guides/service/) | The systemd unit and its sandbox, external commands, FAQ |
| [Reference](https://markusressel.github.io/fan2go/reference/cli/) | Commands and exit codes, the API, Prometheus metrics, known hardware quirks |
| [Development](https://markusressel.github.io/fan2go/development/) | Design documents: how the core systems work and why |

The documentation is also in [`docs/`](docs/index.md). Each release has its own version on the site.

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
