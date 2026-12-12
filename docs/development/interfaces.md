# Interfaces: metrics, API and notifications

This document describes how the daemon reports its state: the Prometheus exporter, the REST API, the push API (the
event stream), desktop notifications, and the names they share (the [glossary](#glossary)). The reference pages list
the facts for users: [Metrics](../reference/metrics.md) every metric, [API](../reference/api.md) every endpoint, field,
event type and status code. This page says why they look the way they do.

The code lives in `internal/statistics` (the collectors), `internal/api` (the REST API and the stream handler),
`internal/live` (the hub of the push API), `pkg/api/v1` (the public types and the Go client of the push API),
`internal/warnings` (the warnings store), `internal/ui/notification.go` (notifications) and `internal/webservers.go`
(the servers). The [daemon](daemon.md) document defines the terms used here: control cycle, generation, registry,
curve evaluator.

## Design decisions

### Statistics: local only, no hardware reads on scrape

**Decision:** The Prometheus exporter (`statistics.enabled`) listens on `127.0.0.1:9000` by default and serves
`/metrics`. A scrape only reads values fan2go maintains anyway (the metrics are listed in
[Metrics](../reference/metrics.md)). The default Go and process collectors of `client_golang` are exported as well.

The fan2go collectors are created for the objects of a config after all of them exist, and then replace the previous
collectors in one step (`statistics.ReplaceAll`). A reload that fails before that keeps the collectors of the old
objects, which are restarted. The `fan2go_stream_*` metrics count since the process started, not since the last
config reload: the event stream ends on every reload, so per-reload counters would hide how often clients reconnect.

Naming rules:

- Counters end in `_total`, names are snake_case, and no gauge has a name that sounds like a counter
  (`TestCollectors_MetricNamesFollowConventions` checks these rules). Label values are camelCase, like the enum
  values of the config and the API.
- A metric has the name and the meaning of the API field it exports (see the [glossary](#glossary)):
  `fan2go_fan_pwm` is the raw value read back (`pwm`), `fan2go_fan_target_pwm` the target before the `pwmMap`
  (`targetPwm`), and `fan2go_controller_kick_start_pwm` is a target as well (see
  [fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)).
- fan2go 1.0.0 renamed the metrics of 0.16 that broke these rules, without aliases (`..._count` counters, camelCase
  names, `fan2go_curve_error`, and `fan2go_fan_pwm`/`fan2go_fan_rpm`, which had other meanings than the API fields
  of the same name): aliases would have kept the inconsistency visible in every dashboard for the whole 1.x series.

What a stale or failed value exports:

- A sensor keeps exporting its last value while it is stale: it is a real past measurement, and
  `fan2go_sensor_stale` says it is old.
- A failed curve exports no value: its last good value no longer controls the fans (they run at their fail-safe speed or are handed back),
  so a dashboard would look normal while it isn't.
- The controller state is one enum-style metric (the usual Prometheus pattern for a state set), so
  `fan2go_controller_state{state=~"stopped.+"} == 1` alerts on every controller that stopped because of an error.

**Why:** The exporter used to listen on all interfaces and read every sensor and fan on every scrape: anyone who
could reach the port could run `cmd` scripts, SMART ioctls and NVML calls (#550).

**Who benefits:** Everyone with the exporter enabled: scrapes have no side effects. Users on shared networks.

**Alternatives considered:** Binding to all interfaces by default was rejected for the reason above.

**Trade-offs:** This is a breaking change for remote scrapes: set `statistics.host: 0.0.0.0` (and override the systemd
network restrictions). Values lag slightly behind the hardware. Missing samples (`fan2go_sensor_value` before the
first reading, `fan2go_curve_value` while the curve fails) need `absent()` or the matching status metric in alerts.
There are no metrics for failed fan RPM reads or PWM writes yet.

### REST API: read-only, local, off by default

**Decision:** The REST API (`api.enabled`, default `127.0.0.1:9001`) serves the endpoints listed in
[REST endpoints](../reference/api.md#rest-endpoints) and the event stream `/stream` (see
[Push API](#push-api-an-event-stream-encoded-once-per-cycle)). It has no write endpoints: other methods on these paths
get `405 Method Not Allowed`. There is no authentication.

Every error, the API's own (an unknown id: `404`, an invalid stream parameter: `400`, the stream while the hub is
closed or `api.maxStreamClients` clients are connected: `503`) and echo's (unknown path: `404`, `405`, a handler error:
`500`), is an RFC 9457 problem detail (`echo.ProblemDetailsHTTPErrorHandler`: `type`, `title`, `status`, `detail`, as
`application/problem+json`). It is a standard shape that echo already implements, with no error codes of its own:
clients match on the status. The detail of a `500` is logged, not sent. Before 1.0.0, the API's errors were
`{"name", "message"}` and echo's `{"message"}`.

Besides their `value` (moving average), sensors show their reading status, curves the result of their last
evaluation, and `/controller` the state of each fan controller (see
[fan-controller.md](fan-controller.md#controller-state)).

**Warnings:** fans, sensors and curves have a `warnings` list of problems fan2go detected about the item that are
otherwise only logged (the format is in [Warnings](../reference/api.md#warnings)). The only warning so far is the fan
warning `flatRpmCurve` (see [fan-analysis.md](fan-analysis.md#how-the-result-is-used)).

- The warnings are held in a `warnings.Store` of the registry, keyed by (kind, id, code). It is state, not history:
  setting a warning again replaces its message, and the code that detects a condition also clears it when the
  condition is gone (a fan controller clears the `flatRpmCurve` warning of its fan when `Run` starts and sets it
  again only if the curve data is flat).
- A config reload creates a new registry, so warnings of removed items disappear.
- The API adds the `warnings` field to the JSON of each item (`internal/api/warnings.go`); the items themselves don't
  know about it.
- `kind` and `code` are open sets, and `id` can be empty: the store is meant to also hold config-level warnings later
  (as a new kind).

**Why:** It lets UI clients show the daemon's state. Without authentication, binding to localhost is the safe default.

**Formats:** All object keys are camelCase; `TestRestApi_JsonKeysAreCamelCase` fails for a Go field name without a
json tag. The hwmon paths of fans and sensors (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `tempInput`)
had their Go names in 0.16; clients written in Go that decode them into untagged fields (like fan2go-tui) still get
them, since `encoding/json` matches keys case-insensitively. Every duration (`time.Duration`, `UnitDuration`,
`SecondsOrDuration`) is integer nanoseconds, as in 0.16 (`TestRestApi_DurationsAreNanoseconds`). Points in time are
RFC 3339 strings.

**Fans:** every fan type has the same fields: those of `apiv1.Fan` (the push API, built by `live.FanData`, so both
always agree), plus `quirks` (the known hardware quirks entry, `null` if none) and `warnings`, with the same `null`
rule as the push API (see [Missing values](#missing-values-null-not-zero)). Before 1.0.0, the fans serialized
themselves: file and cmd fans had no limits and no `label`, but a `movingAvg` that nothing wrote, and nvidia fans had
internal flags under their Go names.

**Trade-offs:** The JSON shape of sensors and curves is their internal structure, so internal refactorings can
change it; golden-file tests pin the output (#544). Only the endpoints and the fields documented in
[API](../reference/api.md) are covered by semantic versioning (see
[Versioning](conventions.md#versioning-and-upgrade-notes)); the embedded `config` objects follow the config keys.
Durations are nanoseconds rather than strings like `"2s"`, so the 0.16 fields keep their format and all durations
have one unit. `fanResponseDelay` was an integer number of seconds in 0.16 and serializes as nanoseconds now, but no
endpoint returns the global config.

**Encoding:** The list endpoints (`/fan`, `/sensor`, `/curve`) read the items without copying them (their
`MarshalJSON` takes a snapshot under their lock) and indent each item right into the response (`allItemsJson`,
`internal/api/warnings.go`). Before the push API, they deep-copied all items with `reprint`, marshalled them, and had
echo's `JSONPretty` parse and indent the result again; with a client polling `/fan` every 500 ms, that was the
daemon's biggest allocator. The output is byte-identical (golden files, and
`TestAllItemsJson_SameBytesAsJsonPretty`). The registry's item maps are read with `IterCb`, not
`ConcurrentMap.Items`, which starts a goroutine per shard.

### Push API: an event stream, encoded once per cycle

**Decision:** `GET /stream` on the REST API port is a server-sent events stream (`text/event-stream`) of the state of
all items: a `snapshot`, then a `history`, then `values`, `fan` and `warnings` events. [Event stream](../reference/api.md#event-stream)
documents the protocol; the wire types and a Go client are the public package `pkg/api/v1` (`apiv1`).

A `live.Hub` (`internal/live`) per generation samples that generation's registry:

- It ticks on the curve evaluator's cycle signal (`CurveEvaluator.Subscribe`), so a `values` event shows the curve
  results the fan controllers act on in the same control cycle. Without an evaluator it uses its own ticker at
  `fanController.adjustmentTickRate`.
- It only works while a client is connected. Without one, it doesn't receive the cycle signals (the evaluator drops
  them, as for any slow subscriber), so the stream costs nothing until it is used.
- Per control cycle, it reads the values through the items' accessors (each takes the item's lock, no I/O, no copies
  of the items): the last PWM and RPM readings and the RPM moving average of the fans (`fans.LastReadingsOf`), the
  target PWM value of their controllers (`GetTargetPwm`), the moving average and reading status of the sensors, the
  stored curve results and the controller states. It records them in the history (every cycle), and if a client's
  interval has passed, it encodes one `apiv1.Values` once, as a complete event, and hands the same bytes to every
  client whose interval has passed.
- Each client has an interval (`?interval=`, a Go duration), rounded up to whole control cycles; `0` (the default)
  means every cycle. A client holds at most one pending `values` event: a newer one replaces it (drop oldest). The
  hub never blocks on a client, and the evaluator never blocks on the hub.
- About once per second (rounded up to whole control cycles), the hub compares the static data of each fan (label,
  config JSON, `minPwm`/`startPwm`/`maxPwm`, RPM curve data) with what it sent last, and the version of the warnings
  store (`warnings.Store.Version`, incremented on every change). A change is sent as a `fan` or `warnings` event.
  These are queued apart from the `values` event, so they are never dropped: a newer `fan` event of the same fan or a
  newer `warnings` event replaces the pending one, since each carries the full state.
- A new client gets its snapshot and its history under the hub's lock, between two control cycles. The first
  client's snapshot is the base of the change detection; the hub forgets it when the last client leaves.

**Sequence numbers:** The `config` of each item in the snapshot is the same JSON as the `config` field of
`/fan/<id>`, `/sensor/<id>` and `/curve/<id>`. `snapshot` and `values` events carry `seq`, the number of the control
cycle, also as the event `id:`. It counts the control cycles the hub was active in, and only goes up within a
generation. The stream's `generation` is `<daemon start in unix nanoseconds>-<number of the generation>` today (every
reload starts a new generation and hub, which counts `seq` from 0 again, even a reload that fails and keeps the old
config), but opaque for clients (compare it for equality only): a client that reconnects and sees another generation
knows that the items may have changed.

**Keep-alive:** A `: ping` comment every 15 s (`apiv1.PingInterval`, part of the contract) keeps idle connections
(long intervals, long control cycles) alive through proxies and lets clients detect dead connections without knowing
the control cycle: the Go client passes the comments on through `StreamOptions.OnPing`. The stream also sets
`X-Accel-Buffering: no` for nginx.

**Why:** UI clients (fan2go-tui) polled `/fan` every 500 ms. Each poll copied and encoded all items, even if the
values hadn't changed, and the client still saw the values up to one poll late. The stream encodes the values once per
control cycle for all clients, sends only what changes, and shows each cycle's values right away. Server-sent events
need no dependency and no upgrade handshake, work through HTTP proxies and with `curl`, and fit a one-way stream; the
API is read-only, so there is nothing to send back. The types are a separate package, independent of the internal
structures, so that internal refactorings don't change the contract, and clients don't need to import `internal/`.

**Alternatives:** WebSockets (a dependency and a handshake, for a two-way channel that isn't needed). Long polling or
ETags on the REST endpoints (still one request per update, and every request encodes everything). A diff per cycle
instead of all values (smaller events, but a client that missed one would need a new snapshot, and the values of a
handful of fans are small).

**Trade-offs:**

- A client that reads too slowly skips `values` events; for display, only the newest matters.
  `fan2go_stream_values_dropped_total` counts the skipped events, `fan2go_stream_disconnects_total{reason="writeTimeout"}`
  the clients cut off by the write timeout.
- `values` contains all items every time, also those that didn't change. The contract allows less: an item missing
  from a `values` event keeps its last value, so a later release can leave out unchanged items without breaking
  clients.
- The static data of the fans is compared about once per second, so a `fan` event can lag up to a second behind the
  change. The hub reads the config JSON and copies the RPM curve data of every fan for that check while a client is
  connected.

### The history of the event stream

**Decision:** right after the snapshot, a new client gets a `history` event (`apiv1.History`) with the values of the
control cycles the hub recorded in the last 15 minutes (`live.Options.HistoryRetention`), one entry per cycle, oldest
first: the times and, per item, a series each of the fans' PWM, target PWM, RPM and RPM moving average, the sensor
values and the curve values. It has no `id:`. `?history=` (a Go duration) limits it to the cycles after snapshot time
minus that duration, `0` asks for none; there is no event if nothing (within the limit) was recorded.

- The hub records while it is active, i.e. while at least one client is connected, every control cycle (also if no
  client is due for a `values` event), from the same reads that build the `values` event: no extra reads of the items
  and no encoding per cycle. Recording a cycle doesn't allocate.
- The values are kept in columns, in rings of a fixed capacity (the control cycles of 15 minutes at the tick rate,
  4500 at 200 ms) that all share the position: a ring of times (unix nanoseconds), and per fan rings of PWM, target
  PWM and RPM (`int32`) and RPM moving average, per sensor and per curve a ring of values (`float64`). With 4 fans, 6
  sensors and 5 curves, that is 176 bytes per cycle, 790 KB for a full buffer. The rings are allocated when the first
  client connects, not before.
- The items are fixed per hub: they are taken from the first recorded cycle. The values of an item missing from a
  cycle (can't happen within a config) are `null` in the event, and so is a value that is NaN or infinite (JSON has
  no such numbers): a gap, which a graph shows as such, instead of a repeated or made-up value. The rings mark gaps
  with `math.MinInt32` and NaN, so recording doesn't need a second array.
- The event is limited to 8 MiB (`maxHistoryEventSize`), half the event size the client of `pkg/api/v1` accepts: the
  capacity of the rings is at most the entries that fit, with the longest encoding of every value. This only
  shortens the history with about 100 items or more at 200 ms, or with very short tick rates.
- At most `api.maxStreamClients` clients (default 10) can be connected at the same time; `Subscribe` refuses more
  before it builds their snapshot, and the stream answers them with `503` (counted in `fan2go_stream_rejected_total`).
  A slow client holds its history event of up to 8 MiB until it has read it: about 30 of them would exceed the
  `MemoryMax=256M` of the systemd unit, and the OOM kill (SIGKILL) would leave the fans where they are, without
  restoring them. 10 leaves room for several TUIs, a desktop widget and scripts.
- The buffer is kept when the last client leaves: the hub stops recording then, and the next client's history has a
  gap in the times. A config reload starts a new hub and an empty history.
- The event is encoded once per new client with `encoding/json`, from a copy of the rings in the columnar
  `apiv1.History`. A full 15 minute history of the setup above is about 1.3 MB (moving averages with many decimals;
  whole numbers make it smaller) and takes about 5 ms to encode, allocating about 5 MB once. A hand-written encoder
  straight from the rings was measured at 3.5 ms and 1.5 MB, not worth the code that has to match `encoding/json`.
- The snapshot is read under the same lock right after the last recorded cycle, and carries its `seq`: the last entry
  of the history is the cycle of the snapshot (if the hub was active until then), and the first `values` event the
  next cycle, so nothing is missing or duplicated between them except that last cycle, whose values the snapshot
  reads again.

**Why:** a client that starts (e.g. a TUI with graphs) would otherwise show empty graphs and need minutes to fill
them. The daemon has the values anyway; keeping the last minutes costs well under a megabyte, and only once a client
used the stream. Recording only while clients are connected keeps the promise that the stream costs nothing until it
is used, at the price of gaps: the history only covers the times some client was connected since the last reload
(e.g. a TUI that is closed and opened again sees its previous session and a gap).

**Alternatives considered:** Recording always would fill the gaps, but cost memory and work on every daemon, also on
those that never use the stream. A separate history endpoint was not needed: the history belongs to the snapshot, and
sending it on the same connection under the same lock leaves no gap between the history and the first `values` event.

**Trade-offs:** While a client is connected, the hub reads all items every control cycle for the history, also if no
client is due for a `values` event (a few microseconds per cycle). The history event of a full buffer is large (about
1.3 MB for 4 fans, 6 sensors and 5 curves) and sent to every new client; clients that don't need it ask for less or
none with `?history=`. The history has the values of the `values` events of the items, but not the reading status of
the sensors, the curve errors or the controller states.

### Missing values: `null`, not zero

**Decision:** every field of the `apiv1` types is always present; a number, time, map or object an item doesn't have
is `null` (pointers in Go), strings without a value are empty. So `null` means "not supported" or "not known yet" and
`0` is a value: a fan without RPM sensor has `rpm: null`, a stopped fan `rpm: 0`.

The sources say which values they have:

- `fans.LastReadings` has pointers that a fan sets on its first successful read. A cmd fan without `getRpm` returns
  an error, not 0. An nvidia fan never sets `pwm`: NVML reports the measured speed, not the PWM value.
- `fans.PwmLimitsOf` returns nil for the limits an hwmon or nvidia fan has neither configured nor derived from its RPM
  curve.
- The controller's target is nil while it doesn't control the fan.

**Why:** A single rule is simpler for clients than "omitted" for some fields and "zero" for others, and keeps the
fields visible for exploration with `curl`.

### Stream lifecycle on reload, and write timeouts

**Decision:** the hub and the REST server of a generation stop with the generation's context. The hub closes all
subscriptions then, which ends the stream handlers, so the server's graceful shutdown (5 s timeout) doesn't wait for
them. New connections after the hub stopped get `503`. The client sees the end of the stream (`apiv1.Client.Stream`
returns `io.ErrUnexpectedEOF`), reconnects to the new generation's server and starts over with its snapshot.
`Last-Event-ID` is not supported: a reconnect always gets a full snapshot.

A write of a chunk of 64 KiB to a client may take at most 10 s (`streamWriteTimeout`; the deadline is set again per
chunk). All webservers of the daemon (REST, statistics, profiling) close connections that don't send a request header
within 10 s or stay idle between requests for 2 minutes. They set no read or write timeout for whole requests: the
stream and pprof profiles are long responses.

**Why:** A client that stops reading but keeps the connection open would otherwise block its handler forever: the
graceful shutdown doesn't close connections when it times out, and the handler would keep the old registry alive. The
deadline is per chunk, not per write of the initial events: with one deadline for the snapshot and a history of up to
8 MiB, a client slower than about 800 KB/s never got them; per chunk, about 6.5 KB/s are enough.

### Encode errors are logged with a rate limit

**Decision:** The events only contain numbers, strings and times, and values that JSON can't hold (NaN, infinite) are
sent as null (or left out of the RPM curve data). If encoding still fails, the hub logs the error the first time, then
at most every 5 minutes per item with the number of errors in between, and once more when it works again;
`fan2go_stream_encode_errors_total` counts every error. A `values` event that can't be encoded is skipped, a snapshot
that can't be encoded answers the new stream with 500.

**Why:** Logging every error would write one line per control cycle.

### Notifications: tell the desktop user, never block the control path

**Decision:** Errors that need the user's attention (config errors, skipped fans and sensors, a stopped fan controller,
webservers that can't start, fatal errors) are logged and sent as desktop notifications via `notify-send`
(`internal/ui/notification.go`).

- fan2go finds graphical sessions with `who` (preferring the `DISPLAY` from its environment; the unit sets
  `DISPLAY=:0`). As root, it uses `systemd-run --user --machine=<user>@.host` to reach the user's session bus.
- If no session exists yet, notifications are queued (at most 100, the oldest are dropped) and a background worker
  retries every second.
- Every external command has a 5 s timeout. The queue lock is never held while a command runs, so queueing a
  notification doesn't wait for the worker.

**Why:** A daemon's log is easy to miss; a failing fan controller is a hardware risk (#79). The timeouts were added
because a hanging D-Bus could block a fan controller that was stopping after an error; the fan is now restored before
the user is notified (#548).

**Who benefits:** Desktop users. Headless systems lose nothing but a few `who` calls.

**Trade-offs:** Notifications depend on `who`, `systemd-run` and `notify-send` being present and permitted by the
unit's sandbox. Queued notifications are kept until a session appears; beyond 100, the oldest are lost (they are in
the log).

## Glossary

The REST API, the event stream (`pkg/api/v1`) and the metrics use the same name for the same value:

| Name | API field | Metric | Meaning |
|---|---|---|---|
| PWM | `pwm` | `fan2go_fan_pwm` | The PWM value the fan reported when fan2go read it last: a *raw* value (after the `pwmMap`), 0-255. `null` (no metric) if the fan can't report it |
| Target PWM | `targetPwm` | `fan2go_fan_target_pwm` | The PWM value fan2go last chose for the fan: a *target* value (before the `pwmMap`), 0-255, in the domain of `minPwm`, `startPwm`, `maxPwm`, the keys of `fanCurveData` and `fan2go_controller_kick_start_pwm`. `null` while fan2go doesn't control the fan |
| RPM | `rpm` | `fan2go_fan_rpm` | The RPM the fan reported when fan2go read it last (revolutions per minute). `null` without RPM sensor |
| RPM moving average | `rpmMovingAvg` | `fan2go_fan_rpm_moving_avg` | The moving average of the RPM (`rpmRollingWindowSize`), in revolutions per minute, which the controller uses (stall detection, analysis). `null` without RPM sensor |
| Sensor value | `value` | `fan2go_sensor_value` | The moving average of the sensor's readings (`tempRollingWindowSize`), the value the curves use, in millidegrees Celsius (`46000` is 46 °C; `file` and `cmd` sensors report this unit too). The single readings aren't exposed. `null` before the first successful reading |
| Curve value | `value` | `fan2go_curve_value` | The result of the curve's last successful evaluation, 0-255 in curve units (`255` is 100 %), before the scaling to the `minPwm`..`maxPwm` of a fan |

Raw and target PWM values are the same for a fan whose `pwmMap` is the identity, and differ otherwise (see
[fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)). `null` means that the item doesn't have the
value (not supported, or not known yet); `0` is a value (e.g. a stopped fan). Enum values (controller states,
warning codes, metric label values) are camelCase, like the enum values of the config. Durations are integer
nanoseconds, points in time RFC 3339.

## Known limitations and open questions

- **The event stream has no resume.** A reconnect (e.g. after a config reload) always starts with a full snapshot;
  `Last-Event-ID` is ignored. A config reload ends all streams and starts a new, empty history.
- **The history of the event stream has gaps.** The daemon only records while a stream client is connected, so the
  `history` event only covers the times some client was connected in the last 15 minutes of the current config.
- **No metrics for failed fan RPM reads or PWM writes.**
- **The REST bodies of sensors and curves follow the internal structures**, so refactorings can change fields that
  [API](../reference/api.md) doesn't document.
