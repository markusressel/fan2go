# Speed curves

A speed curve turns one or more sensor values into a target speed for the fans that use it. fan2go has four curve
types (`linear`, `staircase`, `pid` and `function`). They all produce a value in `0..255`. A central curve evaluator
evaluates every curve once per cycle, and the fan controllers read the stored results. The code lives in
`internal/curves` (curve types and `CurveEvaluator`), `internal/configuration/curves.go` (config types),
`internal/configuration/config.go` (step parsing), `internal/configuration/validation.go` (validation) and
`internal/factory.go` / `internal/daemon.go` (wiring and lifecycle).

This document covers the curves only. What a fan controller does with a curve value (smoothing with a time constant,
ramps and a deadband, or the `pid` control algorithm) is described in [control-algorithms.md](control-algorithms.md). How sensors are polled and
averaged is described in [sensors.md](sensors.md).

## How it works

```
 sensor monitors (one goroutine per sensor, every tempSensorPollingRate)
   | record last raw reading + moving average
   v
 sensors.Sensor  <-- read only, never polled by curves
   |
   | CurveEvaluator.RunCycle(), every fanController.adjustmentTickRate
   |   for each curve in dependency order:
   |     linear / staircase: staleness check, then moving average
   |     pid:                staleness check, then last raw reading (steps only on a new reading)
   |     function:           CurrentResult() of its sub-curves
   |   store CurveResult{Value, Err, EvaluatedAt} in the curve
   |   notify subscribers
   v
 fan controllers (one per fan): read curve.CurrentResult()
   Err == nil -> control algorithm -> PWM mapping -> fan
   Err != nil -> onSensorFailure (max | restore)
 REST API (/curve), Prometheus collector: read the stored value
```

Main types:

- `SpeedCurve` (`internal/curves/curve.go`): `GetId`, `Evaluate`, `CurrentValue`, `CurrentResult`.
- `CurveResult`: `Value` (in `0..255`), `Err` (nil on success), `EvaluatedAt` (zero before the first evaluation).
  Before the first evaluation, `Err` is `ErrCurveNotEvaluated`.
- `LinearSpeedCurve`, `StaircaseSpeedCurve`, `PidSpeedCurve`, `FunctionSpeedCurve`: one type per curve type.
  `NewSpeedCurve` picks the type from the config block that is set.
- `CurveEvaluator` (`internal/curves/evaluator.go`): evaluates all curves once per cycle and notifies subscribers.
- `RegistryReader`: the curves look up sensors and sub-curves by id through the registry. `Registry.RegisterCurve`
  binds the registry to each curve (`BindRegistry`).

Timing: the evaluator ticks at `fanController.adjustmentTickRate` (default `200ms`). It runs one cycle right away
when it starts. After each cycle it sends a notification to every subscriber. Each fan controller subscribes
(`SetCurveCycles`) and updates its fan once per notification.

## Curve types

### Value range and units

- Curve values are `float64` in `0..255`. `0` means "fan off" (unless `neverStop`), `255` means full speed. The fan
  controller maps `1..255` to the fan's `minPwm..maxPwm` (unless `useUnscaledCurveValues: true`). See
  [fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value) for the mapping.
- Step values in `linear` and `staircase` curves are strings in the config: a plain number (`0..255`) or a percent
  value (`0%..100%`). `transformCurveSteps` converts them when the config is loaded: values below `1%` become `0`,
  `1%..100%` map linearly to `1..255` (`(p-1)*254/99+1`). Values outside the range, `NaN` and `Inf` are rejected.
- Temperatures in the config (`min`, `max`, step keys, `setPoint`) are in degrees. Sensor values are in
  millidegrees, so the curves divide sensor values by 1000. Step keys and `min`/`max` are integers, `setPoint` is a
  float.

### Linear

`LinearSpeedCurve` uses the sensor's moving average.

