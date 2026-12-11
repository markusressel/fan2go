# First steps

This page takes you from an installed fan2go to a fan that follows a temperature. It needs a few minutes, and
the first start needs a few more for each fan.

## Find your fans and sensors

`fan2go detect` lists the fans and temperature sensors the kernel knows about:

```shell
$ sudo fan2go detect
=========== hwmon: ============

> Platform: nct6798-isa-0290
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon4/fan1  0     153  Manual  -
          2      2            2            hwmon4/fan2  1223  104  Manual  -
 Sensors  Channel  Label                  Value
          1        SYSTIN (temp1_input)   41000

> Platform: coretemp-isa-0000
 Sensors  Channel  Label                  Value
          1        Package id 0 (temp1_input)  52000
```

Write down three things: the platform of the chip your fan is on (`nct6798`), the `RPM Channel` of the fan, and the
platform and `Channel` of the sensor it should follow. A fan that is missing here usually needs a kernel module:
see [Installing fan2go](install.md) for lm-sensors.

## Write a configuration

Create `/etc/fan2go/fan2go.yaml` with one fan, one sensor and one curve that connects them:

```yaml
fans:
  - id: cpu                 # a name of your choice
    hwmon:
      platform: nct6798     # the chip of the fan
      rpmChannel: 1         # its RPM Channel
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
      min: 40               # at 40 °C and below, the fan runs at its lowest speed
      max: 80               # at 80 °C and above, at full speed
```

`cpu`, `cpu_package` and `cpu_curve` are IDs you choose: the fan names its curve, and the curve names its sensor.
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

## Start fan2go

!!! warning "The first start stops your fans"

    The first time fan2go sees a fan with an RPM sensor, it measures how the fan responds to its PWM values. That
    takes a few minutes per fan and stops the fan several times, also with `neverStop: true`. Run it while the
    system is idle. [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop) shows how to avoid
    the stop for a pump.

Run fan2go in the foreground first, so you see its log:

```shell
sudo fan2go
```

Once the analysis is done, the fan follows the curve. Stop fan2go with Ctrl+C: it hands the fan back to the state
it found it in, usually the automatic control of the BIOS (`controlMode.onExit` in
[Advanced options](../configuration/fans.md#advanced-options) changes that).
The results of the analysis are saved, so the next start doesn't measure the fan again.

## Run it as a service

The packages come with a systemd unit. Enable it, and fan2go starts at boot:

```shell
sudo systemctl enable --now fan2go
journalctl -u fan2go -f
```

fan2go applies changes to the config file without a restart. [Running fan2go](../guides/service.md) explains the
reload, the restrictions of the unit and how to lift them.
