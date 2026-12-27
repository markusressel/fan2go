# fan2go API

fan2go has a read-only HTTP API for tools that show the state of fans, sensors and curves, like
[fan2go-tui](https://github.com/markusressel/fan2go-tui). It answers in JSON.

## Quick start

Turn the API on in the `api` section of the config:

```yaml
api:
  enabled: true   # default: false
```

fan2go [reloads its config](../guides/service.md#reloading-the-configuration) when the file changes, so no restart
is needed. Then ask for the fans:

```shell
$ curl -s localhost:9001/fan
{
  "cpu": {
    "label": "cpu",
    ...
    "pwm": 128,
    "targetPwm": 128,
    "rpm": 1200,
    "rpmMovingAvg": 1195.5,
    ...
  }
}
```

The answer has one entry per fan, keyed by its `id`. `rpm` is the RPM the fan reported last, and `pwm` its PWM value
(0..255). The sensors are at `/sensor`, and their `value` is in millidegrees Celsius: `46000` is 46 °C. The values
on this page are examples.

## Configuration

```yaml
api:
  # Whether to enable the API or not (default: false)
  enabled: false
  # The host to listen for connections
  host: 127.0.0.1
  # The port to listen for connections
  port: 9001
  # (Optional) default: 10. The maximum number of clients of the event stream (/stream) at the same time.
  # More are answered with 503 Service Unavailable. Each one can hold up to 8 MiB while it reads its first events.
  maxStreamClients: 10
```

!!! warning "No authentication"

    The API has no authentication: everyone who can reach the port can read the state and the config of all fans,
    sensors and curves, including the commands of `cmd` fans and sensors. Keep `host: 127.0.0.1` unless clients on
    other machines need it, and then only open it to a network you trust.

When fan2go runs with the provided systemd unit, clients on other machines also need a drop-in that allows them, see
[Running fan2go](../guides/service.md#systemd).

Environment variables override these keys too, e.g. `FAN2GO_API_ENABLED=true` or `FAN2GO_API_PORT=9002` (see
[Configuration](../configuration/index.md)).

## Which interface to use

- Applications should use the [event stream](#event-stream) through the Go package
  [`pkg/api/v1`](https://github.com/markusressel/fan2go/tree/master/pkg/api/v1). It has typed data and pushes every
  change, so there's nothing to poll.
- The [REST endpoints](#rest-endpoints) are there for scripts and older clients.
- `GET /alive` answers `200 OK` with an empty body while the API runs, e.g. for health checks.

## REST endpoints

| Endpoint                | Returns                                                     |
|-------------------------|-------------------------------------------------------------|
| `/fan`                  | all configured fans, keyed by `id`                          |
| `/fan/<id>`             | one fan                                                     |
| `/sensor`               | all configured sensors, keyed by `id`                       |
| `/sensor/<id>`          | one sensor                                                  |
| `/curve`                | all configured curves, keyed by `id`                        |
| `/curve/<id>`           | one curve                                                   |
| `/controller`           | the state of all fan controllers, keyed by fan `id`         |
| `/controller/<fan id>`  | the state of one fan's controller                           |
| `/warnings`             | the current warnings of all fans, sensors and curves        |

All endpoints are `GET`.

### Fans

```shell
$ curl -s localhost:9001/fan/cpu
{
  "label": "cpu",
  "config": {
    "id": "cpu",
    "curve": "cpu_curve",
    "hwMon": {
      "platform": "nct6798-isa-0290",
      "rpmChannel": 1,
      "pwmChannel": 1,
      "rpmSensor": true,
      "pwmPath": "/sys/class/hwmon/hwmon4/pwm1",
      ...
    },
    ...
  },
  "minPwm": 30,
  "startPwm": 40,
  "maxPwm": 255,
  "fanCurveData": {
    "0": 0,
    "128": 900,
    "255": 1800,
    ...
  },
  "pwm": 128,
  "targetPwm": 128,
  "rpm": 1200,
  "rpmMovingAvg": 1195.5,
  "quirks": null,
  "warnings": []
}
```

Every fan has these fields, whatever its type. A value the fan doesn't have is `null`, e.g. `rpm` of a fan without
an RPM sensor. The [glossary](../development/interfaces.md#glossary) explains the terms.

| Field | Meaning | Unit |
|---|---|---|
| `label` | The label of the fan | |
| `config` | The fan's entry of the config file, see [Formats](#stability-and-formats) | |
| `minPwm`, `startPwm`, `maxPwm` | The PWM limits the fan runs with, `null` before the fan analysis if not configured | target PWM value, 0-255 (before the `pwmMap`) |
| `fanCurveData` | The RPM curve: the RPM measured at each PWM value, `null` if not measured | keys: target PWM value; values: RPM |
| `pwm` | The PWM value the fan reported last, `null` if it can't report it | raw PWM value, 0-255 (after the `pwmMap`, as the device reports it) |
| `targetPwm` | The PWM value fan2go last chose, `null` while fan2go doesn't control the fan | target PWM value, 0-255 |
| `rpm` | The RPM the fan reported last | RPM (revolutions per minute) |
| `rpmMovingAvg` | The moving average of `rpm`, which fan2go bases its decisions on | RPM |
| `quirks` | The applied [known hardware quirks](hardware-quirks.md) entry, e.g. `{"id": "corsaircpro", "version": 1}`, `null` if none. REST only. | |
| `warnings` | See [Warnings](#warnings) | |

For a fan without an RPM sensor, a client can show an estimated RPM: `pwm` / 255 × `config.simulatedMaxRpm`. The key is
missing from `config` if [`simulatedMaxRpm`](../configuration/fans.md#simulated-rpm) isn't set.

### Sensors

```shell
$ curl -s localhost:9001/sensor/cpu_package
{
  "label": "Package id 0",
  "config": {
    "id": "cpu_package",
    "hwMon": {
      "platform": "coretemp",
      "index": 1,
      "channel": 1,
      "tempInput": "/sys/class/hwmon/hwmon2/temp1_input"
    }
  },
  "value": 46000,
  "lastReadingTime": "2026-12-12T10:15:02.123456789+01:00",
  "consecutiveFailures": 0,
  "readFailures": 0,
  "stale": false,
  "warnings": []
}
```

The answer has more fields than shown here (see [Stability and formats](#stability-and-formats)).

| Field | Meaning | Unit |
|---|---|---|
| `label` | The label of the sensor, e.g. the hwmon label | |
| `config` | The sensor's entry of the config file | |
| `value` | The moving average of the readings, the value curves use. `null` until the first successful reading. | millidegrees Celsius (`46000` is 46 °C) |
| `lastReadingTime` | When the last good reading was, `null` until the first one | RFC 3339 |
| `consecutiveFailures` | Failed readings since the last good one | failed readings |
| `readFailures` | Failed readings in total | failed readings |
| `stale` | `true` if the last good reading is older than `sensorStaleTimeout` | |
| `warnings` | See [Warnings](#warnings) | |

### Curves

```shell
$ curl -s localhost:9001/curve/cpu_curve
{
  "config": {
    "id": "cpu_curve",
    "linear": {
      "sensor": "cpu_package",
      "steps": {
        "40": 0,
        ...
      },
      ...
    }
  },
  "value": 54,
  "evaluatedAt": "2026-12-12T10:15:02.123456789+01:00",
  "warnings": []
}
```

| Field | Meaning | Unit |
|---|---|---|
| `config` | The curve's entry of the config file | |
| `value` | The result of the last successful evaluation (see [Cycle](../how-it-works.md#cycle)) | curve value, 0-255 (`255` is 100 %, before the scaling to the `minPwm`..`maxPwm` of a fan) |
| `evaluatedAt` | When the curve was last evaluated | RFC 3339 |
| `error` | Why the last evaluation failed (e.g. a stale sensor). `value` keeps the last good result then. | |
| `warnings` | See [Warnings](#warnings) | |

In the REST endpoints, `evaluatedAt` is left out before the first evaluation, `error` is left out while evaluations
succeed, and `value` is `0` until one succeeded. In the event stream, all three are always present (`null` or empty).

### Fan controllers

```shell
$ curl -s localhost:9001/controller/cpu
{
  "id": "cpu",
  "state": "running",
  "since": "2026-12-12T10:00:03.456789012+01:00",
  "error": ""
}
```

| Field | Meaning | Unit |
|---|---|---|
| `id` | The id of the fan | |
| `state` | The state of the controller, the same states as the [`fan2go_controller_state`](metrics.md#fan-controllers) metric | |
| `since` | When the controller entered the state, `null` if it never started | RFC 3339 |
| `error` | Why it failed or stopped, empty otherwise | |

### Warnings

Every fan, sensor and curve has a `warnings` list with the problems fan2go currently detects, besides logging them.
A warning goes away when its cause does.

```json
"warnings": [
  {
    "code": "flatRpmCurve",
    "message": "RPM stays at ~750 across the whole PWM range, so the fan doesn't react to PWM. ..."
  }
]
```

Match on `code`; `message` is for humans and can change. `/warnings` returns all warnings in one list, each with the
`kind` (`fan`, `sensor` or `curve` today) and `id` of its item:

```json
[
  {
    "kind": "fan",
    "id": "cpu_fan",
    "code": "flatRpmCurve",
    "message": "RPM stays at ~750 across the whole PWM range, so the fan doesn't react to PWM. ..."
  }
]
```

New releases can add kinds and codes, and `id` can be empty for a warning that isn't about one item.

| Code           | Kind | Meaning                                                                        |
|----------------|------|--------------------------------------------------------------------------------|
| `flatRpmCurve` | fan  | The RPM doesn't change with PWM ([details](../development/fan-analysis.md#how-the-result-is-used)) |

## Event stream

`GET /stream` is a [server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html) stream
(`text/event-stream`) of all fans, sensors, curves and fan controllers.

```shell
$ curl -N 'localhost:9001/stream?interval=1s&history=0'
event: snapshot
id: 1
data: {"generation":"1797066000000000000-0","seq":1,"time":"2026-12-12T10:15:02.123+01:00","fans":{"cpu":{...}},...}

event: values
id: 2
data: {"generation":"1797066000000000000-0","seq":2,"time":"2026-12-12T10:15:03.123+01:00","fans":{"cpu":{"pwm":128,"targetPwm":128,"rpm":1200,"rpmMovingAvg":1195.5}},...}

: ping

event: values
id: 3
data: {...}
```

`-N` turns off the buffering of curl, so each event shows up when it arrives. The `{...}` are left out here.

Query parameters:

- `interval` (a duration, e.g. `/stream?interval=1s`): the minimum time between two `values` events, rounded up to
  whole control cycles (`fanController.adjustmentTickRate`). Without it, you get a `values` event every cycle.
- `history` (a duration, e.g. `/stream?history=5m`): only send the last `<duration>` of the history before the
  snapshot.
  `history=0` sends none; without it you get everything recorded.

An invalid or negative value gets `400 Bad Request`. At most `api.maxStreamClients` (default 10) clients can be
connected at once; more get `503 Service Unavailable`.

Each event has a type (`event:`) and JSON data on one line (`data:`):

| Event      | Sent                                                     | Data                                                                                    |
|------------|----------------------------------------------------------|-----------------------------------------------------------------------------------------|
| `snapshot` | first, once per connection                               | Everything: `time`, all fans, sensors, curves, controller states and warnings, with their config |
| `history`  | right after the snapshot, if values were recorded        | The values of the last minutes, one entry per control cycle, oldest first: `times`, and per fan the series `pwm`, `targetPwm`, `rpm` and `rpmMovingAvg`, per sensor and per curve `value` |
| `values`   | every `interval`                                         | `time` and the values that change during control: PWM (read and target) and RPM of the fans, sensor values and reading status, curve results, controller states |
| `fan`      | when the config, RPM curve or PWM limits of a fan change | `{"id": ..., "fan": {...}}`: the fan's `id`, and in `fan` all its data, as in the snapshot |
| `warnings` | when a warning is set or cleared                         | All current warnings, as in `/warnings`                                                 |

What a client needs to know:

- `snapshot` and `values` carry the control cycle number as `id:` and in `seq`, and the `generation` of the daemon run
  and config reload. Treat `generation` as opaque and only compare it for equality.
- `time` of a `snapshot` is when it was taken, `time` of a `values` event when its values were read.
- An item missing from a `values` event keeps its last value.
- fan2go checks for changes of the fans and the warnings at most once per second (rounded up to whole control
  cycles), so a `fan` or `warnings` event can come up to a second after the change.
- A config reload or shutdown ends the stream. Reconnect after a short delay and start over with the new snapshot.
  Right after a reload, fan limits and curve data can be `null` until `fan` events bring them.
- Every 15 seconds (`apiv1.PingInterval`) the daemon sends a comment line (`: ping`), also between events. A stream
  that was silent for twice as long can be treated as dead. The Go client reports pings through
  `StreamOptions.OnPing`.
- A client that reads slower than the events arrive skips `values` events (it always gets the newest one), but never
  `fan` or `warnings` events.

### History

The `history` event lets a client draw graphs right after connecting. The daemon records every control cycle of the
last 15 minutes, but only while a stream client is connected, so there can be gaps. A config reload starts a new
history. The values of `times[i]` are at index `i` of every series; a missing value is `null` (a gap, not 0). The
event has no `id:`, and its last entry can be the same cycle as the snapshot.

A full history is big: about 1.3 MB for 4 fans, 6 sensors and 5 curves at the default tick rate. It is capped at 8 MiB,
so with many items or a short tick rate it covers less than 15 minutes. Ask for less with `history` if you don't need
it all.

### Data types and the Go client

The types and a client are in [`github.com/markusressel/fan2go/pkg/api/v1`](https://github.com/markusressel/fan2go/tree/master/pkg/api/v1). Fields and units are the same as in
the REST endpoints (see [Fans](#fans) and the other tables above).

- The PWM limits, the keys of `fanCurveData` and `targetPwm` are target values, before the `pwmMap`. `pwm` is the raw
  value the fan reported, after the `pwmMap`, like `pwm` of `/fan/<id>`.
- Every field is always present. A value an item doesn't have is `null`, not 0: `rpm` of a fan without an RPM sensor,
  `pwm` of a fan that can't report it, `targetPwm` while fan2go doesn't control the fan, `value` of a sensor before
  its first reading. `0` is a real value (a stopped fan).
- Ignore fields, event types and values (warning kinds and codes, controller states) you don't know.
- The import path follows fan2go's major version: with fan2go 2.0.0 it becomes
  `github.com/markusressel/fan2go/v2/pkg/api/v1`.
- Daemons older than the event stream answer `/stream` with `404 Not Found`. Fall back to polling the REST endpoints
  then.

## Stability and formats

From fan2go 1.0.0 on, the event stream and the types of `pkg/api/v1` follow
[semantic versioning](../development/conventions.md#versioning-and-upgrade-notes): fields and event types are only removed or renamed in
a major release. Any release can add new ones. The REST endpoints, their status codes and the fields documented here
are covered too. Anything else in the REST bodies (e.g. sensor fields besides `label`, `config`, `value` and the
reading status) mirrors internal structures and can change in any release.

`config` holds the item's configuration as in the config file, plus values fan2go fills in (e.g. `sysfsPath`,
`pwmPath` and `tempInput` of hwmon devices), so it changes when config keys change. All keys are camelCase.
Durations are integer nanoseconds (`2000000000` for `2s`), as in fan2go 0.16. Points in time (`time`, `since`, `lastReadingTime`, `evaluatedAt`) are RFC 3339 strings.

### Changes in 1.0.0

fan2go 1.0.0 renamed these fields of the REST endpoints of 0.16:

| Endpoint | 0.16 | 1.0 |
|---|---|---|
| `/sensor` | `configuration` | `config` |
| `/sensor` | `movingAvg` | `value` |
| `/sensor` (hwmon) | `string` | `input` |
| `/sensor`, `/fan` (hwmon) | `TempInput`, `SysfsPath`, `PwmPath`, `RpmInputPath`, `PwmEnablePath` in the config | `tempInput`, `sysfsPath`, `pwmPath`, `rpmInputPath`, `pwmEnablePath` |
| `/fan` (file and cmd) | `movingAvg` | `rpmMovingAvg` |
| `/fan` | `config.sanityCheck.*.enabled` (an object) | `true` or `false` |
| `/curve` (staircase) | `LastTemp` | `lastTemp` |
| errors | `name`, `message` | `type`, `title`, `status`, `detail` |

Values that aren't known are `null` instead of `0`.

### Errors

Errors are [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem details (`application/problem+json`), e.g.
`{"type":"about:blank","title":"Not Found","status":404,"detail":"No item with id 'cpu' found"}`. Match on the
status, not on `detail`.

| Status | When |
|---|---|
| `400 Bad Request` | an invalid `interval` or `history` of the event stream |
| `404 Not Found` | unknown path or id |
| `405 Method Not Allowed` | anything but `GET` (the API is read-only) |
| `503 Service Unavailable` | the event stream while the daemon reloads or shuts down, or with `api.maxStreamClients` clients connected; try again later |
| `500 Internal Server Error` | an unexpected error in fan2go |
