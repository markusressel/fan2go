# Configuration

fan2go reads its configuration from a YAML file, usually `/etc/fan2go/fan2go.yaml`: the systemd unit passes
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

The [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml) (installed by the `.deb` and `.rpm` packages as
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

## Durations

Every duration needs a unit, e.g. `500ms`, `10s`, `1m` or `1m30s` (Go duration syntax: `ns`, `us`, `ms`, `s`, `m`,
`h`). Only `0` works without one. This also applies to quoted numbers (`"10"`) and environment variables
(`FAN2GO_TEMPSENSORPOLLINGRATE=10`).

!!! note

    Up to fan2go 0.16, some keys accepted a plain number: `fanResponseDelay` read it as seconds, the others (e.g.
    `tempSensorPollingRate`, `rpmPollingRate`, `fanController.adjustmentTickRate`, `pwmSetDelay`) as milliseconds.
    fan2go 1.0.0 rejects plain numbers and says what to write instead, e.g. `tempSensorPollingRate: 200` gives
    `plain number 200 has no unit: write 200ms (before fan2go 1.0.0, a plain number meant milliseconds)`.

## Global options

All global options are optional. These are their defaults; the [glossary](../development/daemon.md#glossary) explains the
values fan2go reports, and [the daemon design](../development/daemon.md#configuration) has a table of all keys with their limits:

```yaml
# The database with the results of the fan analysis and the original states of the fans.
# Changing it needs a restart, and a new database makes fan2go analyze all fans again.
dbPath: /var/lib/fan2go/fan2go.db
# Analyze all new fans at the same time (true), or one after the other (false), see "Initialization" in "How it works".
runFanInitializationInParallel: true
# Fan analysis: the drift (in RPM) below which a fan counts as settled at a PWM value.
maxRpmDiffForSettledFan: 20
# Fan analysis: the time to wait for a fan to respond to a change (a duration with a unit, e.g. 2s or 500ms).
fanResponseDelay: 2s
# How often the sensors are read, and the smoothing of their values (see "Monitoring" in "How it works").
tempSensorPollingRate: 200ms
tempRollingWindowSize: 10
# The age of the last successful reading after which a sensor value is stale (see "Sensor failures" in "How it works").
# Default: 10 x tempSensorPollingRate, but at least 10s. A unit is required.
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
  # The length of a control cycle (see "Cycle").
  adjustmentTickRate: 200ms
  # Minimum wait after a PWM write before it is read back (fan analysis).
  pwmSetDelay: 5ms
  # The longest wait for valid sensor data before a fan controller takes control (see "Sensor failures" in "How it works").
  sensorWaitTimeout: 60s
```

`statistics`, `api` and `profiling` are described in [Statistics](../reference/metrics.md) and [API](../reference/api.md); `profiling` (`enabled`,
`host`, `port`, default `false`, `127.0.0.1`, `6060`) serves Go's pprof endpoints. For the units of durations, see
[Durations](#durations).

## Example

An example configuration file including more detailed documentation can be found in [fan2go.yaml](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml).

## Verify your configuration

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
code 78 (see [Exit codes](../reference/cli.md#exit-codes)).

For hwmon fans of a device with [known hardware quirks](../how-it-works.md#known-hardware-quirks), `config validate` also prints tips
and warnings about settings that don't work well with that device (e.g. a `deadband` that is finer than the 8 fan
levels of a ThinkPad). They don't change the result of the validation.
