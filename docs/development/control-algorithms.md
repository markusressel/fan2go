# Control algorithms

A control algorithm decides how a fan moves from its current PWM value to the value its curve asks for. fan2go
offers two: `direct` (apply the curve value, optionally smoothed by a time constant, ramp rates and a deadband) and
`pid` (smooth the curve value with a PID loop). The default is `direct` with `timeConstant: 2s` and `deadband: 1%`.
The algorithms live in `internal/control_loop` (`DirectControlLoop`, `PidControlLoop`), the PID math in
`internal/util/pid.go` (`PidLoop`), the default in `internal/configuration/fans.go`
(`DefaultControlAlgorithmConfig`, `FanConfig.GetControlAlgorithm`), and the selection in `internal/factory.go`
(`createControlLoop`).

On this page:

- [How it works](#how-it-works): where the algorithm sits in the update of a fan, the interface, and what
  [`direct`](#direct) and [`pid`](#pid) compute.
- [The default: `direct`](#the-default-direct): why it is the default, its time-based options, percentages, no gap
  rule.
- [The `pid` algorithm](#the-pid-algorithm): a smoothing filter, its defaults and cycle-rate dependence, the
  stability check, omitted gains, the bumpless start, the gap rule.
- [Rules for both algorithms](#rules-for-both-algorithms): non-finite values, clamping, curve failures.
- [History: removed keys](#history-removed-keys): `controlLoop` and `maxPwmChangePerCycle`.
- [Configuration](#configuration) and [Known limitations](#known-limitations-and-open-questions).

## How it works

Every cycle (`fanController.adjustmentTickRate`, default `200ms`) the curve evaluator evaluates all curves once and
notifies each fan controller (see [curves.md](curves.md)). The fan controller then runs `UpdateFanSpeed` (see
[fan-controller.md](fan-controller.md) for everything after the control algorithm):

```
curve evaluator (every adjustmentTickRate)
        |
        v  curve.CurrentResult()
DefaultFanController.calculateTargetSpeed
        |  result.Err != nil  --> handleCurveFailure (onSensorFailure), control loop NOT cycled
        |  recovering from max --> controlLoop.Preset(255, or the fail-safe speed if unscaled); from restore --> controlLoop.Reset()
        |
        v  controlLoop.Cycle(now, curveValue)   [0..255] in, [0..255] out
DefaultFanController.UpdateFanSpeed
        |  scale [1..255] to [minPwm..maxPwm], neverStop, stall check
        v
setTargetPwm --> pwmMap --> fan.SetPwm
```

The control algorithm works in the curve value space `[0..255]`. It runs before the value is scaled to the fan's
`minPwm`..`maxPwm` range and before `neverStop` and the `pwmMap` are applied. It never sees the fan's RPM or the PWM
value read back from the hardware.

The interface (`internal/control_loop/common.go`):

```go
type ControlLoop interface {
	Cycle(now time.Time, target float64) float64
	Reset()
	Preset(value float64)
}
```

- `Cycle` advances the loop. `now` comes from the fan controller's clock (`getClock().Now()`), so a fake clock in
  tests drives the controller and its algorithm together.
- `Reset` makes the next `Cycle` start at its target, like the first cycle of a new instance.
- `Preset(value)` makes the next `Cycle` continue from `value` (clamped to `[0..255]`) instead of the last output.
  The fan controller uses it when it set the fan without the loop (see
  [The control loop continues from the fan's speed](#the-control-loop-continues-from-the-fans-speed-after-a-curve-failure)).

Each fan controller owns one `ControlLoop` instance, used only by its update loop (not safe for concurrent use).
A new instance is created on every start and every successful config reload, so all algorithm state starts over
then. If a reload fails after the old controllers were stopped (an error while creating the new objects; an invalid
config doesn't stop them), fan2go restarts the old fan controllers with their old `ControlLoop` instances, and `Run`
resets them first (`ControlLoop.Reset`), so the state starts over as well (see
[Reload rebuilds everything](fan-controller.md#reload-rebuilds-everything) for the other state that is reset then).

### Direct

`DirectControlLoop.Cycle(now, target)` clamps the target to `[0..255]` and then:

- First cycle (and the first cycle after `Reset`): return the target. The low-pass state starts there too.
- `Preset(value)` sets the output and the low-pass state to `value` and makes the next cycle count as no time.
  On that cycle, a time constant keeps the output at `value`, and so does a ramp in the direction of the target
  (`rampDown` for a target below `value`, `rampUp` for one above it). Smoothing continues from `value`. Without
  these, the next cycle applies its target.
- Later cycles, with `dt` = the time since the last cycle (`0` if the clock went backwards):
  1. **Low-pass** (`timeConstant` τ > 0): `filtered += (1 - exp(-dt/τ)) * (target - filtered)`, then
     `filtered = target` once they are less than `0.5` apart. Without a time constant, `filtered = target`.
  2. **Deadband** (`deadband` > 0): if `|filtered - output| < deadband`, the output doesn't change. Except when the
     new value is `0` or `255`, or when it is on the other side of `1` than the output (below `1`, a fan without
     `neverStop` stops, see [fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)).
  3. If moving to `filtered` would move the output away from the target, the output doesn't change.
  4. **Rate limit**: the output moves towards `filtered` by at most `rampUp x dt` upwards and `rampDown x dt`
     downwards (`0` = no limit).

Without options (explicit `controlAlgorithm: direct`), every cycle returns the clamped target.

### PID

`PidControlLoop.Cycle`:

- First cycle (and the first cycle after `Reset`): return the target, clamped to `[0..255]`, and call
  `PidLoop.PresetAt(now, target, target)`.
- First cycle after `Preset(value)`: the same with `value` instead of the target.
- A cycle after a gap, or before the last one (the clock went backwards): see
  [The `pid` algorithm doesn't integrate over a gap](#the-pid-algorithm-doesnt-integrate-over-a-gap).
- Other cycles: `PidLoop.LoopAt(now, target, measured)` with `measured = lastPidOutput`, the previous output of
  this same loop. The result (clamped to `[0..255]` by `PidLoop`) becomes the new `lastPidOutput`.

`PidLoop.LoopAt` computes, with `dt` the time since the last call (`now` from the controller's clock; with the
real clock a monotonic reading, so suspend doesn't count):

```
err      = target - measured
output   = p*err + i*integral - d*(measured - lastMeasured)/dt     (clamped to [0..255])
integral = integral + err*dt     (skipped while the output is saturated and err pushes further,
                                  then i*integral is clamped to [0..255])
```

If `dt <= 0`, the last output is returned unchanged.

## The default: `direct`

### `direct` with a time constant and a deadband is the default (1.0.0)

**Decision**: A fan without `controlAlgorithm` uses `direct` with `timeConstant: 2s` and `deadband: 1%` (2.55), no
ramps (`DefaultControlAlgorithmConfig`). An explicit `controlAlgorithm: direct` (string form, or `direct: {}`) is the
pure pass-through, as before. `direct:` without a value is rejected (see [Configuration](#configuration)).
`controlAlgorithm: pid` (string form) uses the default PID values.

**Why**: Before 1.0.0 the default was `pid`, kept since #267 for backwards compatibility. It is a filter with a time
constant of about 2.3 s at `200ms`, but it overshoots from a tick rate of about `700ms` and is unstable from about
`2.64s` (see [PID behaviour with the default values](#pid-behaviour-with-the-default-values-and-its-dependence-on-the-cycle-rate)).
A low-pass of 2 s feels the same at the default tick rate and doesn't depend on it. The deadband reduces the writes at
a steady temperature. 1.0.0 is a breaking release anyway, so the default changed there. Giving the options of
`direct` defaults instead would have changed explicit `direct` configs too, whose users chose "no smoothing".

**Who benefits**: Everyone who doesn't configure a control algorithm: the same feel at `200ms`, no overshoot at
slower tick rates, fewer writes.

**Trade-offs**:

- Breaking for configs without `controlAlgorithm`: the response is a first-order filter instead of PID's
  second-order one (it settles a step of 150 to within 2 units in about 9 s, before about 10 s at `200ms`), and the
  output stays within 1 % of the curve value instead of reaching it exactly. `controlAlgorithm: pid` restores the
  old behaviour.
- The string form `direct` and the omitted case behave differently.
  [How it works](../how-it-works.md#direct-control-algorithm) and the example config say so.
- No per-hardware defaults.

### Smoothing is a set of options of `direct`, based on time

**Decision**: `direct` has optional stages, all off unless configured: a first-order low-pass filter
(`timeConstant`), a deadband on the output (`deadband`) and ramp rates per second (`rampUp`, `rampDown`). They use
the time between two cycles (`now` from the fan controller's clock), not the number of cycles. There is no separate
smoothing algorithm.

**Why**: The `pid` algorithm and the removed `maxPwmChangePerCycle` depend on `adjustmentTickRate` (see
[PID behaviour with the default values](#pid-behaviour-with-the-default-values-and-its-dependence-on-the-cycle-rate)
and [`maxPwmChangePerCycle` is removed](#maxpwmchangepercycle-is-removed-100)). Users raise the tick rate to save
CPU wakeups and then get overshoot, or ramps that are five times slower. Other fan control tools model smoothing as
modifiers applied to the curve value: a rate limit per second, often separate for up and down, and sometimes a
minimum step. `direct` with all stages off is the plain pass-through, so one algorithm with options avoids two names
for the same thing.

- The low-pass is discretized exactly (`1 - exp(-dt/τ)`), so the output after a given time is the same at every
  tick rate and for irregular cycles (coalesced evaluator notifications, slow fans). It can't overshoot.
- The deadband is what cuts the number of writes at a steady, noisy temperature: in a simulation (curve
  `40..80 °C`, temperature noise `σ = 0.5 °C`, `200ms` ticks), the low-pass alone writes about as often as `pid`
  (≈10 per minute), with a deadband of 1 to 2 units ≈3 to 0.4 per minute.
- The ramps give "fast up, slow down", the most common wish in other tools. They are per second.

**Who benefits**: Everyone on the default algorithm (no tick-rate dependence), users who want a slower decrease,
users of fans without PWM readback (every output change is a write).

**Trade-offs**:

- The deadband leaves a steady offset of less than `deadband` from the curve value (with the default 1 %, below
  what can be heard). Fan off (`0`), full speed (`255`), and starting or stopping a fan are never held back.
  CoolerControl also releases a held value after 30 s; fan2go doesn't, because the offset is bounded and the
  exceptions cover the cases where it matters.
- The deadband compares the filtered value with the output, not the ramp step, so a ramp that moves less than the
  deadband per cycle still moves. While the filtered value drifts slowly (the end of a low-pass), the output moves
  in steps of about `deadband`.
- All values are in curve units (`[0..255]`), before the scaling to `minPwm`..`maxPwm`. A deadband of 1 % is less
  than 1 % of the fan's PWM range if that range is narrower. With `useUnscaledCurveValues`, curve units are PWM values
  before the `pwmMap`.
- The output never moves away from the target. Without this rule, a slow ramp and a low-pass that lags behind a
  target that reversed would keep the fan decreasing for a moment after the curve went up again.

### Percentages of rates and deadbands are linear

**Decision**: `rampUp`, `rampDown` and `deadband` take a plain number (curve units, per second for the ramps) or a
percentage of the curve value range: `"N%"` is `N x 2.55` (`configuration.CurveUnits`).

**Why**: Curve steps map `1%` to `1` (the minimum speed) and then interpolate to `100%` = `255`. That offset is
right for an absolute speed, but wrong for a difference or a rate: `10%` per second must be a tenth of the range.

### `direct` uses the real time between two cycles, without a gap rule

**Decision**: The time-based stages of `direct` use the real time since the last cycle as `dt`, however long it is.
A cycle before the last one (the clock went backwards) counts as no time.

**Why**: Unlike `pid` (see
[The `pid` algorithm doesn't integrate over a gap](#the-pid-algorithm-doesnt-integrate-over-a-gap)), a low-pass or a
rate limit can't saturate or oscillate with a large `dt`: after a long pause it moves at most to the target. The
pauses in which the fan was set without the loop are handled before: after a curve failure the loop is preset or
reset (see [Rules for both algorithms](#rules-for-both-algorithms)), and `Run` resets it on every (re)start. A fan
whose every update takes long (for example a slow `cmd` fan) is smoothed exactly as configured.

**Trade-offs**: After a pause without a preset or reset (for example a write that blocked for a long time), the
output can move by the whole pause's worth at once.

## The `pid` algorithm

### The `pid` algorithm is a smoothing filter, not a feedback loop on the fan

**Decision**: `PidControlLoop` feeds its own last output back as the measured value
(`floatMeasured := l.lastPidOutput`). It doesn't read the fan's RPM or PWM.

**Why**: The goal is to avoid abrupt speed changes when the curve value jumps (for example, a CPU temperature that
spikes for a second). With the measured value equal to the previous output, the loop is a discrete low-pass filter:
at steady state the output comes from the I term alone, and a change of the curve value is followed with a time
constant of about `1/i` seconds. [How it works](../how-it-works.md#pid-control-algorithm) describes it this way.

The quantity a fan controller could measure is RPM, but RPM and PWM are in different units, the relation between
them is non-linear and fan-specific, and many fans have no RPM sensor (`cmd` and `file` fans, some hwmon fans).
The code doesn't document why a filter was chosen over RPM feedback; these are the likely reasons.

**Who benefits**: Users of the `pid` algorithm (the default before 1.0.0): noisy or spiky sensors don't make the fans
audibly hunt. Users who want a real temperature feedback loop use a `pid` curve instead (see
[curves.md](curves.md#pid)). That curve measures a sensor, has a setpoint, and is unrelated to this control
algorithm. With a `pid` curve and the `pid` control algorithm (or the default algorithm, which has a time constant),
the filter adds its lag behind the curve's feedback loop.

**Alternatives considered**:

- Linear ramp (`direct` with `maxPwmChangePerCycle`, replaced by `rampUp`/`rampDown`). It was added in #267
  (issue #266) as a replacement for the PID approach, which at that time didn't reach its targets. Both were kept,
  and the user picks one per fan.
- A time-based low-pass (`direct` with `timeConstant`). Added for 1.0.0 and the default since then (see
  [the default](#direct-with-a-time-constant-and-a-deadband-is-the-default-100)).
- RPM feedback. Not implemented.

**Trade-offs**:

- The name "PID" suggests feedback on the fan. It is not. The loop can't correct a fan that runs faster or slower
  than expected.
- `p` and `d` have little effect with the default values; `i` sets the speed. This isn't obvious from the config.
- The filter behaviour depends on the cycle rate (next decision).

### PID behaviour with the default values, and its dependence on the cycle rate

**Decision**: The defaults are `p: 0.05`, `i: 0.4`, `d: 0.01` (`DefaultPidConfig` in
`internal/control_loop/pid.go`). `dt` is the measured time between two cycles, but the loop is advanced only once
per cycle, so the result depends on `adjustmentTickRate`.

**Why**: The values were chosen in #361 ("lower pids even more"). The reasoning behind the exact numbers isn't
documented. A simulation of the real `PidLoop` (step from 50 to 200, default values) gives:

| `adjustmentTickRate` | Behaviour |
|---|---|
| `100ms` - `500ms` | No overshoot. Time constant about 2.3 s at `200ms` (63% of a step after about 2.6 s, because the first cycle after a step only adds the P term). Within 2 PWM after about 10 s. |
| about `700ms` | Overshoot starts (very small at first). |
| `800ms` | Overshoot of about 1.5 PWM. |
| `1s` | Overshoot of about 12 PWM (peak 211.6 for a target of 200). |
| `2s` | Swings up to 255; takes about 50 s to settle. |
| about `2.64s` and slower | Unstable. The output oscillates between the limits and never settles. |

The reason is the discrete update: the I term changes the output by `i * dt * err` per cycle. Once `i * dt`
approaches 1, one cycle overcorrects. The D term acts as `d / dt` on the change of the loop's own output, so a large
`d` also causes overshoot (`d: 0.5` reaches 255 for a step to 200 at `200ms`).

**Who benefits**: Users on the default `200ms` cycle get a smooth, overshoot-free response.

**Trade-offs**: Users who raise `adjustmentTickRate` (for example, to reduce CPU wakeups) change the behaviour of
every fan that uses the `pid` algorithm. [How it works](../how-it-works.md#pid-control-algorithm) says to lower `i`
accordingly. Validation rejects unstable combinations and warns about overshoot (next decision).

### Validation computes the stability of the `pid` algorithm

**Decision** (maintainer decision): Validation rejects a `pid` algorithm whose gains are unstable with the
configured `adjustmentTickRate`, and warns if it overshoots a change of the curve value by more than 1 %
(`control_loop.AnalyzePidStability`, called by `validatePidControlAlgorithms` after the global timing checks). It
checks every fan that uses the `pid` algorithm: `controlAlgorithm.pid` and the string `pid`. Fans without
`controlAlgorithm` use `direct` (since 1.0.0) and are not checked. `i` must be `> 0`.

**Why**: The algorithm feeds its own output back, so inside `[0..255]` it is a linear discrete system that doesn't
depend on the fan. With the curve value `r`, the output `y`, the I term `u` and `T = adjustmentTickRate`:

```
y[k] = p*(r - y[k-1]) + u[k-1] - (d/T)*(y[k-1] - y[k-2])
u[k] = u[k-1] + i*T*(r - y[k-1])
```

The characteristic polynomial is `z³ + (p + d/T - 1)z² + (iT - p - 2d/T)z + d/T`. The loop is stable if all
roots are strictly inside the unit circle (checked with the Jury criterion). `P(1) = iT`, so `i <= 0` is never
stable: without an I term the output settles at `p / (1 + p)` of the curve value. The overshoot is measured on the
simulated step response from a settled state, which is what the bumpless start gives. With the default values the
loop is stable above about `21ms` and below about `2.64s`. Below that, `d/T` is too large (a pole below `-1`); above
that, `iT` is too large (complex poles outside the unit circle). Overshoot above 1 % starts just above `800ms`.

**Who benefits**: Users who change `adjustmentTickRate` or the gains learn about an oscillating config when it is
loaded, not from the fan noise.

**Trade-offs**:

- The model ignores the clamping to `[0..255]` and the anti-windup, which only matter once the output hits a limit.
- It assumes that a cycle takes exactly `adjustmentTickRate`. A fan whose every update takes longer than the gap
  threshold (e.g. a slow `cmd` fan) runs the loop at `max(1s, adjustmentTickRate)` instead (see
  [the gap rule](#the-pid-algorithm-doesnt-integrate-over-a-gap)). Validation therefore also checks that step
  (`control_loop.GapDt`), but only warns if the values are unstable there, because it only affects slow fans: for
  example, `p: 0.05, i: 1.25` is stable at `200ms` and unstable at `1s`.
- Configs that worked "well enough" with an oscillating fan are now rejected.
- The overshoot threshold of 1 % is a judgement call (about 2.5 PWM for a full-range step).

**Alternatives considered**: A rule of thumb like `i * adjustmentTickRate < 1`. It ignores `p` and `d`, and misses
the instability for small tick rates.

### Omitted PID gains take their defaults (1.0.0)

**Decision**: In the object form `controlAlgorithm: {pid: {...}}`, each omitted gain takes its default
(`DefaultPidControlAlgorithmConfig`, filled in by `pidControlAlgorithmDefaultsHookFunc` while the config is decoded).
A gain set to `0` stays `0`.

**Why**: Before 1.0.0 an omitted gain was `0`: `pid: {i: 0.5}` silently ran with `p: 0, d: 0`, and `pid: {p: 0.1}`
was rejected because `i` must be `> 0`. Users expect an omitted key to take the documented default, like the string
form `pid` does.

**Trade-offs**: A config that relied on an omitted `p` or `d` being `0` now gets the default (`0.05` or `0.01`).

- That changes the response, and the stability check runs with the filled-in values, so the result can change in
  both directions: with `adjustmentTickRate: 20ms`, `pid: {p: 0.05, i: 0.4}` was stable with `d: 0` and is rejected
  with `d: 0.01` (`d/T` too large); with `2.5s`, `pid: {i: 0.4}` was rejected with `p: 0, d: 0` and is stable (with a
  warning) with the defaults.
- The decode hook records the filled gains (`PidControlAlgorithmConfig.DefaultedGains`), and the stability error and
  warnings name them and how to keep the old behaviour (set them to `0`).
- The object form of `direct` is different on purpose: an omitted option there is off, like in the string form
  `direct`.

### The `pid` algorithm starts at the curve value (#552)

**Decision**: The first `Cycle` returns the curve value directly (clamped to `[0..255]`) and presets the PID loop as
if it had settled there: `PidLoop.PresetAt(now, output, measured)` sets `integral = output / i`, so the I term alone
yields the output (bumpless transfer).

**Why**: Before #552 the loop started from 0. The first output was `p * target` (10 for a target of 200 with the
default values). On every start and config reload the fan dropped to near its minimum and ramped up over 5-10 s.

**Who benefits**: Everyone on the `pid` algorithm. Fans no longer dip on start and on config reloads. This also
matters for systems that reload the config often.

**Alternatives considered**: Users who want a slow start can use `direct` with `rampUp` (#552 named
`maxPwmChangePerCycle`, which was removed in 1.0.0).

**Trade-offs**: With `i: 0` the preset couldn't hold the output, because only the I term holds a value at steady
state. Validation rejects `i <= 0` (see
[Validation computes the stability](#validation-computes-the-stability-of-the-pid-algorithm)).

### The `pid` algorithm doesn't integrate over a gap

**Decision**: If more than `max(2s, 5 x adjustmentTickRate)` passed since the last cycle, or the clock went
backwards, `PidControlLoop` counts the gap as `max(1s, adjustmentTickRate)`: it uses that as `dt` of the cycle
(`PidLoop.ResumeAt`), keeps its state, and then takes a normal step. Both values are computed from the tick rate
passed to `NewPidControlLoop` (`maxCycleGap`, `GapDt`). `direct` has no gap rule (see
[`direct` uses the real time](#direct-uses-the-real-time-between-two-cycles-without-a-gap-rule)). The validation
also checks the gains at this step (see
[Validation computes the stability](#validation-computes-the-stability-of-the-pid-algorithm)), and the `pid` curve
has a similar rule for a stale sensor (see
[PID curve continues after a stale period](curves.md#pid-curve-continues-after-a-stale-period)).

**Why**: `PidLoop.LoopAt` integrates `err * dt` with no upper bound on `dt`. After a pause (a curve failure, a
stalled update loop) the I term saturated at once: with the default values, output 100 before the gap and curve
value 50 after a gap of 5 s or more gave `97.5`, then `0.0`, then a ramp back over about 10 s. Output 0 means PWM 0
for a fan without `neverStop`, so the fan stopped briefly. This is defence in depth next to the preset after a curve
failure (see
[The control loop continues from the fan's speed](#the-control-loop-continues-from-the-fans-speed-after-a-curve-failure)):
it also covers gaps without a failure. System suspend is not a gap: Go measures `dt` with a monotonic clock, which
doesn't advance during suspend on Linux.

Counting the gap as a short, fixed time, instead of holding the last output, keeps the loop moving towards the
target when every cycle takes longer than the threshold. That happens if a single update of the fan takes more than
about 2 s (e.g. a slow `cmd` fan with a PWM readback). Holding the output would freeze such a fan at its first
speed, even if the curve went to 255.

Why 1 s: simulated with the default values and updates every 3 s, a step reaches 90% after:

| A gap counts as | Updates to 90% (step up / down) | Lowest output for 100 to 50 |
|---|---|---|
| one tick (`200ms`) | 28 / 28 | 50, no overshoot |
| `1s` | 4 / 4 | 46.1 (8% overshoot) |
| `2s` (the threshold at `200ms`) | 3 / 12 | 17.5 |
| `3s` (the whole update) | 2 / never settles | 0.0, oscillates |

1 s is well below the cycle time at which the default values start to oscillate (about 2.64 s). With a tick of
1 s or more, a gap counts as one tick. A slow fan thus runs the loop at a step of `max(1s, adjustmentTickRate)`, so
the `pid` values must also be stable at that step, not only at `adjustmentTickRate`. Validation warns if they aren't.

**Who benefits**: Everyone on the `pid` algorithm. Normal operation is unchanged: evaluator cycles that are
coalesced or slightly delayed stay far below the threshold as long as one update of the fan takes well under 2 s.

**Trade-offs**:

- A gap just below the threshold is still integrated (at `200ms`, a 2 s gap gives `97.5`, then `57.8` for the
  example above), which is a much smaller effect.
- A fan whose every update takes longer than the threshold moves 1 s worth per update: it gets within 10% of a new
  curve value after about 4 updates, and may overshoot a step down by about 8%.
- The 1 s fits the default values. With a larger `i`, a slow fan can overshoot more, or oscillate between `0` and
  `255` without end if the values are unstable at 1 s (e.g. `p: 0.05, i: 1.25`); validation warns about the latter.

## Rules for both algorithms

### Non-finite values fail high

**Decision**: A target that is NaN or infinite makes `Cycle` return 255 (full speed), for `direct` and `pid`. The
loop continues from 255 afterwards, like after `Preset(255)`, so it comes down with the configured smoothing once the
target is valid again. `Preset` with a non-finite value counts as 255. If the state of a loop becomes non-finite
anyway (e.g. NaN gains, which the validation rejects), `Cycle` returns 255 and starts over from there. `direct`
checks its state before the deadband, which would treat a NaN step as within the band. The fan
controller never passes such a target (it treats it as a curve failure, see
[fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)), so this is a safety net.

**Why**: Before, `util.Coerce` passed NaN through. With the default `direct` options (`timeConstant` 2 s, `deadband`
1 %), a NaN target made the filter state NaN, and the deadband treated every later step as within the band: the
output froze at its last value forever, even after the curve returned 255. Without smoothing, NaN reached the PWM
conversion.

**Trade-offs**: After a non-finite target, the fan runs at full speed for at least one cycle, and comes down with the
time constant or `rampDown` (immediately without them).

### Both algorithms clamp to [0..255] and store the clamped value (#552)

**Decision**: The first cycle of both algorithms is clamped like every other cycle. The direct algorithm stores the
clamped value as the base of the next ramp step.

**Why**: Before #552 the direct algorithm stored an out-of-range first target (for example 300). A later drop of
the target then started the ramp from 300 instead of 255, which delayed the fan's reaction.

**Who benefits**: Safety. The built-in curve types all return values in `[0..255]` (step values are validated,
`sum` and `difference` function curves are capped, the PID curve clamps its output). The clamp is a defensive
bound: it keeps the loop state equal to what can be applied if a target is ever out of range. `UpdateFanSpeed`
logs a warning for out-of-range values for the same reason.

### The control loop is not cycled while the curve fails

**Decision**: `calculateTargetSpeed` returns the curve error before it calls `Cycle`. While the curve can't be
evaluated, the `onSensorFailure` action applies (`max` or `restore`, #551, see
[Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request)) and the
control loop keeps its old state. How a stale sensor becomes a curve error is described in [curves.md](curves.md)
and [sensors.md](sensors.md).

**Why**: There is no valid target to feed into the loop. Not cycling keeps the loop state from before the failure.

**Trade-offs**: The loop state from before the failure no longer matches the fan after it. The next decision and
[the gap rule](#the-pid-algorithm-doesnt-integrate-over-a-gap) handle that.

### The control loop continues from the fan's speed after a curve failure

**Decision**: When the curve can be evaluated again while an `onSensorFailure` action is active,
`calculateTargetSpeed` adjusts the loop before it cycles it (this runs before `recoverFromCurveFailure`):

- `max` (also the `restore` fallback to max): `Preset` at `255`, the curve value that maps to `maxPwm`, or the
  fail-safe speed itself (the configured `maxPwm`, else 255) with `useUnscaledCurveValues`. On the first cycle, the
  `pid` algorithm returns that value and smooths down from there. So does `direct` with a time constant or a
  `rampDown` (the default algorithm comes down with its time constant of 2 s). `direct` without them (or with only
  `rampUp`) applies the target; a deadband holds it only within the band.
- `restore`: `Reset`. fan2go doesn't know the speed the fan ran at while it was handed back, so the loop starts at
  the target like on startup.

**Why**: The fail-safe max write bypasses the control loop (it must not be slowed by it), so the loop doesn't know
the fan's speed. Before, the output continued from the value before the failure: with `direct` and
`maxPwmChangePerCycle` the fan jumped from `maxPwm` to near the old value, and `pid` integrated over the whole
failure (see [the gap rule](#the-pid-algorithm-doesnt-integrate-over-a-gap)).

**Who benefits**: Users with `onSensorFailure` whose sensors recover: no audible drop or jump of the fan.

**Trade-offs**: With `restore`, while fan2go waits for the hold time before it takes the fan over again (see
[Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request)) or
manual control can't be taken back yet, the loop is cycled anyway and its output isn't applied. It is reset again on
every cycle until manual control is taken back, so this is harmless. If the max write failed during the failure, the
loop still starts at max, which errs on the side of cooling.

## History: removed keys

### The deprecated `controlLoop` is removed (1.0.0)

**Decision**: The fan key `controlLoop` (a `pid` algorithm with `p`, `i`, `d`, deprecated since 0.9.0 in favour of
`controlAlgorithm`) is removed. `FanConfig.RemovedControlLoop` only catches the key, and validation rejects a config
that uses it with the replacement block (`removedControlLoopError`). The example lists all three gains, with `0` for
the ones the old config omits, because an omitted `controlLoop` gain was `0` while an omitted
`controlAlgorithm.pid` gain takes its default (see
[Omitted PID gains take their defaults](#omitted-pid-gains-take-their-defaults-100)). The exception is `i`: if it is
omitted or not greater than `0`, the example uses its default and says why, since `controlAlgorithm.pid` needs
`i > 0`.

**Why**: Every key that ships in 1.0.0 has to keep working until 2.0.0. `controlLoop` had been deprecated with a
warning for years. A hard error instead of dropping the key keeps such a config from silently switching to the
default control algorithm (unknown keys only cause a warning).

**Trade-offs**: A config that still uses `controlLoop` doesn't start until it is changed. The other deprecated
config forms were removed the same way (see "Removed config forms are config errors" in [daemon.md](daemon.md)).

### `maxPwmChangePerCycle` is removed (1.0.0)

**Decision**: `maxPwmChangePerCycle` limited the change per call of `Cycle`, in curve value units. It was deprecated
in favour of `rampUp`/`rampDown` and is removed in 1.0.0. `DirectControlAlgorithmConfig.RemovedMaxPwmChangePerCycle`
only catches the key, and validation rejects a config that uses it with the `rampUp` and `rampDown` that replace it:
the same limit per second at the configured `adjustmentTickRate` (`maxPwmChangePerCycle / adjustmentTickRate`, e.g.
`10` at `200ms` is `50`). If the config sets `rampUp` or `rampDown` as well (which was rejected before), the error
says to remove it.

**Why**: It was originally named `PwmChangePerSecond` (#267) and renamed to `maxPwmChangePerCycle` in the config
rework, because the limit applied per cycle. So the ramp speed depended on `adjustmentTickRate`, and slowed down for
a fan whose updates are slow (a slow `cmd` fan, a long `pwmSetDelay`), because its controller skips evaluator cycles.
`rampUp`/`rampDown` replace it with a per-second rate. A hard error, like for `controlLoop`, keeps a config from
silently losing its rate limit (unknown keys only cause a warning).

**Trade-offs**: A config that still uses it doesn't start until it is changed. The replacement ramps by time, so it
differs in details: the first cycle after a preset (e.g. the recovery from `onSensorFailure: max`) counts as no time
and keeps the preset value, where the per-cycle limit already moved one step; a fan with slow updates ramps at the
configured speed instead of slower.

## Configuration

Per fan:

```yaml
fans:
  - id: some_fan
    # omitted: direct with timeConstant: 2s, deadband: 1%

  - id: other_fan
    # string form: pass-through (direct) or the default values (pid)
    controlAlgorithm: direct      # or: pid

  - id: third_fan
    controlAlgorithm:
      direct:
        timeConstant: 2s          # optional, low-pass on the output
        rampUp: 10%               # optional, max increase per second
        rampDown: 2%              # optional, max decrease per second
        deadband: 1%              # optional, smallest change that is applied

  - id: fourth_fan
    controlAlgorithm:
      pid:
        p: 0.05
        i: 0.4
        d: 0.01
```

| Key | Default | Notes |
|---|---|---|
| `controlAlgorithm` | `direct` with `timeConstant: 2s`, `deadband: 1%` | String (`pid`, `direct`) or object. The string `direct` has no options. |
| `controlAlgorithm.direct.timeConstant` | `0` (off) | Duration (`2s`, `500ms`). A unit is required, a plain number other than `0` is rejected. Must be `>= 0`; warning below `100ms` (except `0`) and above `1m`. |
| `controlAlgorithm.direct.rampUp`, `.rampDown` | `0` (no limit) | Curve units per second, or `"N%"` (= `N x 2.55`). Must be `>= 0` and finite. `rampUp` only: warning if a full increase takes more than 60 s. |
| `controlAlgorithm.direct.deadband` | `0` (off) | Curve units or `"N%"`. Must be `>= 0`, finite and `< 255`; warning above 10 %. |
| `controlAlgorithm.direct.maxPwmChangePerCycle` | - | Removed in 1.0.0. Validation rejects it and shows the `rampUp` and `rampDown` with the same limit per second at the configured `adjustmentTickRate`. |
| `controlAlgorithm.pid.p`, `.i`, `.d` | see above; in the object form, each omitted key takes its default | `i` must be `> 0`. Unstable combinations with `adjustmentTickRate` are rejected, overshoot causes a warning. |
| `controlLoop` | - | Removed in 1.0.0 (deprecated since 0.9.0). Validation rejects it and shows the `controlAlgorithm.pid` block that replaces it. |
| `fanController.adjustmentTickRate` (global) | `200ms` | Sets the cycle rate. Changes the response of `pid`, not the options of `direct`. |

Validation rejects a `controlAlgorithm` with both `direct` and `pid`, an empty one (e.g. `direct:` without a value,
which would otherwise get the default instead of the pass-through), and the removed `controlLoop`.

## Known limitations and open questions

- **No feedback on the fan.** Neither algorithm corrects for a fan that doesn't reach the expected speed. The fan
  controller acts on the RPM in three places, all after the control algorithm: the `neverStop` stall detection
  raises the floor, its tach probe sets the fail-safe speed once, and the kick start writes a higher value until a
  stopped fan spins (see [Stall detection and kick start](fan-controller-stalls.md)).
- **Values in the curve value space.** Both algorithms run before the scaling to `minPwm`..`maxPwm`. The meaning of
  the ramps and the deadband in actual PWM depends on the fan's range.
- **No per-hardware smoothing defaults.** Every fan gets the same default, whatever its type.
