# fan2go metrics

fan2go has a built-in Prometheus exporter.

## Setup

Turn the exporter on in the `statistics` section of the config:

```yaml
statistics:
  # Whether to enable the prometheus exporter or not (default: false)
  enabled: true
  # The host to listen for connections (default: 127.0.0.1, i.e. only local scrapes),
  # use 0.0.0.0 to allow remote scrapes
  host: 127.0.0.1
  # The port to expose the exporter on
  port: 9000
```

fan2go [reloads its config](../guides/service.md#reloading-the-configuration) when the file changes, so no restart
is needed. Then the metrics are at [http://localhost:9000/metrics](http://localhost:9000/metrics):

```shell
$ curl -s localhost:9000/metrics | grep fan2go_fan
# HELP fan2go_fan_pwm PWM value the fan reported when it was read last (raw value, after the pwmMap), not exported if the fan can't report it
# TYPE fan2go_fan_pwm gauge
fan2go_fan_pwm{id="cpu"} 128
# HELP fan2go_fan_rpm RPM value the fan reported when it was read last, not exported if the fan has no RPM sensor
# TYPE fan2go_fan_rpm gauge
fan2go_fan_rpm{id="cpu"} 1200
# HELP fan2go_fan_rpm_moving_avg Moving average of the RPM value of the fan (rpmRollingWindowSize), which fan2go uses, not exported if the fan has no RPM sensor
# TYPE fan2go_fan_rpm_moving_avg gauge
fan2go_fan_rpm_moving_avg{id="cpu"} 1195.5
# HELP fan2go_fan_target_pwm PWM value fan2go last chose for the fan (target value, before the pwmMap, like minPwm and maxPwm), not exported while fan2go doesn't control the fan
# TYPE fan2go_fan_target_pwm gauge
fan2go_fan_target_pwm{id="cpu"} 128
```

The values are examples. Add fan2go to the `scrape_configs` of Prometheus:

```yaml
scrape_configs:
  - job_name: fan2go
    static_configs:
      - targets: ["localhost:9000"]
```

!!! note

    Before fan2go 1.0.0, the exporter listened on all interfaces by default. If a Prometheus server on another machine
    scrapes fan2go, set `host: 0.0.0.0` (or the address of a specific interface). The exporter has no
    authentication: everyone who can reach the port can read the metrics.
    When fan2go runs with the provided systemd unit, remote scrapes also need a drop-in that allows them, see
    [Running fan2go](../guides/service.md#systemd).

A scrape doesn't read any sensor or fan: the metrics are values fan2go keeps anyway. Each metric means the same as the
matching API field (see the [glossary](../development/interfaces.md#glossary)).

- The metrics of sensors, curves, fans and fan controllers have the label `id` (of the sensor, curve or fan).
- The exporter uses the default registry of the Prometheus Go client, so it also exports the metrics of the Go
  runtime (`go_*`), of the process (`process_*`) and of the exporter itself (`promhttp_*`).

## Sensors

| Metric | Type | Meaning |
|---|---|---|
| `fan2go_sensor_value` | gauge | Moving average of the readings (`tempRollingWindowSize`), the value curves use. Millidegrees Celsius (`46000` is 46 °C), also for `file` and `cmd` sensors. Missing until the first good reading. |
| `fan2go_sensor_stale` | gauge | 1 while the value is stale (never read, or the last good reading is older than `sensorStaleTimeout`), so curves using it fail. 0 otherwise. |
| `fan2go_sensor_last_reading_timestamp_seconds` | gauge | Unix time of the last good reading. Missing until the first one. |
| `fan2go_sensor_read_failures_total` | counter | Failed readings since fan2go started or reloaded its config. |

## Fans

| Metric | Type | Meaning |
|---|---|---|
| `fan2go_fan_pwm` | gauge | PWM value (0-255) the fan reported at the last read: the raw value, after the `pwmMap`, like `pwm` in the API. Missing if the fan can't report it (e.g. nvidia fans, cmd fans without `getPwm`). |
| `fan2go_fan_target_pwm` | gauge | PWM value (0-255) fan2go last chose: the target, before the `pwmMap`, in the same range as `minPwm` and `maxPwm`, like `targetPwm` in the API. Missing while fan2go doesn't control the fan (e.g. during the analysis, or after handing it back). |
| `fan2go_fan_rpm` | gauge | RPM at the last read, like `rpm` in the API. Missing without an RPM sensor. |
| `fan2go_fan_rpm_moving_avg` | gauge | Moving average of the RPM (`rpmRollingWindowSize`), which fan2go bases its decisions on, like `rpmMovingAvg` in the API. Missing without an RPM sensor. |

## Curves

| Metric | Type | Meaning |
|---|---|---|
| `fan2go_curve_value` | gauge | Curve value, 0-255 (`255` is 100 %, before scaling to a fan's `minPwm`..`maxPwm`). Missing while the curve can't be evaluated (e.g. a stale sensor), since fans don't follow it then. |
| `fan2go_curve_failing` | gauge | 1 while the curve can't be evaluated (fans using it apply `onSensorFailure`), 0 otherwise. Missing before the first evaluation. |

## Fan controllers

The counters count since fan2go started or reloaded its config.

| Metric | Type | Meaning |
|---|---|---|
| `fan2go_controller_state{id, state}` | gauge | 1 for the controller's current state, 0 for the others. States: `initializing`, `waitingForSensors` (waiting for the curve before taking control, see [Sensor failures](../how-it-works.md#sensor-failures)), `running`, `sensorFailureMax` (curve fails, fan at max PWM), `sensorFailureRestored` (curve fails, fan handed back), `stoppedPwmWriteFailed`, `stoppedStalled` (a `neverStop` fan didn't spin even at max PWM), `stoppedError`, `stopped`. |
| `fan2go_controller_stalls_total` | counter | Times the fan stopped although fan2go set a PWM value at which it should spin, with or without `neverStop`. One stall counts once until the fan spins again, however often fan2go raises the `minPwm` of a `neverStop` fan meanwhile (see [Stalled fans](../how-it-works.md#stalled-fans)). |
| `fan2go_controller_kick_starts_total` | counter | Kicks to start the fan from standstill (see [Kick start](../how-it-works.md#kick-start-from-standstill)). |
| `fan2go_controller_failed_kick_starts_total` | counter | Kicks that didn't start the fan. |
| `fan2go_controller_kick_start_pwm` | gauge | PWM value (0-255) of the last kick, 0 if none since fan2go started or reloaded. A target value before the `pwmMap`, like `minPwm`, `startPwm` and `kickStart.pwm`. |
| `fan2go_controller_unexpected_pwm_values_total` | counter | PWM changes by another program that fan2go confirmed, by a second read or by 3 restores within 60 seconds (see the [FAQ](../guides/faq.md#warning-pwm-of-fan-was-changed-by-third-party)). |
| `fan2go_controller_pwm_read_glitches_total` | counter | Unexpected PWM values that a second read didn't confirm, without a write of fan2go in between. fan2go sets its value again at once, so most glitches are counted in `fan2go_controller_pwm_restores_total` instead. |
| `fan2go_controller_control_mode_read_glitches_total` | counter | Unexpected control modes that a second read didn't confirm. |
| `fan2go_controller_pwm_restores_total` | counter | Times the fan reported a different PWM value than fan2go set, and fan2go wrote its value again right away, before a second read could confirm a change by another program. Repeated restores shortly after one write count once. |
| `fan2go_controller_min_pwm_increases_total` | counter | Times fan2go raised the `minPwm` of a stalled `neverStop` fan. |
| `fan2go_controller_min_pwm_offset` | gauge | The current total of those raises, in target PWM steps added to `minPwm`. |

## Event stream

These metrics have no `id` label. The counters count since fan2go started, also across config reloads.

| Metric | Type | Meaning |
|---|---|---|
| `fan2go_stream_clients` | gauge | Connected clients of the [event stream](api.md#event-stream). |
| `fan2go_stream_events_total{type}` | counter | Events sent, by `type`: `snapshot`, `values`, `fan`, `warnings`, `history`. |
| `fan2go_stream_values_dropped_total` | counter | `values` events that slow clients skipped. |
| `fan2go_stream_disconnects_total{reason}` | counter | Why streams ended: `client`, `writeTimeout` or `closed`. |
| `fan2go_stream_rejected_total` | counter | Streams refused because `api.maxStreamClients` clients were connected. |
| `fan2go_stream_encode_errors_total` | counter | Stream data that couldn't be encoded. Should stay 0; see the log otherwise. |

## Conventions

Names are snake_case, and the `_total` metrics are counters. Label values (states, reasons) are camelCase, like the
values in the config and the API.

## Alerts

This rule fires when fan2go hasn't controlled a fan for 2 minutes because its curve fails or its controller stopped:

```yaml
groups:
  - name: fan2go
    rules:
      - alert: Fan2goFanNotControlled
        expr: fan2go_controller_state{state=~"stopped.+|sensorFailure.+"} == 1
        for: 2m
        labels:
          severity: critical
        annotations:
          summary: "fan2go doesn't control fan {{ $labels.id }} ({{ $labels.state }})"
```

The rule doesn't fire while fan2go is down or the exporter can't be scraped. Alert on that with Prometheus' own
`up` metric:

```promql
up{job="fan2go"} == 0
```

Other useful expressions:

```promql
fan2go_sensor_stale == 1
increase(fan2go_controller_stalls_total[15m]) > 0
```

## Changes in 1.0.0

fan2go 1.0.0 renamed some metrics of 0.16:

| 0.16 | 1.0 |
|---|---|
| `fan2go_controller_unexpected_pwm_value_count` | `fan2go_controller_unexpected_pwm_values_total` |
| `fan2go_controller_increased_minPwm_count` | `fan2go_controller_min_pwm_increases_total` |
| `fan2go_controller_minPwm_offset` | `fan2go_controller_min_pwm_offset` |

Some metrics kept their names, but changed:

- `fan2go_sensor_value` was a reading of its own at each scrape; now it is the moving average, the value curves use.
- `fan2go_fan_pwm` and `fan2go_fan_rpm` are the values fan2go read last: a scrape doesn't read the hardware anymore.
  NVIDIA fans have no `fan2go_fan_pwm` anymore (it was their speed in percent): use `fan2go_fan_target_pwm`.
- A value that isn't available is missing instead of `0`, e.g. the RPM of a fan that can't be read.
- `fan2go_controller_unexpected_pwm_values_total` counts only confirmed changes by another program.
