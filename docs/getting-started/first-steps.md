# First steps

This page takes you from an installed fan2go to a fan that follows a temperature. It needs a few minutes, and
the first start needs a few more for each fan.

## Find your fans and sensors

`fan2go detect` lists the fans and temperature sensors the kernel knows about:

```shell
$ sudo fan2go detect
=========== hwmon: ============

> Platform: nct6798-isa-0290
  Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode  Quirks
           1      1            1            hwmon4/fan1  0     153  Auto  -
           2      2            2            hwmon4/fan2  1223  104  Auto  -
  Sensors  Channel  Label                 Value
           1        SYSTIN (temp1_input)  41000

> Platform: coretemp-isa-0000
  Sensors  Channel  Label                       Value
           1        Package id 0 (temp1_input)  52000
```

Each `Platform` is a chip that has fans or sensors: `nct6798-isa-0290` is the chip on the mainboard that drives the
fan headers, `coretemp-isa-0000` the temperature sensors of an Intel CPU. On an AMD CPU, that chip is `k10temp`, and
the sensor to use is `Tctl`. In the tables:

- `RPM Channel` is the number of the fan's speed sensor, `RPM` its current speed.
- `PWM` is the speed setting of the fan, from 0 (stopped) to 255 (full speed). 153 is 60%. `N/A` means that fan2go
  can't set the speed of this fan.
- `Mode` says who sets the speed. `Auto` is the BIOS, `Manual` a program such as fan2go. `Disabled` usually means full
  speed. `Unknown` is a mode fan2go doesn't know, and `N/A` means the mode can't be read.
- The `Value` of a sensor is in thousandths of a degree: 41000 is 41 °C.

A fan with 0 RPM at a PWM value above 0, like `fan1` here, usually means that no fan is connected to that header (if a
fan spins there, see [Broken RPM signal](../configuration/fans.md#broken-rpm-signal)).

The labels don't say which header a fan is on. Your mainboard manual names the headers (`CPU_FAN`, `SYS_FAN1`, ...),
and their order usually matches the channels. To check, run `sudo watch -n 1 fan2go detect --no-color` and put load on the CPU: the
RPM of the CPU fan rises first.

Write down three things: the platform of the chip your fan is on (`nct6798`), the `RPM Channel` of the fan, and the
platform and `Channel` of the sensor it should follow. `platform` only needs a part of the name that `fan2go detect`
shows, and upper and lower case don't matter: `nct6798` matches `nct6798-isa-0290`.

A fan that is missing here usually needs a kernel module: set up lm-sensors as described in
[Installing fan2go](install.md).

A row whose `RPM Channel` is `N/A` is a PWM output without a speed sensor. If another row of the same platform has the
same `PWM Channel`, both are the same fan: use the row with the `RPM Channel`, and don't add the fan twice. Otherwise, the
fan has no speed sensor: in the next step, use the number in its `Index` column as `index` instead of `rpmChannel` (see
[Fans](../configuration/fans.md#hwmon)).

## Write a configuration

Create the configuration file:

```shell
sudo mkdir -p /etc/fan2go
sudoedit /etc/fan2go/fan2go.yaml
```

Put one fan, one sensor and one curve that connects them into it:

```yaml
fans:
  - id: cpu                 # a name of your choice
    hwmon:
      platform: nct6798     # the chip of the fan
      rpmChannel: 1         # its RPM Channel
    neverStop: true         # at curve value 0, run at the lowest speed instead of stopping
    curve: cpu_curve        # the curve that sets its speed

sensors:
  - id: cpu_package
    hwmon:
      platform: coretemp
      channel: 1

curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      min: 40               # at 40 °C and below, the curve value is 0
      max: 80               # at 80 °C and above, the fan runs at full speed
```

`cpu`, `cpu_package` and `cpu_curve` are IDs you choose: the fan names its curve, and the curve names its sensor.
Between `min` and `max`, the speed rises with the temperature. At `min` and below, the curve value is 0: with
`neverStop: true` the fan runs at the lowest speed at which it still spins, without it the fan stops. Leave
`neverStop` out only for a fan that may stop, e.g. a case fan.

[Fans](../configuration/fans.md), [Sensors](../configuration/sensors.md) and [Curves](../configuration/curves.md)
describe every option. The [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml)
has more of them, with comments.

## Check it

```shell
$ sudo fan2go config validate
 INFO  Using configuration file at: /etc/fan2go/fan2go.yaml
 SUCCESS  Config looks good! :)
```

An error names the key that is wrong, and the command exits with code 78. Warnings, e.g. about a curve that no fan
uses, don't make it fail.

`config validate` checks the file, not your hardware: a platform or channel that doesn't exist on this machine
passes. When fan2go starts, it logs a warning for such a fan or sensor and waits for its device to appear. Compare
the platform and channels with the output of `fan2go detect`.

## Start fan2go

!!! warning "The first start stops your fans"

    The first time fan2go sees a fan with an RPM sensor, it measures how the fan responds to its PWM values. That
    takes about 1.5 to 5 minutes per fan, longer for large or slow fans, and stops the fan several times, also with
    `neverStop: true`. All fans are measured at the same time. Run it while the system is idle, and don't stop it in
    between: an interrupted measurement starts again on the next start.
    [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop) shows how to avoid the stop for a pump.

Run fan2go in the foreground first, so you see its log:

```shell
sudo fan2go
```

The log shows the progress of each fan. The measurement starts with the warning `Fan 'cpu' has not yet been analyzed,
starting initialization sequence...` and logs a line when each phase finishes, e.g. `Fan cpu: Boundary discovery (start)
finished in 12.345s`. A warning that a fan did not settle is normal. The measurement is done at
`Fan cpu: RPM curve analysis finished in ...`. From then on, the fan follows the curve.

Stop fan2go with Ctrl+C: it hands the fan back to the state it found it in, usually the automatic control of the BIOS
(`controlMode.onExit` in [On exit](../configuration/fans.md#on-exit) changes that). The results of
the measurement are saved, so the next start doesn't measure the fan again.

## Run it as a service

The Arch Linux, `.deb` and `.rpm` packages come with a systemd unit. With the binary or a build of your own, install
the unit first, as described in [Install the systemd unit](install.md#install-the-systemd-unit). Enable it, and fan2go
starts at boot:

```shell
sudo systemctl enable --now fan2go
journalctl -u fan2go -f
```

fan2go applies changes to the config file without a restart. [Running fan2go](../guides/service.md) explains the
reload, the restrictions of the unit and how to lift them.
