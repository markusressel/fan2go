# fan2go design documentation

These documents describe how fan2go's core systems work and why they work that way: the decisions behind them,
the alternatives that were rejected, who benefits, and the known limitations. They are written for contributors
and for advanced users who want to understand fan2go's behaviour. For installation and configuration, see the
[main README](../README.md).

The documents describe the current state of the `master` branch. When you change one of these systems, update the
matching document in the same pull request.

## Data flow

```
sensors ──> sensor monitors ──> curve evaluator ──> fan controllers ──> fans
            (poll, smooth,      (every curve once   (control algorithm,
             detect stale)       per cycle)          pwmMap, safety checks)
```

## User guides

| Document | Covers |
|---|---|
| [Installing fan2go](install.md) | `.deb` and `.rpm` packages, binaries, verifying a download, building from source, community packages |
| [How fan2go works](how-it-works.md) | Detection, fan analysis, monitoring, kick start, sensor failures and control, for users |
| [API](api.md) | REST endpoints, the event stream, data formats and stability |
| [Metrics](metrics.md) | The Prometheus metrics, their units, the 1.0 renames and example alerts |

## Design documents

| Document | Covers |
|---|---|
| [Daemon](daemon.md) | Startup, reload, shutdown and signals, failure policy, exit codes, concurrency, time handling, config validation, statistics, REST API and push API, notifications, build variants, versioning, the glossary of reported values, all global config keys |
| [Sensors](sensors.md) | Sensor types, how hwmon/NVIDIA/disk sensors are found, polling, moving averages, stale detection, `cmd` sensors |
| [Curves](curves.md) | Curve types (`linear`, `staircase`, `pid`, `function`), value range, the central curve evaluator, failure propagation |
| [Control algorithms](control-algorithms.md) | `direct` (time-based smoothing, the default) and `pid`, their defaults and tick-rate dependence, seeding at the curve value, recovery after a curve failure or a gap |
| [Fan controller](fan-controller.md) | The per-fan runtime loop, PWM limits and `pwmMap`, control modes, restore on exit, sensor and write failures, `neverStop` stall detection |
| [Fan analysis](fan-analysis.md) | The initialization sequence, `pwmMap` detection, the PWM to RPM curve, persistence, `fan2go fan init` |
| [Known hardware quirks](hardware-quirks.md) | The built-in registry of device-specific driver behaviour, identification, precedence, `config validate` advice, how to add an entry |
