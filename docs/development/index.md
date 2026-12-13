# Design documentation

These documents describe how fan2go's core systems work and why they work that way: the decisions behind them,
the alternatives that were rejected, who benefits, and the known limitations. They are written for contributors
and for advanced users who want to understand fan2go's behaviour. For installation and configuration, see
[Getting started](../getting-started/install.md) and [Configuration](../configuration/index.md).

The documents describe the current state of the `master` branch. When you change one of these systems, update the
matching document in the same pull request.

## Start here by symptom

- **fan2go exits with code 78, or with code 1 and restarts every 10 s**: [Startup sequence](daemon.md#startup-sequence).
- **The fans are released for a few seconds during a reload, or a reload doesn't take effect**:
  [Config reload](daemon.md#config-reload).
- **A fan stayed in manual mode after fan2go was killed, or a hand-back warning repeats on every start**:
  [Hand back the fans of an earlier run](daemon.md#hand-back-the-fans-of-an-earlier-run).
- **The fan analysis stopped a fan or a pump, or takes long**: [Fan analysis](fan-analysis.md).
- **`maxPwm` is 255, or lower than expected**: [`maxPwm`](max-pwm.md).
- **`fan init` or the daemon refuses to run next to another fan2go process, or the database is "newer"**:
  [Persistence](persistence.md).
- **A sensor went stale, and its fans went to their fail-safe speed or back to the BIOS**: [Sensors](sensors.md) and
  [Fan controller](fan-controller.md).
- **A device that appears late during boot isn't controlled**:
  [Wait for missing hwmon devices](daemon.md#wait-for-missing-hwmon-devices).

## Data flow

```
sensors ──> sensor monitors ──> curve evaluator ──> fan controllers ──> fans
            (poll, smooth,      (every curve once   (control algorithm,
             detect stale)       per cycle)          pwmMap, safety checks)
                                                         │        ^
                                    writes: fan analysis │        │ reads: pwmMap, RPM curve,
                                    results, original    │        │ readback delay, breakaway,
                                    fan states           v        │ saturation rule
                                                    persistence (bbolt database)

registry (fans, sensors, curves, fan controllers) ──> REST API, push API, metrics
```

The daemon creates all of these objects at startup, replaces them on a reload, and hands the fans back when it stops
or after a crash. The hwmon watcher resolves sensors whose device appears late, and reloads for fans whose device
appears late.

Each part has its document: the daemon, the hwmon watcher and reload in [Daemon](daemon.md), sensors and their
monitors in [Sensors](sensors.md), the curve evaluator in [Curves](curves.md), fan controllers in
[Fan controller](fan-controller.md) and [Control algorithms](control-algorithms.md), the fan analysis in
[Fan analysis](fan-analysis.md) and [`maxPwm`](max-pwm.md), the database in [Persistence](persistence.md), and the
registry's consumers in [Interfaces](interfaces.md).

## Design documents

| Document | Covers |
|---|---|
| [Daemon](daemon.md) | Startup and its exit codes, the hand back of fans after a crash, reload, the missing hwmon watcher, shutdown and signals, failure policy, panics, the systemd unit, all global config keys |
| [Interfaces](interfaces.md) | The Prometheus exporter, the REST API, the push API and its history, desktop notifications, the glossary of reported values |
| [Contributor rules](conventions.md) | Concurrency and locking, time injection, build variants, versioning and upgrade notes |
| [Sensors](sensors.md) | Sensor types, how hwmon/NVIDIA/disk sensors are found, polling, moving averages, stale detection, `cmd` sensors |
| [Curves](curves.md) | Curve types (`linear`, `staircase`, `pid`, `function`), value range, the central curve evaluator, failure propagation |
| [Control algorithms](control-algorithms.md) | `direct` (time-based smoothing, the default) and `pid`, their defaults and tick-rate dependence, seeding at the curve value, recovery after a curve failure or a gap |
| [Fan controller](fan-controller.md) | The per-fan runtime loop, PWM limits and `pwmMap`, sensor, curve and write failures, controller state |
| [Taking and handing back control](fan-controller-handback.md) | Control modes, the original state and its restore on exit, `onExit.speed`, the saved original state, panics and signals |
| [Third-party changes](fan-controller-third-party.md) | The readback window, confirming third-party changes, sanity checks that switch themselves off |
| [Stall detection and kick start](fan-controller-stalls.md) | The RPM average, `neverStop` stall detection, the stall check, kick start from standstill |
| [Fan analysis](fan-analysis.md) | When the analysis runs, the RPM curve measurement, `pwmMap` and `setPwmToGetPwmMap` detection, readback delay, breakaway PWM value, `neverStop` sweeps, serialized analysis |
| [`maxPwm`](max-pwm.md) | The full range default, `maxPwmRule: saturation`, the saved saturation rule, the outlier filter and the verification of the curve top |
| [Persistence](persistence.md) | The bbolt database and its buckets, the process lock, the format version, `fan2go fan init` and `fan reset` |
| [Known hardware quirks](../reference/hardware-quirks.md) | The built-in registry of device-specific driver behaviour, identification, precedence, `config validate` advice, how to add an entry |
