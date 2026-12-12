# Configuration

fan2go reads its configuration from a YAML file, usually `/etc/fan2go/fan2go.yaml`. The file has three lists: fans,
sensors and curves. Each fan follows a curve, and each curve reads a sensor or combines other curves:

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798
      rpmChannel: 1
    curve: cpu_curve

curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      min: 40
      max: 80

sensors:
  - id: cpu_package
    hwmon:
      platform: coretemp
      channel: 1
```

`cpu` is a fan, `cpu_curve` a curve and `cpu_package` a sensor. Their pages describe every option:

- [Fans](fans.md): which fan to control, its speed range, and what fan2go does with it on errors and on exit.
- [Sensors](sensors.md): which temperature to read.
- [Curves](curves.md): how the speed follows the temperature.

The rest of this page is about the file itself and the global options.

## Where the file lives

The systemd unit passes the path `/etc/fan2go/fan2go.yaml` with `-c`. Without `-c`, fan2go uses the first
`fan2go.yaml` it finds in these directories, in this order:

1. the current directory (`./fan2go.yaml`)
2. the home directory of the user (`$HOME/fan2go.yaml`, e.g. `/root/fan2go.yaml` for root)
3. `/etc/fan2go/` (`/etc/fan2go/fan2go.yaml`, recommended)

So a `fan2go.yaml` in the current directory wins over `/etc/fan2go/fan2go.yaml` when you run a `fan2go` command
there. Other extensions viper can read (e.g. `fan2go.yml`, `fan2go.json`) are found too. Without a configuration
file, fan2go exits with an error that names the expected location.

```shell
sudo mkdir -p /etc/fan2go
sudo nano /etc/fan2go/fan2go.yaml
```

The [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml) has comments on each
option and is a good starting point. The `.deb` and `.rpm` packages install it as
`/usr/share/doc/fan2go/fan2go.yaml.example`, the AUR packages as `/usr/share/fan2go/fan2go.yaml`.

## Global options

All global options are optional. These are their defaults; the [glossary](../development/interfaces.md#glossary) explains
the values fan2go reports, and [the daemon design](../development/daemon.md#configuration) has a table of all keys with
their limits:

```yaml
# The database with the results of the fan analysis and the original states of the fans.
# Changing it needs a restart, and a new database makes fan2go analyze all fans again.
dbPath: /var/lib/fan2go/fan2go.db
# Analyze all new fans at the same time (true), or one after the other (false), see "Initialization" in "How it works".
runFanInitializationInParallel: true
# Fan analysis: the drift (in RPM) below which a fan counts as settled at a PWM value.
maxRpmDiffForSettledFan: 20
# Fan analysis: the time to wait for a fan to respond to a change.
fanResponseDelay: 2s
# How often the sensors are read, and the smoothing of their values (see "Monitoring" in "How it works").
tempSensorPollingRate: 200ms
tempRollingWindowSize: 10
# The age of the last successful reading after which a sensor value is stale (see "Sensor failures" in "How it works").
# Default: 10 x tempSensorPollingRate, but at least 10s.
# sensorStaleTimeout: 10s
# How often the RPM of the fans is read, and the smoothing of the RPM values (see "Monitoring" in "How it works").
rpmPollingRate: 1s
rpmRollingWindowSize: 10
# Fan analysis (see "Initialization" in "How it works").
analysis:
  # Step size (in distinct PWM values) of the coarse scans.
  coarseStep: 16
  # RPM samples per PWM value (their median is used), and the time between two samples.
  sampleCount: 3
  sampleDelay: 200ms
  # The longest wait for a fan to settle at a PWM value.
  settleTimeout: 30s
fanController:
  # The length of a control cycle (see "Cycle" in "How it works").
  adjustmentTickRate: 200ms
  # Minimum wait after a PWM write before it is read back (fan analysis).
  pwmSetDelay: 5ms
  # The longest wait for valid sensor data before a fan controller takes control, 0 turns the wait off
  # (see "Sensor failures" in "How it works").
  sensorWaitTimeout: 60s
