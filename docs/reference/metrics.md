# fan2go metrics

fan2go has a built-in Prometheus exporter. It is configured in the `statistics` section:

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

The metrics are at [http://localhost:9000/metrics](http://localhost:9000/metrics) while the daemon runs. This page lists the
metrics, their units, the 0.16 names they replace and example alerts.

!!! note

    Before fan2go 1.0.0, the exporter listened on all interfaces by default. If a Prometheus server on another machine
    scrapes fan2go, set `host: 0.0.0.0` (or the address of a specific interface).
    When fan2go runs with the provided systemd unit, remote scrapes also need a drop-in that allows them, see
    [As a Service](../guides/service.md#systemd).

A scrape doesn't read any sensor or fan: the metrics are values fan2go keeps anyway. Each metric has the same name and
meaning as the matching API field (see the [glossary](../development/daemon.md#glossary)). All metrics except `fan2go_stream_*` have
the label `id` (of the sensor, curve or fan).

## Sensors

| Metric | Meaning |
|---|---|
| `fan2go_sensor_value` | Moving average of the readings (`tempRollingWindowSize`), the value curves use. Millidegrees Celsius (`46000` is 46 °C), also for `file` and `cmd` sensors. Missing until the first good reading. |
| `fan2go_sensor_stale` | 1 while the value is stale (never read, or the last good reading is older than `sensorStaleTimeout`), so curves using it fail. 0 otherwise. |
| `fan2go_sensor_last_reading_timestamp_seconds` | Unix time of the last good reading. Missing until the first one. |
| `fan2go_sensor_read_failures_total` | Failed readings since fan2go started or reloaded its config. |

## Fans

| Metric | Meaning |
|---|---|
| `fan2go_fan_pwm` | PWM value (0-255) the fan reported at the last read: the raw value, after the `pwmMap`, like `pwm` in the API. Missing if the fan can't report it (e.g. nvidia fans, cmd fans without `getPwm`). |
| `fan2go_fan_target_pwm` | PWM value (0-255) fan2go last chose: the target, before the `pwmMap`, in the same range as `minPwm` and `maxPwm`, like `targetPwm` in the API. Missing while fan2go doesn't control the fan (e.g. during the analysis, or after handing it back). |
| `fan2go_fan_rpm` | RPM at the last read, like `rpm` in the API. Missing without an RPM sensor. |
| `fan2go_fan_rpm_moving_avg` | Moving average of the RPM (`rpmRollingWindowSize`), which fan2go bases its decisions on, like `rpmMovingAvg` in the API. Missing without an RPM sensor. |

## Curves

| Metric | Meaning |
|---|---|
| `fan2go_curve_value` | Curve value, 0-255 (`255` is 100 %, before scaling to a fan's `minPwm`..`maxPwm`). Missing while the curve can't be evaluated (e.g. a stale sensor), since fans don't follow it then. |
| `fan2go_curve_failing` | 1 while the curve can't be evaluated (fans using it apply `onSensorFailure`), 0 otherwise. Missing before the first evaluation. |

## Fan controllers

| Metric | Meaning |
|---|---|
| `fan2go_controller_state{id, state}` | 1 for the controller's current state, 0 for the others. States: `initializing`, `waitingForSensors` (waiting for the curve before taking control, see [Sensor failures](../how-it-works.md#sensor-failures)), `running`, `sensorFailureMax` (curve fails, fan at max PWM), `sensorFailureRestored` (curve fails, fan handed back), `stoppedPwmWriteFailed`, `stoppedStalled` (a `neverStop` fan didn't spin even at max PWM), `stoppedError`, `stopped`. |
| `fan2go_controller_stalls_total` | Times the fan stopped although fan2go set a PWM value at which it should spin, with or without `neverStop`. One stall counts once until the fan spins again, however often fan2go raises the `minPwm` of a `neverStop` fan meanwhile (see [Stalled fans](../how-it-works.md#stalled-fans)). |
| `fan2go_controller_kick_starts_total` | Kicks to start the fan from standstill (see [Kick start](../how-it-works.md#kick-start-from-standstill)). |
| `fan2go_controller_failed_kick_starts_total` | Kicks that didn't start the fan. |
| `fan2go_controller_kick_start_pwm` | PWM value (0-255) of the last kick, 0 if none since fan2go started or reloaded. A target value before the `pwmMap`, like `minPwm`, `startPwm` and `kickStart.pwm`. |
| `fan2go_controller_unexpected_pwm_values_total` | PWM changes by another program that fan2go confirmed, by a second read or by 3 restores within 60 seconds (see the [FAQ](../guides/faq.md#warning-pwm-of-fan-was-changed-by-third-party)). |
| `fan2go_controller_pwm_read_glitches_total` | Unexpected PWM values that a second read didn't confirm. |
| `fan2go_controller_control_mode_read_glitches_total` | Unexpected control modes that a second read didn't confirm. |
| `fan2go_controller_pwm_restores_total` | Times the fan reported a different PWM value than fan2go set, and fan2go wrote its value again right away, before a second read could confirm a change by another program. Repeated restores shortly after one write count once. |
| `fan2go_controller_min_pwm_increases_total` | Times fan2go raised the `minPwm` of a stalled `neverStop` fan. |
| `fan2go_controller_min_pwm_offset` | The current total of those raises, in target PWM steps added to `minPwm`. |

## Event stream

These count since fan2go started and have no `id` label.

| Metric | Meaning |
|---|---|
| `fan2go_stream_clients` | Connected clients of the [event stream](api.md#event-stream). |
| `fan2go_stream_events_total{type}` | Events sent. |
| `fan2go_stream_values_dropped_total` | `values` events that slow clients skipped. |
| `fan2go_stream_disconnects_total{reason}` | Why streams ended: `client`, `writeTimeout` or `closed`. |
| `fan2go_stream_rejected_total` | Streams refused because `api.maxStreamClients` clients were connected. |
| `fan2go_stream_encode_errors_total` | Stream data that couldn't be encoded. Should stay 0; see the log otherwise. |

## Conventions

The 0/1 metrics (`fan2go_sensor_stale`, `fan2go_curve_failing`, `fan2go_controller_state`) are gauges, the `_total`
metrics are counters. Names are snake_case. Label values (states, reasons) are camelCase, like the values in the
config and the API.

## Alerts

Some useful alert expressions:

```
fan2go_sensor_stale == 1
fan2go_controller_state{state=~"stopped.+|sensorFailure.+"} == 1
increase(fan2go_controller_stalls_total[15m]) > 0
```

## Changes in 1.0.0

fan2go 1.0.0 renamed some metrics of 0.16:

| 0.16 | 1.0 |
|---|---|
| `fan2go_controller_unexpected_pwm_value_count` | `fan2go_controller_unexpected_pwm_values_total` |
| `fan2go_controller_increased_minPwm_count` | `fan2go_controller_min_pwm_increases_total` |
| `fan2go_controller_minPwm_offset` | `fan2go_controller_min_pwm_offset` |

Two metrics kept their names but changed meaning:
- `fan2go_fan_pwm` was the raw value fan2go wrote; now it is the value read from the fan. Use
  `fan2go_fan_target_pwm` for what fan2go chose.
- `fan2go_fan_rpm` was the moving average; now it is the last reading. The average is `fan2go_fan_rpm_moving_avg`.

Controller states are camelCase now (`sensorFailureMax` instead of `sensor_failure_max`).