- With `steps`: piecewise linear interpolation between the steps (`util.CalculateInterpolatedCurveValue`). Below the
  lowest step the curve returns the lowest step's value, above the highest step the highest step's value.
- Without `steps`: `min` maps to `0`, `max` maps to `255`, linear in between. At or above `max` the value is `255`,
  at or below `min` it is `0`.
- If both `steps` and `min`/`max` are set, `steps` wins, and validation warns that `min`/`max` are ignored.
- Without `steps`, validation requires `min < max`. A curve with neither (both `0`) is rejected ("linear curve needs
  either steps or min and max"). Before 1.0.0 such a curve returned `255` for every temperature at or above 0 °C.
- `hysteresis.down` (degrees, default `0` = off) delays and offsets a falling temperature, see "Temperature
  hysteresis on linear curves" below.

### Staircase

`StaircaseSpeedCurve` (#486) uses the sensor's moving average and does not interpolate. It picks the highest step
whose temperature is at or below the average and returns that step's value. Below the lowest step it returns `0`.
It keeps the temperature of the selected step in `LastTemp`. The REST API shows it as `lastTemp`, and omits it
before the first evaluation and while the temperature is below the lowest step (internally `math.MinInt`).

`hysteresis.down` delays a step down: the curve only moves to a lower step once the temperature has fallen
`down` degrees below the temperature of the current step (`LastTemp`), i.e. at `LastTemp - down` or lower. The
comparison uses the moving average as a float. Moving up has no hysteresis. `down` is a float like
`linear.hysteresis.down` and must be `>= 0` (before 1.0.0 it was a truncated integer, and a negative value turned the
hysteresis off).

### PID

`PidSpeedCurve` runs a PID loop (`util.PidLoop`) with output range `0..255`, anti-windup on, anti-winddown off. The
integral is clamped so the I term stays within the output range (#529). The error is `setPoint - temperature`, so a
cooling curve needs negative gains (the [example](../configuration/curves.md#pid) uses `p: -0.05`).

The PID curve is not the same as `controlAlgorithm: pid` of a fan, although both use `util.PidLoop`. The PID curve is
a feedback loop on a sensor with a `setPoint`. The `pid` control algorithm feeds its own previous output back and
only smooths the curve value (see [control-algorithms.md](control-algorithms.md)).

Unlike the other types, it uses the sensor's last raw reading, not the moving average. It only steps when a new
reading has arrived since its last step, and uses the time between the two readings as `dt` (`PidLoop.LoopAt`).
The first step returns the P term only.

### Function

`FunctionSpeedCurve` combines the results of two or more other curves (`curves:`) with one of these functions:

| `type`       | Result                                                    |
|--------------|-----------------------------------------------------------|
| `minimum`    | smallest value                                            |
| `maximum`    | largest value                                             |
| `average`    | arithmetic mean                                           |
| `delta`      | largest minus smallest value                              |
| `sum`        | sum, capped at `255` (#194)                               |
| `difference` | first value minus all others, floored at `0` (#194)       |

A function curve doesn't evaluate its sub-curves. It reads their stored results from the current cycle.
Function curves can reference other function curves.

## Design decisions

### One central evaluator, every curve once per cycle

**Decision**: a single `CurveEvaluator` goroutine evaluates every configured curve exactly once per cycle, in
dependency order, including curves no fan uses. Fan controllers, the REST API and the Prometheus collector only read
the stored result (`CurrentResult`, `CurrentValue`, `MarshalJSON`). In the daemon, nothing else calls `Evaluate`.

**Why**: before #553, each fan controller evaluated its own curve from its own goroutine and ticker. A curve shared
between fans (directly or through a `function` curve) was evaluated several times per cycle, concurrently. This was a
data race on curve state (the staircase curve's `LastTemp`, reached through a `function` curve), it let fans that
share a curve act on values from different moments, and it advanced a shared PID curve more often than intended.
Curves that no fan used had no live value in the API.

**Who benefits**: users who share curves between fans (all of them now see the same value in the same cycle),
users of `pid` curves shared between fans (the loop advances once per cycle, not once per fan), people who monitor
fan2go through the REST API or Prometheus (live values for all curves), and maintainers (one writer per curve, no
data race).

**Alternatives considered**: an event-driven sensor -> curve -> fan pipeline and per-fan tick rates were listed as
out of scope in #553. Keeping per-controller evaluation with more locking would not fix the "different moments"
problem or the repeated PID steps.

**Trade-offs**:

- Unused curves cost CPU every cycle (small).
- All fans share one rate, `fanController.adjustmentTickRate`. There is no per-fan or per-curve rate.
- A fan's update can shift by up to one cycle compared to before #553.

### Dependency order, checked twice

**Decision**: `evaluationOrder` sorts the curves topologically, so the sub-curves of a `function` curve come first.
Curves without a dependency between them are sorted by id, so the order is deterministic. An unknown reference, a
duplicate id or a cycle makes `NewCurveEvaluator` fail.

**Why**: a function curve reads the results of its sub-curves from the same cycle, so they must be evaluated first.
Config validation (`validateCurves`) already rejects self-references, unknown ids and cycles (Tarjan's algorithm).
The evaluator's check is a safety net, so a bug elsewhere ends in an error instead of an endless recursion.

**Who benefits**: users with nested `function` curves (results are never one cycle behind), maintainers
(deterministic order makes tests reproducible).

**Trade-offs**: the cycle check exists in two places with different algorithms.

### Notification instead of a second ticker

**Decision**: after each cycle the evaluator sends to one buffered channel (size 1) per subscriber. If the
subscriber hasn't received the previous notification yet, the new one is dropped. A fan controller with a
subscription has no ticker of its own. At startup, it waits for the first cycle if its curve hasn't been evaluated
yet (`ErrCurveNotEvaluated`), instead of treating that as a failure.

**Why**: a fan controller should act right after the curves have been evaluated, on the values of that cycle. A slow
controller (e.g. one that waits for a slow PWM write) must not block the evaluator or the other fans. Without the
startup wait, a controller that started before the first cycle would set its fan to `maxPwm` (then the default
`onSensorFailure: max`) and notify a sensor failure (#553).

**Who benefits**: everyone: all fans see the same cycle, and one stuck fan doesn't delay the others.

**Trade-offs**: a slow controller skips cycles instead of catching up. That is intended: it always acts on the
latest result. The control algorithm still runs once per update; its time-based options use the time between two
updates, so they don't depend on how many cycles were skipped.

### Curves never read sensors

**Decision**: curves don't call `GetValue` on sensors. They use what the sensor monitors recorded: the moving
average and the last successful raw reading with its time (`getSensorReading`, `sensors.FreshReading`). See
[sensors.md](sensors.md).

**Why**: before #551 the PID curve read the sensor synchronously. One failed read (a cmd sensor timeout, an NVML
error) stopped the fan controller for good. Reading hardware from the evaluator would also let one slow sensor (e.g.
a `cmd` sensor) delay every curve and every fan.

**Who benefits**: users with slow or flaky sensors (cmd, nvidia, disk). A cycle never waits for hardware.

**Trade-offs**: a curve value can be up to one `tempSensorPollingRate` old, plus up to one cycle.

### Moving average for linear and staircase, raw reading for PID

**Decision**: `linear` and `staircase` curves use the sensor's moving average. `pid` curves use the last raw reading,
and step only when a new reading has arrived, with the time between readings as `dt`.

**Why**: the moving average smooths noise, which keeps fans from reacting to every spike. A PID loop has its own
dynamics: smoothing its input adds lag that the gains would have to compensate, and [Curves](../configuration/curves.md#pid) describes the PID
curve as working on the raw signal, so existing tunings stay valid (#551). Stepping only on new readings means
evaluating the curve more often than the sensor is polled doesn't distort the I and D terms. Using the reading time
as `dt` keeps the I and D terms correct when cycles and readings don't line up.

**Who benefits**: users who tune PID curves: the result depends on the sensor data, not on how often fan2go
evaluates the curve or how many fans use it.

**Trade-offs**:

- If the sensor is polled faster than the evaluator ticks, the PID curve skips the readings in between. It always
  uses the latest one.
- The loop steps at most once per cycle, so its effective sample interval is about
  `max(tempSensorPollingRate, adjustmentTickRate)`. Like any discrete PID loop, its response (overshoot, stability)
  depends on that interval: changing either rate can require retuning the gains.
- `tempRollingWindowSize` has no effect on PID curves. This is easy to miss.
- A fan that uses a `pid` curve with the default control algorithm (`direct` with a time constant of 2 s) or the
  `pid` control algorithm gets a smoothing filter behind the PID loop, which adds lag to the feedback loop.
  `controlAlgorithm: direct` without options avoids that.

### Failure propagation: sensor stale -> curve error -> onSensorFailure

**Decision**: a curve fails when:

- its sensor is stale (no successful reading within `sensorStaleTimeout`, or none at all); the error wraps
  `sensors.ErrSensorStale`;
- the sensor or a sub-curve doesn't exist;
- the evaluation panics (see [Panics are contained per curve](#panics-are-contained-per-curve));
- its sensor value or its result is NaN or infinite; the error wraps `util.ErrNotFinite`. These checks are a safety
  net: the sensor monitor never records such a value (see [sensors.md](sensors.md)). `getSensorReading` checks the
  last reading and the moving average, and every curve type stores a non-finite result as an error
  (`checkFiniteResult` in `storeResult`). A PID curve whose loop returns a non-finite value also resets its loop and
  forgets the reading it stepped with, so an evaluation with the same reading (curves are evaluated more often than
  sensors are read) steps the loop again and fails again, instead of returning the previous value. The config
  validation rejects non-finite `pid.setPoint`, `pid.p`, `pid.i` and `pid.d`;
- it is a `function` curve and **any** of its sub-curves failed in this cycle, for every function type, including
  `minimum`.

On error, the curve keeps its last successful value, but stores the error. The fan controller doesn't use the value
then. It applies the fan's `onSensorFailure` action and tries again on the next cycle. What `restore` (the default)
and `max` do, and how a fan recovers, is described in
[Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request).

**Why**: before #551 the behaviour depended on the sensor and curve type, and none of it was fail-safe: linear and
staircase curves used the last average forever, a file sensor error counted as 0 °C, a PID curve stopped its
controller. A NaN sensor value made the linear and PID curves return NaN without an error, and the staircase curve
the value of no step (0). Failing the whole function curve is deliberate: a `maximum` over two sensors must not silently ignore the
one that can't be read (comment in `FunctionSpeedCurve.evaluate`).

**Who benefits**: safety. A broken or vanished sensor never leaves a fan at a value from a curve that can't be
evaluated anymore: the fan's `onSensorFailure` action takes over.

**Alternatives considered**: ignoring failed sub-curves in function curves (rejected, see above); keeping the last
value (the old behaviour, not fail-safe).

**Trade-offs**:

- One flaky sensor in a function curve applies `onSensorFailure` to every fan that uses that function curve.
- Keeping the last value on error means `CurrentValue()` reports a stale value without saying so. The REST API shows
  the `error` field next to `value`. The Prometheus collector reads `CurrentResult()`: it exports
  `fan2go_curve_failing` (1 while the last evaluation failed) and omits `fan2go_curve_value` then, so a dashboard
  doesn't show the old value while the fans run at max.
- Recovery has no hysteresis on the curve side. The fan controller has one for `onSensorFailure: restore`, not for
  `max` (see
  [Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request)).

### Panics are contained per curve

**Decision**: `CurveEvaluator.evaluate` recovers a panic in one curve, logs it with a stack trace and stores it as
that curve's error (`resultStore.storeResult`). The other curves are still evaluated. If the evaluator itself panics
outside a curve, `startCurveEvaluator` (`internal/daemon.go`) restarts it after one second.

**Why**: the fan controllers only update their fans on evaluator cycles. Without the restart, a dead evaluator would
freeze all fans at their last speed. With it, the fans pause for about one second. With the panic stored as a curve error, the affected fans go to their `onSensorFailure` action.

**Who benefits**: safety, and people running fan2go headless, where nobody notices a crashed goroutine.

### Each curve type keeps its own state; reload starts over

**Decision**: curve state (`Value`, `LastTemp`, the PID loop) lives in the curve object, guarded by the curve's own
mutex. A config reload (`SIGHUP` or a change to the config file) stops the evaluator after the fan controllers,
builds new sensors, curves and a new evaluator (`applyConfiguration`), and starts them. The new config is read and
validated first, while the old workers keep running; an invalid config changes nothing. A valid one stops all old
workers, and the fan controllers hand their fans back like on exit. If creating the new objects fails, fan2go
restarts the old sensors, curves, evaluator and fan controllers. The curve state is kept then, but the fans are
handed back and taken over again like on a restart. See [daemon.md](daemon.md#config-reload).

**Why**: per-curve locks let the REST API and Prometheus read concurrently without blocking each other. Building
everything new on reload is simple and avoids mixing old and new configuration.

**Trade-offs**: after a successful reload, every curve starts from scratch: a PID curve loses its integral (first
step is P only), a staircase or linear curve forgets its hysteresis state, and curves report `ErrCurveNotEvaluated` until the
first cycle (the controllers wait for it). This also happens for curves whose config didn't change.

### PID curve continues after a stale period

**Decision**: if the time between the reading of the last step and the new reading is longer than
`sensorStaleTimeout`, the PID curve counts that time as `max(1s, tempSensorPollingRate)`: it uses that as `dt` of the
step (`PidLoop.ResumeAtMeasured`) and keeps its integral, like the `pid` control algorithm does for a gap (see
[The `pid` algorithm doesn't integrate over a gap](control-algorithms.md#the-pid-algorithm-doesnt-integrate-over-a-gap)).

**Why**: applying the whole outage as one large `dt` would make the I term jump (#551). Starting over instead (an
earlier fix for #551) threw the integral away: the first step was P only. A cooling curve that held a high speed
through its I term then dropped to the P term (e.g. `0.5` with the example gains of [Curves](../configuration/curves.md#pid), 10 °C above the `setPoint`),
which stops a fan without `neverStop` while the system is hot, and built up again only slowly with a small `i`.

**Alternatives considered**: resetting the loop (see above, unsafe for a hot system); holding the last output without a
step (the loop wouldn't react to a temperature change during the outage until the next reading).

The step after the outage has no D term: `ResumeAtMeasured` also sets the new reading as the last measured value, so
a temperature change during the outage doesn't count as a change within `max(1s, ...)` (a derivative kick with a
large `d`). The `pid` control algorithm uses `ResumeAt`, which keeps the last measured value: it measures its own
output, and a slow fan runs every cycle as a gap, so its D term has to keep working there.

**Trade-offs**: the P and I terms react to the new temperature at once, the D term only from the next reading on.
During the outage the fan ran its `onSensorFailure` action, so the fan comes from there; the control algorithm
smooths the way back to the curve value (see
[The control loop continues from the fan's speed](control-algorithms.md#the-control-loop-continues-from-the-fans-speed-after-a-curve-failure)).

### Percent values for steps

**Decision**: step values accept a plain number (`0..255`) or a percent value. `0%` is `0` (off), `1%` is `1`
(minimum speed, mapped to `minPwm`), `100%` is `255` (#390).

**Why**: `0..255` was confusing for users who think in percent (#387). Keeping `1%` equal to `1` keeps the meaning
"lowest running speed" of value `1` in the PWM mapping.

**Trade-offs**: percent values are converted when the config is loaded. The REST API shows the converted `0..255`
values, not the original strings.

### Staircase as a separate type with step-down hysteresis

**Decision**: the staircase curve holds a fixed speed per temperature range and only steps down after the
temperature has fallen `hysteresis.down` degrees below the current step (#486).

**Why**: a fan that turns on at one temperature and off at another, without ramping up and down on small changes
(#444). A linear curve with smoothing still follows every change.

**Who benefits**: users who care about noise more than about the exact temperature.

**Trade-offs**: no hysteresis for stepping up. The hysteresis compares against the temperature of the current step,
not against the temperature at which the step was entered. Since 1.0.0 it compares without truncating the temperature
to whole degrees, so it steps down at exactly `down` (step 50, `down: 5`: at 45 °C). Before, the truncation made it
step down after a drop of up to one degree less than `down` (at 45.9 °C). Below 0 °C the truncation went towards 0,
i.e. up, so a staircase with negative step temperatures (e.g. a `cmd` sensor that reports something other than a
temperature) may now step down up to one unit earlier.

### Temperature hysteresis on linear curves

**Decision**: `linear.hysteresis.down` (degrees, a float, default `0` = off) evaluates the curve at an effective
temperature instead of the measured one (`LinearSpeedCurve.applyHysteresis`, a backlash on the temperature):

- The first evaluation, and a temperature above the last effective one: the measured temperature.
- A falling temperature: the last effective temperature, until the measured one is more than `down` below it. From
  then on `measured + down`, so the curve value follows the falling temperature `down` degrees later.

The key is the same as `staircase.hysteresis.down`. Like all temperatures in curve configs, `down` is in sensor
units / 1000, i.e. °C for temperature sensors that report millidegrees (also `cmd` and `file` sensors). The
comparison uses the moving average in millidegrees as a
float, without truncation. The effective temperature is kept across a failed evaluation (the next valid reading
continues from it) and starts over on reload. It applies to both forms of the curve (`steps` and `min`/`max`).

**Why**: the most common complaint about fan curves is fans that rev up and down while the temperature hovers on a
steep section of the curve. Nearly all fan control tools answer this with a hysteresis in degrees on the curve,
often only for a falling temperature. The control algorithm's deadband works on the output and can't know the
temperature.

**Who benefits**: users with a linear curve and a noisy or bursty sensor (for example CPU package temperatures).

**Alternatives considered**: holding the value and then jumping to the curve value once the temperature fell by
`down` (like the staircase curve). On a linear curve that turns a smooth decrease into steps of `down` degrees,
which are audible; the backlash decreases continuously.

**Trade-offs**: after a fall the fan runs as if it were `down` degrees warmer, until the temperature rises again.
A temperature above the last effective one is followed at once (cooling is never delayed); a smaller rise after a
fall stays within the band.

## Adding a curve type

A new curve type touches these places (names as in `internal/curves` and `internal/configuration`):

1. A config block in `CurveConfig` (`internal/configuration/curves.go`), next to `Linear`, `Staircase`, `PID` and
   `Function`. Steps with percent values are converted in `applyTransformations` (`internal/configuration/config.go`,
   with `transformCurveSteps`).
2. Validation in `validateCurves` (`internal/configuration/validation.go`): count the block in the "exactly one curve
   type" check, and validate its fields (finite values, references). A curve that references other curves adds them
   to the dependency graph there, so the cycle check covers it, and to `isCurveConfigInUse`, so the curves it uses
   don't count as unused.
3. A curve type in `internal/curves` that implements `SpeedCurve` (`GetId`, `Evaluate`, `CurrentValue`,
   `CurrentResult`) and guards its state with its own mutex.
4. `storeResult(value, err, now)` (the `resultStore` interface): store the value only without an error, pass it
   through `checkFiniteResult`, and keep the last good value on error. `Evaluate` ends with it, and the evaluator
   calls it to store a panic as the curve's error.
5. `BindRegistry(RegistryReader)`: `Registry.RegisterCurve` calls it, so the curve can look up its sensors and
   sub-curves. Read sensors through `getSensorReading` (staleness and non-finite checks), never with `GetValue`.
6. Optional `dependencies() []string`, if the curve reads other curves: `evaluationOrder` evaluates them first.
7. Optional `SetClock(util.Clock)`, so tests can drive the staleness check (`CurveEvaluator.SetClock` passes it on).
8. `MarshalJSON` in `internal/curves/json.go`, for the REST API, taken from a snapshot under the curve's lock.
9. A case in `NewSpeedCurve` (`internal/curves/curve.go`) that builds the type from its config block.
10. Optionally the drawing in `cmd/curve/list.go`, the config docs ([Curves](../configuration/curves.md)) and this
    page.

## Configuration

Curve definitions (under `curves:`):

| Key                              | Default | Notes                                                                  |
|----------------------------------|---------|------------------------------------------------------------------------|
| `id`                             | -       | Required, unique.                                                      |
| `linear.sensor`                  | -       | Required, must reference a sensor.                                     |
| `linear.min`, `linear.max`       | `0`     | Degrees, integers. Used only without `steps`, then `min < max`.        |
| `linear.steps`                   | -       | Map degrees -> `0..255` or `0%..100%`.                                 |
| `linear.hysteresis.down`         | `0`     | Degrees, float, must be `>= 0`. `0` = off.                             |
| `staircase.sensor`               | -       | Required.                                                              |
| `staircase.steps`                | -       | Required, same format as `linear.steps`.                               |
| `staircase.hysteresis.down`      | `0`     | Degrees, float, must be `>= 0`. `0` = off.                             |
| `pid.sensor`                     | -       | Required.                                                              |
| `pid.setPoint`                   | `0`     | Degrees, must be finite.                                               |
| `pid.p`, `pid.i`, `pid.d`        | `0`     | Must be finite, not all three `0`. Negative gains cool; all positive: warning. |
| `function.type`                  | -       | `minimum`, `maximum`, `average`, `delta`, `sum`, `difference`.         |
| `function.curves`                | -       | At least 2 curve ids, no self-reference, no cycles.                    |

Exactly one of `linear`, `staircase`, `pid`, `function` must be set per curve. An unused curve logs a warning.

Related global and fan options:

| Key                               | Default                                     | Effect on curves                             |
|-----------------------------------|---------------------------------------------|----------------------------------------------|
| `fanController.adjustmentTickRate`| `200ms`                                     | Rate of the curve evaluator cycle.           |
| `tempSensorPollingRate`           | `200ms`                                     | How often new readings arrive.               |
| `tempRollingWindowSize`           | `10`                                        | Smoothing of the average (linear, staircase).|
| `sensorStaleTimeout`              | `max(10s, 10 x tempSensorPollingRate)`      | When a curve fails because of a stale sensor.|
| fan `onSensorFailure`             | `restore`                                   | What a fan does while its curve fails, see [Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request). |
| fan `useUnscaledCurveValues`      | `false`                                     | Use curve values as raw PWM values.          |

## Known limitations and open questions

- Positive PID gains are accepted with a warning (heating use cases). With them, the fan speeds up when the
  temperature is below `setPoint`.
- `fan2go curve list` draws no graph for `min`/`max` linear curves.
- One tick rate for all curves and fans. A per-fan or event-driven pipeline was left out of #553.
- A reload resets all curve state, even for unchanged curves.
- A flapping sensor (stale, fresh, stale) notifies on every flap with `onSensorFailure: max`, and keeps a fan
  handed back with `restore` (see
  [Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request)).
- Open question: should a `function` curve of type `maximum` keep working with the remaining sub-curves, or fall
  back to `255` for the failed one, instead of failing as a whole? The current choice favours safety.
