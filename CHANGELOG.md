# Changelog

All notable changes to fan2go are documented in this file. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and fan2go adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html) (see [RELEASING.md](RELEASING.md)). Releases up to 0.16.0
are described on the [releases page](https://github.com/markusressel/fan2go/releases).

## [Unreleased]

fan2go 1.0.0 is the first release with a stable interface: config keys, exit codes, CLI commands, metrics, the push
API and the database format follow semantic versioning from now on. It fails safe when sensors, curves or PWM writes
fail, hands fans back after crashes, kick-starts fans from standstill, knows hardware quirks of several drivers, and
has a documentation site. Many old config forms are gone: run `fan2go config validate` before you restart it.

### Upgrade notes

- **Check your config before you restart.** fan2go 1.0.0 refuses to start with a config it would have misread
  (exit code 78) and names the key and what to write instead. Run `sudo fan2go -c /etc/fan2go/fan2go.yaml config validate`
  after the upgrade and fix what it reports. On a config reload, the current config stays active. See
  [Verify your configuration](docs/configuration/index.md#verify-your-configuration).
- **Every duration needs a unit.** `fanResponseDelay: 2` becomes `2s`, `tempSensorPollingRate: 200` becomes `200ms`
  (plain numbers were seconds for `fanResponseDelay`, milliseconds for the others). This includes `FAN2GO_*`
  environment variables and `fan init --fan-response-delay`. See [Durations](docs/configuration/index.md#durations).
- **Removed config forms.** `controlLoop` (use `controlAlgorithm.pid`, with `p: 0` or `d: 0` for a gain the old
  block left out), the top-level `controllerAdjustmentTickRate` (use `fanController.adjustmentTickRate`),
  `maxPwmChangePerCycle` (use `rampUp` and `rampDown` per second), a `pwmMap` of bare points (put them under
  `values:`) and the sensor `hwMon.index` (use `hwMon.channel` from `fan2go detect`; it can differ). The keys fan2go
  fills in itself (`sysfsPath`, `pwmPath`, `tempInput` and the like) can't be set anymore. See
  [Upgrading from 0.16](docs/configuration/fans.md#upgrading-from-016).
- **`index` of hwmon fans is removed.** It counted the fans of the chip, so it could change to another fan, e.g. with
  another libsensors version. Run `fan2go detect` and write the `RPM Channel` of the fan as `rpmChannel`; it can differ
  from the index. If it is `N/A`, use the row with the same `PWM Channel` that has an `RPM Channel`; without one, the fan
  has no RPM sensor: write its `PWM Channel` as `pwmChannel` instead. NVIDIA fans keep their `index`. See
  [HwMon](docs/configuration/fans.md#hwmon). ([#666])
- **Stricter values.** Polling and tick rates of 0, rolling windows of 0, PWM limits outside `0..255` or with `minPwm`
  above `maxPwm`, `pwmMap` values above 255 (cmd and file fans whose scripts expect e.g. `0..1000` must scale them
  themselves), linear curves whose `min` isn't below `max`, a `pid` control algorithm with `i: 0` or one that is
  unstable at your tick rate, `neverStop` on a file or cmd fan without `minPwm` or `startPwm`, NVIDIA fans without
  `device` or `index`, and entries without an `id` are rejected. `config validate` names what is wrong, also in rarer
  cases.
- **NVIDIA fans take PWM values `0..255`, not percent.** All other fans already used `0..255`. fan2go passed the
  values of NVIDIA fans on as percent and cut everything above 100, so a config copied from another fan ran the GPU
  fan at full speed from 100 on. Now one scale applies to every fan. Multiply `minPwm`, `startPwm`, `maxPwm`,
  `pwmMap`, `kickStart.pwm` and `onExit.speed` of NVIDIA fans by 2.55 (`maxPwm: 100` becomes `255`). Unscaled curve
  values are `0..255` too: write `127` or `"50%"` for half speed. fan2go warns about values that look like percent and
  converts the saved analysis data. See [NVIDIA](docs/configuration/fans.md#nvidia).
- **Commands of cmd fans and sensors run as the user `fan2go`.** Commands that need root (e.g. `nbfc`, `liquidctl`,
  `smartctl`, scripts that write to sysfs) fail until you add `runAsRoot: true` to them. The packages create the
  user; with the binary, create it yourself. Files named in `args` must be owned by root and not writable by others.
  See [Which user a command runs as](docs/guides/external-commands.md#which-user-a-command-runs-as).
- **A failing sensor hands the fan back.** When the curve of a fan can't be evaluated (a sensor without a reading for
  `sensorStaleTimeout`, 10 s by default), the fan goes back to its original mode, usually the BIOS, until the sensor
  works again. A fan without an automatic mode (file fans, cmd fans without `setMode`) runs at full speed instead.
  0.16 kept the last value of most failing sensors. Set `onSensorFailure: max` for full speed on every fan, e.g. for a
  case fan that follows a GPU sensor. See [Sensor failure](docs/configuration/fans.md#sensor-failure).
- **The default control algorithm is `direct`** with a time constant of 2 s, instead of `pid`. Fans settle about as
  fast and don't overshoot at slow tick rates. Set `controlAlgorithm: pid` to keep the old one; an omitted PID gain
  now takes its default instead of 0. See [Smoothing](docs/configuration/fans.md#smoothing).
- **On exit, a fan whose original PWM can't be read runs at full speed** (e.g. cmd fans without `getPwm`), unless it
  goes back to automatic control, or `controlMode.onExit` is `none` or sets a `speed`. Nothing controls the fan after
  fan2go stops, so full speed is the safe choice. 0.16 set it to 0, which could stop it. `onExit.speed` is now mapped
  through the `pwmMap`, like every other value. See [On exit](docs/configuration/fans.md#on-exit).
- **A fan that can't be controlled is handed back.** If the driver rejects manual mode, or writing the PWM value keeps
  failing for 10 s, fan2go stops controlling the fan until a restart or reload, and notifies you. 0.16 set such a fan to
  full speed or kept trying. The log names the cause, e.g. `thinkpad_acpi` without `fan_control=1`.
- **`minPwm`, `startPwm` and `maxPwm` work the same on every fan type.** File and cmd fans now respect `minPwm` and
  `maxPwm` (a value before the `pwmMap`), and a `startPwm` without `minPwm` is the floor of the fan. On hwmon and
  NVIDIA fans, an unscaled curve value between 1 and `minPwm` runs the fan at `minPwm` instead of stopping it. See
  [Speed range](docs/configuration/fans.md#speed-range).
- **Kick start and stall detection are on.** A fan with an RPM sensor that stands still when it should spin gets a
  short burst; set `kickStart: { mode: off }` for pumps. `neverStop` now really raises the minimum PWM of a stalled
  fan. If it still reads 0 RPM at full speed, fan2go hands it back. This also happens to a spinning fan whose RPM sensor
  broke, or that has none connected and uses `mode: off`: check the RPM reading of pumps. See
  [Never stop and kick start](docs/configuration/fans.md#never-stop-and-kick-start).
- **Environment variables need the prefix `FAN2GO_`.** `DBPATH` is ignored now (with a warning): write
  `FAN2GO_DBPATH`. See [Environment variables](docs/configuration/index.md#environment-variables).
- **Exit codes.** Config errors exit with 78, and systemd doesn't restart fan2go then: fix the config and run `sudo
  systemctl restart fan2go`. `fan speed` and `fan rpm` print an error and exit with 69 when a fan can't report the
  value, instead of `N/A`. CLI output is for humans now (`46.0 °C`, `1200 RPM`) and can change in any release. Scripts
  should read values from the [REST API](docs/reference/api.md). There is no `--json` option yet; it is planned,
  starting with `fan2go detect` ([issue 417](https://github.com/markusressel/fan2go/issues/417)). See [Exit
  codes](docs/reference/cli.md#exit-codes).
- **The Prometheus exporter listens on `127.0.0.1`.** Set `statistics.host: 0.0.0.0` for remote scrapes (the systemd
  unit also needs an `IPAddressAllow=` drop-in). Three metrics are renamed, `fan2go_sensor_value` is the
  moving average now, and a value that isn't available is missing instead of 0. See
  [Changes in 1.0.0](docs/reference/metrics.md#changes-in-100).
- **REST API fields renamed.** In `/sensor`, `configuration` is `config` and `movingAvg` is `value` now. All fields are
  camelCase (`config.hwMon.sysfsPath`), missing values are `null` instead of 0, and errors are problem details.
  Applications should use the new event stream. See [Changes in 1.0.0](docs/reference/api.md#changes-in-100).
- **`fan init`, `fan reset`, and setting a value with `fan speed` or `fan mode` need a stopped daemon** if it uses the
  same database. Stop it first: `sudo systemctl stop fan2go`.
- **Update your own copy of the systemd unit.** If you copied `fan2go.service` to `/etc/systemd/system`, replace it with
  the one of this release. With the old one, commands of cmd fans and sensors fail, and systemd keeps restarting fan2go
  after a config error. See [Running fan2go](docs/guides/service.md).
- **libsensors is optional.** The Arch packages don't install `lm_sensors` anymore. Without it, fan2go
  finds the same fans and sensors, but `/etc/sensors3.conf` doesn't apply (e.g. its `ignore` statements). A `dbPath`
  that fan2go can't write stops it with exit code 78. See [Install](docs/getting-started/install.md).

### Added

- **An event stream for applications.** `GET /stream/` pushes the values of fans, sensors and curves as they change,
  with a history, and the Go package `pkg/api/v1` is its client. It is the stable interface for tools like
  fan2go-tui. See [Event stream](docs/reference/api.md#event-stream). ([#615], [#626])
- **Known hardware quirks.** fan2go knows how the drivers of the Corsair Commander Pro, Aquacomputer devices, NZXT
  controllers, it87 chips and the nct6683 report PWM values, and `config validate` shows hints for them. See
  [Known hardware quirks](docs/reference/hardware-quirks.md). ([#566], [#611], [#647])
- **Kick start.** A fan that doesn't start from standstill gets a short burst at the PWM value the fan analysis
  measured. See [Never stop and kick start](docs/configuration/fans.md#never-stop-and-kick-start). ([#578], [#609])
- **Fail-safe settings.** `onSensorFailure` chooses what happens to a fan whose sensor fails, `sensorStaleTimeout`
  when a sensor counts as failed, and `fanController.sensorWaitTimeout` how long fan2go waits for sensors that appear
  late at startup. See [Sensor failure](docs/configuration/fans.md#sensor-failure). ([#551], [#604], [#612])
- **Stall warnings.** A fan that doesn't spin in its configured range causes a warning and a desktop notification
  (`sanityCheck.fanStalled`). ([#569])
- **Smoothing without overshoot.** The `direct` control algorithm has `timeConstant`, `deadband`, `rampUp` and
  `rampDown`, and linear curves have a `hysteresis`. See [Smoothing](docs/configuration/fans.md#smoothing). ([#563])
- **Function sensors.** A sensor of type `function` combines other sensors into one value, e.g. the hottest of several
  disks, so that one curve can follow all of them. See [Function](docs/configuration/sensors.md#function). ([#484])
- **`maxPwmRule: saturation`.** A fan that reaches its top speed well below PWM 255 can use its whole curve range for
  speed changes. ([#601])
- **Timeouts for commands.** cmd fans and sensors have a `timeout` per command, and `runAsRoot` and `cmdUser` choose
  the user they run as. ([#542], [#644])
- **Automatic control for cmd fans.** With the new commands `setMode` and `getMode`, fan2go switches the device of a cmd
  fan to manual control, and hands it back to its automatic control on exit or when a sensor fails. See
  [CMD](docs/configuration/fans.md#cmd). ([#665])
- **Failure states in metrics and the API.** `fan2go_sensor_stale`, `fan2go_curve_failing` and the controller states
  show what fails, and the API lists the warnings of fans, sensors and curves. See [Metrics](docs/reference/metrics.md).
  ([#558], [#576])
- **deb and rpm packages, and signed downloads.** Every release has `.deb` and `.rpm` packages and a build
  provenance attestation for each file. See [Verify a download](docs/getting-started/install.md#verify-a-download).
  ([#568])
- **A documentation site** with a version per release: https://markusressel.github.io/fan2go/ ([#632])

### Changed

- **Fans are handed back after a crash.** After fan2go was killed or crashed, the next start hands each fan back to
  the state it had before, also if that start fails or the fan was removed from the config. See
  [Handback](docs/development/fan-controller-handback.md). ([#559], [#592], [#595], [#598])
- **Changes by other programs** are restored at once, and warned about only when they repeat. ([#579], [#590], [#605])
- **The database stores its format version.** An older fan2go refuses a newer database instead of misreading it,
  so a downgrade after 1.0.0 may need a new fan analysis. After going back to 0.16, run `fan init` for NVIDIA fans: their
  saved data was converted. ([#607], [#619])
- **`fan init` is recommended for some fans.** fan2go keeps the analysis data of 0.16. For fans with
  [known hardware quirks](docs/reference/hardware-quirks.md#a-warning-recommends-fan-init), it logs a recommendation to
  run `fan init` on every start until you do. For every fan, only a new analysis measures the PWM value for the kick
  start. ([#587], [#609])
- **A `pid` curve that several fans share** is evaluated once per cycle instead of once per fan, so it reacts as tuned.
  ([#553])
- **`runFanInitializationInParallel: false`** analyzes one fan at a time, as documented, and `fan init` hands the
  fan back when it is done. ([#549])
- **Late hwmon devices are used.** Sensors and fans whose driver loads after fan2go started are picked up without a
  restart. ([#612])
- **Packaging.** The systemd unit starts after `lm_sensors.service` and the NVIDIA services, allows more tasks, and
  deb and rpm upgrades check the config before they restart fan2go. ([#568], [#597])
- **Less CPU for hwmon and disk sensors.** fan2go remembers their sysfs files. ([#613], [#614])

### Fixed

- **Crashes from invalid values.** Polling rates of 0 and NaN values from sensors or curves no longer crash fan2go
  or drive fans to an undefined speed. ([#540], [#588])
- **`pwmMap` applied twice** during the fan analysis. ([#541])
- **`fan2go sensor` with hwmon sensors** found the wrong input. ([#545])
- **Fans not restored** after a panic, repeated signals or a hanging command. ([#548])
- **A broken config reload** released the fans before it checked the new config, and missed editors that save
  atomically. ([#560], [#634])
- **Speed jumps after a pause** of the control loop. ([#561])
- **Fans that don't react to PWM** now use their full range. ([#575])
- **it87 chips:** `pwm_enable` 0 at PWM 255 counts as manual mode, and names with a Gigabyte board id are
  recognized. ([#577], [#647])
- **A fan whose PWM is read-only** is no longer handed back. ([#648])
- **`onExit.mode: auto` on a fan without a control mode** (e.g. a file fan) left it at its last speed on exit. It now
  gets its original PWM value, or full speed, and `fan mode auto` prints an error for it. ([#665])
- **`fan init` panicked** after a successful run. ([#580])
- **Staircase curves** were missing from `curve list`, and their hysteresis was rounded to whole degrees. ([#599], [#625])
- **Config errors** name the config key instead of a Go field. ([#631])

[Unreleased]: https://github.com/markusressel/fan2go/compare/0.16.0...HEAD
[#484]: https://github.com/markusressel/fan2go/pull/484
[#540]: https://github.com/markusressel/fan2go/pull/540
[#541]: https://github.com/markusressel/fan2go/pull/541
[#542]: https://github.com/markusressel/fan2go/pull/542
[#545]: https://github.com/markusressel/fan2go/pull/545
[#548]: https://github.com/markusressel/fan2go/pull/548
[#549]: https://github.com/markusressel/fan2go/pull/549
[#551]: https://github.com/markusressel/fan2go/pull/551
[#552]: https://github.com/markusressel/fan2go/pull/552
[#553]: https://github.com/markusressel/fan2go/pull/553
[#558]: https://github.com/markusressel/fan2go/pull/558
[#559]: https://github.com/markusressel/fan2go/pull/559
[#560]: https://github.com/markusressel/fan2go/pull/560
[#561]: https://github.com/markusressel/fan2go/pull/561
[#563]: https://github.com/markusressel/fan2go/pull/563
[#564]: https://github.com/markusressel/fan2go/pull/564
[#566]: https://github.com/markusressel/fan2go/pull/566
[#568]: https://github.com/markusressel/fan2go/pull/568
[#569]: https://github.com/markusressel/fan2go/pull/569
[#575]: https://github.com/markusressel/fan2go/pull/575
[#576]: https://github.com/markusressel/fan2go/pull/576
[#577]: https://github.com/markusressel/fan2go/pull/577
[#578]: https://github.com/markusressel/fan2go/pull/578
[#579]: https://github.com/markusressel/fan2go/pull/579
[#580]: https://github.com/markusressel/fan2go/pull/580
[#587]: https://github.com/markusressel/fan2go/pull/587
[#588]: https://github.com/markusressel/fan2go/pull/588
[#590]: https://github.com/markusressel/fan2go/pull/590
[#592]: https://github.com/markusressel/fan2go/pull/592
[#595]: https://github.com/markusressel/fan2go/pull/595
[#597]: https://github.com/markusressel/fan2go/pull/597
[#598]: https://github.com/markusressel/fan2go/pull/598
[#599]: https://github.com/markusressel/fan2go/pull/599
[#601]: https://github.com/markusressel/fan2go/pull/601
[#604]: https://github.com/markusressel/fan2go/pull/604
[#605]: https://github.com/markusressel/fan2go/pull/605
[#607]: https://github.com/markusressel/fan2go/pull/607
[#609]: https://github.com/markusressel/fan2go/pull/609
[#611]: https://github.com/markusressel/fan2go/pull/611
[#612]: https://github.com/markusressel/fan2go/pull/612
[#613]: https://github.com/markusressel/fan2go/pull/613
[#614]: https://github.com/markusressel/fan2go/pull/614
[#615]: https://github.com/markusressel/fan2go/pull/615
[#619]: https://github.com/markusressel/fan2go/pull/619
[#625]: https://github.com/markusressel/fan2go/pull/625
[#626]: https://github.com/markusressel/fan2go/pull/626
[#631]: https://github.com/markusressel/fan2go/pull/631
[#632]: https://github.com/markusressel/fan2go/pull/632
[#634]: https://github.com/markusressel/fan2go/pull/634
[#644]: https://github.com/markusressel/fan2go/pull/644
[#647]: https://github.com/markusressel/fan2go/pull/647
[#648]: https://github.com/markusressel/fan2go/pull/648
[#665]: https://github.com/markusressel/fan2go/pull/665
[#666]: https://github.com/markusressel/fan2go/pull/666
