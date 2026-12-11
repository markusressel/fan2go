# fan2go API

fan2go has a read-only HTTP API for tools that show the state of fans, sensors and curves, like
[fan2go-tui](https://github.com/markusressel/fan2go-tui). It is off by default; the `api` section turns it on:

```yaml
api:
  # Whether to enable the API or not
  enabled: false
  # The host to listen for connections
  host: 127.0.0.1
  # The port to listen for connections
  port: 9001
  # (Optional) default: 10. The maximum number of clients of the event stream (/stream) at the same time.
  # More are answered with 503 Service Unavailable. Each one can hold up to 8 MiB while it reads its first events.
  maxStreamClients: 10
```

When fan2go runs with the provided systemd unit, clients on other machines also need a drop-in that allows them, see
[As a Service](../guides/service.md#systemd).

Applications should use the [event stream](#event-stream) through the Go package [`pkg/api/v1`](https://github.com/markusressel/fan2go/tree/master/pkg/api/v1). It
has typed data and pushes every change, so there's nothing to poll. The REST endpoints are there for scripts and older
clients.

`GET /alive` answers `200 OK` with an empty body while the API runs, e.g. for health checks.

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

A fan has the same fields as in the event stream, whatever its type: `label`, `config`, `minPwm`, `startPwm`,
`maxPwm`, `fanCurveData`, `pwm`, `targetPwm`, `rpm` and `rpmMovingAvg` (see the
[glossary](../development/daemon.md#glossary)). On top of that it has `quirks` (the applied
[hardware quirks](../how-it-works.md#known-hardware-quirks) entry, `null` if none) and `warnings`. A value the fan doesn't
have is `null`, e.g. `rpm` of a fan without an RPM sensor.

### Sensors

`value` is the moving average of the readings in millidegrees Celsius, the value curves use. It is `null` until the
first successful reading. The reading status is in `lastReadingTime` (`null` until the first good reading),
`consecutiveFailures`, `readFailures` and `stale`.

### Curves

`value` is the result of the last evaluation, 0-255 (see [Cycle](../how-it-works.md#cycle)), and `evaluatedAt` is when
that happened. If the last evaluation failed (e.g. a stale sensor), `error` says why, and `value` keeps the last good
result.

In the REST endpoints, `evaluatedAt` is left out before the first evaluation, `error` is left out while evaluations
succeed, and `value` is `0` until one succeeded. In the event stream, all three are always present (`null` or empty).

### Fan controllers

A controller state has `id` (of the fan), `state` (the same states as the `fan2go_controller_state` metric), `since`
(when it entered the state, `null` if the controller never started) and `error` (why it failed or stopped, empty
otherwise).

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

Query parameters:

- `interval` (a duration, e.g. `/stream?interval=1s`): the minimum time between two `values` events, rounded up to
  whole control cycles (`fanController.adjustmentTickRate`). Without it, you get a `values` event every cycle.
- `history` (a duration, e.g. `/stream?history=5m`): only send the history of that long before the snapshot.
  `history=0` sends none; without it you get everything recorded.

An invalid or negative value gets `400 Bad Request`. At most `api.maxStreamClients` (default 10) clients can be
connected at once; more get `503 Service Unavailable`.

Each event has a type (`event:`) and JSON data on one line (`data:`):

| Event      | Sent                                                     | Data                                                                                    |
|------------|----------------------------------------------------------|-----------------------------------------------------------------------------------------|
| `snapshot` | first, once per connection                               | Everything: all fans, sensors, curves, controller states and warnings, with their config |
| `history`  | right after the snapshot, if values were recorded        | The values of the last minutes, one entry per control cycle, oldest first: `times`, and per fan the series `pwm`, `targetPwm`, `rpm` and `rpmMovingAvg`, per sensor and per curve `value` |
| `values`   | every `interval`                                         | The values that change during control: PWM (read and target) and RPM of the fans, sensor values and reading status, curve results, controller states |
| `fan`      | when the config, RPM curve or PWM limits of a fan change | The fan's `id` and all its data, as in the snapshot                                     |
| `warnings` | when a warning is set or cleared                         | All current warnings, as in `/warnings`                                                 |

What a client needs to know:

- `snapshot` and `values` carry the control cycle number as `id:` and in `seq`, and the `generation` of the daemon run
  and config reload. Treat `generation` as opaque and only compare it for equality.
- An item missing from a `values` event keeps its last value.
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

The types and a client are in [`github.com/markusressel/fan2go/pkg/api/v1`](https://github.com/markusressel/fan2go/tree/master/pkg/api/v1). Units are the same as in
the REST endpoints (see [below](#units)).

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
[semantic versioning](../development/daemon.md#versioning-and-upgrade-notes): fields and event types are only removed or renamed in
a major release. Any release can add new ones. The REST endpoints, their status codes and the fields documented here
are covered too. Anything else in the REST bodies (e.g. sensor fields besides `config`, `value` and the reading
status) mirrors internal structures and can change in any release.

`config` holds the item's configuration as in the config file, plus values fan2go fills in (e.g. `sysfsPath`,
`pwmPath` and `tempInput` of hwmon devices), so it changes when config keys change. All keys are camelCase.
Durations are integer nanoseconds (`2000000000` for `2s`), as in fan2go 0.16, whatever unit a plain number has in the
config file. Points in time (`since`, `lastReadingTime`, `evaluatedAt`) are RFC 3339 strings.

### Units

The same in the REST endpoints and the event stream (see the [glossary](../development/daemon.md#glossary)):

| Field | Unit |
|---|---|
| fan `pwm` | raw PWM value, 0-255 (after the `pwmMap`, as the device reports it) |
| fan `targetPwm`, `minPwm`, `startPwm`, `maxPwm`, the keys of `fanCurveData` | target PWM value, 0-255 (before the `pwmMap`) |
| fan `rpm`, `rpmMovingAvg`, the values of `fanCurveData` | RPM (revolutions per minute) |
| sensor `value` | millidegrees Celsius (`46000` is 46 °C), the moving average of the readings |
| sensor `consecutiveFailures`, `readFailures` | failed readings |
| curve `value` | curve value, 0-255 (`255` is 100 %, before the scaling to the `minPwm`..`maxPwm` of a fan) |
| durations in `config` | integer nanoseconds |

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