# The user that the commands of cmd fans and sensors run as, unless they set runAsRoot: true (see "External commands").
# It must exist (the packages create it) and can't be root.
cmdUser: fan2go
```

`statistics` and `api` are described in [Metrics](../reference/metrics.md) and [API](../reference/api.md).
`profiling` (`enabled`, `host`, `port`, default `false`, `127.0.0.1`, `6060`) serves Go's pprof endpoints.

## Durations

Every duration needs a unit, e.g. `500ms`, `10s`, `1m` or `1m30s` (Go duration syntax: `ns`, `us`, `ms`, `s`, `m`,
`h`). Only `0` works without one. This also applies to quoted numbers (`"10"`) and environment variables
(`FAN2GO_TEMPSENSORPOLLINGRATE=10`).

!!! note "Upgrading from 0.16"

    Up to fan2go 0.16, some keys accepted a plain number: `fanResponseDelay` read it as seconds, the others (e.g.
    `tempSensorPollingRate`, `rpmPollingRate`, `fanController.adjustmentTickRate`, `pwmSetDelay`) as milliseconds.
    fan2go 1.0.0 rejects plain numbers and says what to write instead, e.g. `tempSensorPollingRate: 200` gives
    `plain number 200 has no unit: write 200ms (before fan2go 1.0.0, a plain number meant milliseconds)`.

    The top-level `controllerAdjustmentTickRate` was removed in 1.0.0. fan2go refuses to start with it and shows the
    `fanController.adjustmentTickRate` that replaces it.

## Changing the configuration

fan2go reloads the configuration when the file changes, or when it receives `SIGHUP`. You don't need to restart it,
except for `dbPath` and `profiling`: they only take effect after a restart. An invalid file doesn't stop a running
fan2go: it logs the error and keeps the configuration it has. See
[Reloading the configuration](../guides/service.md#reloading-the-configuration).

## Verify your configuration

To check your configuration before you run fan2go:

```shell
> sudo fan2go config validate
 INFO  Using configuration file at: /etc/fan2go/fan2go.yaml
 SUCCESS  Config looks good! :)
```

To check a specific file:

```shell
> fan2go -c "./my_config.yaml" config validate
 INFO  Using configuration file at: ./my_config.yaml
 WARNING  Unused curve configuration: m2_first_ssd_curve
Error: configuration validation failed: curve m2_ssd_curve: no curve definition with id 'm2_first_ssd_curve123' found
```

Warnings (e.g. about an unused curve or an unknown key) don't make the validation fail. An invalid config makes the
command exit with code 78 (see [Exit codes](../reference/cli.md#exit-codes)).

For hwmon fans of a device with [known hardware quirks](../how-it-works.md#known-hardware-quirks),
`config validate` also prints tips and warnings about settings that don't work well with that device (e.g. a
`deadband` that is finer than the 8 fan levels of a ThinkPad). They don't change the result of the validation.

## Advanced

### Environment variables

Environment variables override single-value configuration keys. The name is `FAN2GO_` plus the key path in upper
case, with `_` between the levels, e.g. `FAN2GO_DBPATH` for `dbPath` or `FAN2GO_API_PORT` for `api.port`. The
`fans`, `sensors` and `curves` lists can't be set this way. Variables without the `FAN2GO_` prefix are ignored
(up to 0.16 they were used: write `FAN2GO_DBPATH` instead of `DBPATH`). fan2go logs a warning at startup for a
variable named like a top-level key without the prefix, e.g. `DBPATH`.

### YAML anchors

fan2go warns about unknown configuration keys, except for top-level keys starting with `x-` or `.`. Use such a key
to hold YAML anchors that you reuse elsewhere in the file. A fragment of a config:

```yaml
x-templates:
  gpu-pwm-map: &gpu-pwm-map
    values:
      0: 0
      255: 255

fans:
  - id: gpu
    # ...
    setPwmToGetPwmMap: *gpu-pwm-map
```
