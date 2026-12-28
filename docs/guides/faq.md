# FAQ

## Why are my SATA HDD drives not detected?

lm-sensors and `fan2go detect` only show SATA drives when the kernel module `drivetemp` is loaded. You don't need it
for a temperature: a [`disk` sensor](../configuration/sensors.md#disk) reads the temperature of a SATA drive through
S.M.A.R.T. without `drivetemp`.

To see the drive in `fan2go detect` (and use it as a `hwmon` sensor), load the module now and at every boot:

```shell
sudo modprobe drivetemp
echo drivetemp | sudo tee /etc/modules-load.d/drivetemp.conf
```

See also the [Arch Wiki](https://wiki.archlinux.org/title/Lm_sensors#S.M.A.R.T._drive_temperature).

## Why doesn't my fan appear in `fan2go detect`?

Most likely the kernel driver for the chip that controls the fan isn't loaded. Run `sudo sensors-detect` (from
lm-sensors): it suggests the modules for your hardware, e.g. `nct6775` or `it87` for the Super I/O chip of a
mainboard. Load them with `sudo modprobe <module>`, and add them to a file in `/etc/modules-load.d/` to load them at
every boot. Then run `fan2go detect` again.

If the module doesn't load, check `dmesg`. On some mainboards the driver refuses to load because the chip is
reserved by ACPI (a message about an ACPI resource conflict). Newer kernels support many ASUS boards through ACPI
WMI in the `nct6775` driver, without a workaround. Otherwise there are two workarounds, both at your own risk:

- The `it87` driver has the module parameter `ignore_resource_conflict=1`, which affects only this driver.
- The kernel parameter `acpi_enforce_resources=lax` ignores these conflicts for every driver.

With both, the driver and the firmware access the chip at the same time. That can give wrong readings, or a write
that lands in the wrong register. See [Device detection](../how-it-works.md#device-detection)
for how fan2go finds fans.

## `fan2go config validate` says the config is OK, but the fan isn't found

`config validate` checks the config file, not the hardware. It doesn't report a hwmon fan that it can't find. When
the daemon can't find a hwmon fan, it logs:

```
couldn't update fan config from hwmon for <id>: no hwmon fan matched fan config: ... Skipping until it appears.
```

Compare `platform`, `rpmChannel` and `pwmChannel` of the fan with the output of `fan2go detect`, see
[HwMon](../configuration/fans.md#hwmon). If the fan isn't in `fan2go detect` at all, see
[the entry above](#why-doesnt-my-fan-appear-in-fan2go-detect). fan2go keeps checking for the skipped fan and takes
control of it once its device appears (e.g. a driver that is loaded late during boot).

## ERROR: no valid fan configurations, exiting

fan2go found none of the configured fans, so it has nothing to control. The warnings before this line name each fan
and the reason it was skipped: a hwmon fan that wasn't found (see
[the entry above](#fan2go-config-validate-says-the-config-is-ok-but-the-fan-isnt-found)), or `unable to process fan
configuration of '<id>'`. This is not a config error (exit code 1, not 78), because the hardware may only be
missing for now: the systemd unit starts fan2go again after 10 seconds (see [Exit codes](../reference/cli.md#exit-codes)).

## WARNING: PWM of `<fan>` was changed by third party!

Another program or the BIOS changes the PWM value of the fan, and fights fan2go for it. Find the other controller and
stop it. If the driver causes the warning, see
[Devices without an entry](../reference/hardware-quirks.md#devices-without-an-entry).

fan2go writes its own value again whenever the fan reports another one. It only warns when the change is
confirmed: the PWM value is still wrong about 2 seconds later, it changed again after fan2go restored it, or fan2go had
to restore it 3 times within 60 seconds. A single wrong reading is restored without a warning. While the PWM value
keeps being changed, only the first change, every 25th change in a row and the recovery are logged. If a fan runs
slower or faster than expected now and then without a warning, check the `fan2go_controller_pwm_restores_total`
metric (see [Metrics](../reference/metrics.md)).

Common causes:

- **The BIOS** still controls the fan, e.g. because a fan mode in the BIOS setup (like "Smart Fan" or "Q-Fan")
  takes the fan back. Set the fan to a manual or full-speed mode in the BIOS, or turn off its fan control.
- **Other fan control software** runs at the same time, e.g. CoolerControl, `fancontrol` (lm-sensors), thinkfan or
  a vendor tool.
- **The driver** reports another value than the one that was written, e.g. on AMD GPUs (`amdgpu`,
  [#148](https://github.com/markusressel/fan2go/issues/148), [#196](https://github.com/markusressel/fan2go/issues/196)).
  See [Devices without an entry](../reference/hardware-quirks.md#devices-without-an-entry) for the config of these
  devices. fan2go handles some of them on its own, e.g. the Corsair Commander Pro, which rounds the PWM value to
  whole percent ([#64](https://github.com/markusressel/fan2go/issues/64), see
  [Known hardware quirks](../reference/hardware-quirks.md)).

To find the other program, look for running fan control services, e.g. with
`systemctl list-units --type=service | grep -i -E 'fan|cool'`, and stop and disable them. Then stop fan2go and watch
the PWM value of the fan with `watch -n1 sudo fan2go fan --id <id> speed`: if the value still changes, the BIOS or
the driver changes it.

If the warning isn't justified, turn the check off for this fan with `sanityCheck.pwmValueChangedByThirdParty`
(see [Sanity checks](../configuration/fans.md#sanity-checks)). fan2go still writes its value again when the
fan reports another one; it only stops warning. Every confirmed change is counted in the
`fan2go_controller_unexpected_pwm_values_total` metric, and every restore in `fan2go_controller_pwm_restores_total`. How the check confirms a change is described in
[Fan controller](../development/fan-controller-third-party.md#confirm-third-party-changes-before-reporting-them).

## Why does my fan stop at low temperatures?

The curve gives `0` there, and `0` means "fan off". A curve value is the speed a curve asks for at the current
temperature, from `0` (off) to `255` or `100%` (full speed). A `linear` curve gives `0` at and below its `min`
temperature. To keep the fan spinning, set `neverStop: true` on the fan: a curve value of `0` then runs it at
`minPwm`. See [Speed values](../configuration/curves.md#speed-values) and
[Fans that must never stop](../how-it-works.md#fans-that-must-never-stop).

## Why doesn't my fan get faster in the upper part of the curve?

Many fans reach their top speed well below PWM 255. By default, curve value `100%` (the highest value a curve can
give) is full speed (PWM 255), like in fan2go 0.16, so such a fan runs at the same speed in the upper part of the
curve. To use the whole curve range for speed changes, set `maxPwmRule: saturation` for the fan (and run
`fan2go fan --id <id> init` if fan2go asks for it), or set `maxPwm` to the PWM value at which the fan reaches its top
speed. `fan2go fan --id <id> curve` shows the saturation point that fan2go measured ("Measured Max PWM"; marked
"unverified" until an analysis with `maxPwmRule: saturation` has verified it).

## My components are overheating during initialization, what can I do about this?

Analyze the fans while the system is idle, one fan at a time.

The initialization phase measures the RPM curve of each fan with an RPM sensor (hwmon and nvidia fans). It takes a few
minutes per fan and stops the fan several times, which can lead to overheating of components that are under load.
Normally it runs only once per fan: the result is saved and used on every later start (see
[Initialization](../how-it-works.md#initialization)).

Configuring `minPwm`, `startPwm` or `maxPwm` does not skip it: fan2go analyzes a hwmon or nvidia fan without saved data
whether these options are set or not. To reduce the risk:

- Set `runFanInitializationInParallel: false`, so only one fan at a time is analyzed. The other fans stay as they
  are (e.g. under the control of the BIOS) until it is their turn.
- Run the first start, or `fan2go fan --id <id> init` for one fan at a time with the daemon stopped, while the system is
  idle, and watch the temperatures.
- For a fan that must keep spinning during the analysis, see [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop).
