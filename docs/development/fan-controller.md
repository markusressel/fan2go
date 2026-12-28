# Fan controller (runtime)

fan2go runs one fan controller per configured fan. It takes the value of the fan's curve, runs it through the
fan's control algorithm, maps the result to a PWM value the hardware accepts, writes it, and watches the fan for
stalls, foreign changes and failures. When it stops, it hands the fan back. The code lives in
`internal/controller/controller.go` (`DefaultFanController`) and the fan backends in `internal/fans`
(`HwMonFan`, `NvidiaFan`, `FileFan`, `CmdFan`). The daemon wiring is in `internal/daemon.go` and `internal/factory.go`.

This page covers the controller after the fan is set up. Other pages cover what comes before and next to it:

- [Fan analysis](fan-analysis.md): the initial analysis, the detection of `pwmMap` and `setPwmToGetPwmMap`, and
  their persistence.
- [Control algorithms](control-algorithms.md): `direct` (the default, with a time constant and a deadband) and `pid`.
- [Sensors](sensors.md): sensor polling and staleness.
- [Curves](curves.md): the curves and the curve evaluator.

## What's where

The fan controller is described on four pages:

- This page, the core loop:
    - [Glossary](#glossary): the terms all four pages use.
    - [How it works](#how-it-works): the update loop, its state and its startup timing.
    - [The update loop](#the-update-loop): driven by the curve evaluator, the injectable clock.
    - [PWM values](#pwm-values): from curve value to PWM value, the PWM rules per fan type, nvidia fans, skipped
      writes.
    - [Failures](#failures): sensor and curve failures (`onSensorFailure`), waiting for the curve at startup, PWM
      write failures.
    - [State and concurrency](#state-and-concurrency): controller state, locking, reload.
    - [Configuration](#configuration), [Constants](#constants) and
      [Known limitations](#known-limitations-and-open-questions).
- [Taking and handing back control](fan-controller-handback.md): control modes, the snapshot of the original state
  and its restore, `onExit.speed`, the saved original state, panics and signals.
- [Third-party changes](fan-controller-third-party.md): the readback window, confirming third-party changes, sanity
  checks that switch themselves off.
- [Stall detection and kick start](fan-controller-stalls.md): the RPM average, `neverStop` stall detection, the
  stall check for other fans, kick start from standstill.

## Glossary

The terms of the fan controller. The general terms of fan2go (PWM value, curve value and others) are in the
[glossary of the daemon](interfaces.md#glossary).

**Curve value**, **target value** and **raw value**: a PWM value passes through three value domains. A curve
describes the cooling demand on a fixed `0..255` scale. The controller scales it to the fan's range, which gives the
target. The `pwmMap` maps the target to the raw value that is written to the device. Mixing the domains up caused
bugs (#541, #543), so the code comments mark the domain of each value.

| Domain | Values |
|---|---|
| Curve value (`0..255`, `0%..100%`) | curve values, control loop output, `deadband`, `rampUp`/`rampDown` |
| Target (before the `pwmMap`) | `minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, `pwmMap` keys, unscaled curve values, `lastTarget`, `targetPwm` (API), metrics `fan2go_fan_target_pwm` and `fan2go_controller_kick_start_pwm` |
| Raw (written to the device) | `pwmMap` values, `setPwmToGetPwmMap` keys and values, `FanStateSnapshot.PwmValue`, `pwm` (API, the value read back), metric `fan2go_fan_pwm`, `fan2go fan speed <value>` |

**Fail-safe speed**: the configured `maxPwm`, else full speed (255) (`fans.FailSafeMaxPwm`), written through the
`pwmMap`. `onSensorFailure: max`, the `neverStop` stall check and the kick cap use it, for every fan type and in
both scaling modes. A saturation point (`maxPwmRule: saturation`) is never the fail-safe speed.

**Kick**: a PWM value above the target, held until a fan that stands still spins, then replaced by the target.
Without a credible tach, it is held for `kickStart.duration` (see
[Kick start from standstill](fan-controller-stalls.md#kick-start-from-standstill)).

**Handed back**: the fan ends up in a control mode other than manual PWM after `restoreControlMode`
(`handedOver`), so its firmware or driver controls it again. A fan that is left in manual PWM at some value is not
handed back (see [Taking and handing back control](fan-controller-handback.md)).

**Readback delay**: the time a fan takes to report a PWM value that fan2go wrote, measured by the fan analysis and
capped at 2 s (`maxReadbackDelay`, see [fan-analysis.md](fan-analysis.md)). Fans analyzed by an older version have
none.

**Credible tach** (`tachIsCredible`): the RPM sensor of the fan has been seen working. The RPM curve of an analyzed
fan (hwmon, nvidia) has a point with at least 50 RPM, or the RPM monitor read at least 50 RPM in this run of the
controller (`rpmSpinSeen`). The curve data of file and cmd fans is a fixed linear curve, not a measurement, so it
doesn't count.

## How it works

```
                      every fanController.adjustmentTickRate (200ms)
  CurveEvaluator ── evaluates all curves once ── notify (buffered chan, size 1) ──┐
                                                                                  v
 Run(ctx)                                                         update loop goroutine
  prepareController, storeInitialFanState                           UpdateFanSpeed():
  wait startupSensorWarmup (2s) + tempSensorPollingRate               curve.CurrentResult()
  runInitializationIfNeeded / load curve data / pwmMap                  error -> onSensorFailure (max | restore)
  takeManualControl (controlMode.active)                              controlLoop.Cycle(now, value)
  run.Group:                                                          clamp, scale to [minPwm..maxPwm]
    RPM monitor goroutine (every rpmPollingRate)                      neverStop floor + stall detection
      measureRpm -> exponential moving average                        setTargetPwm -> pwmMap -> fan.SetPwm
    update loop goroutine (startupUpdateDelay 1s, then per cycle)     kick start from standstill (kickStart)
                                                                      checkStall (fans without neverStop)
                                                                      handlePwmWriteResult
  restoreControlModeOnce on every exit path
```

Main types and state:

- `FanController` (interface, used by the daemon, statistics and CLI), implemented by `DefaultFanController`.
- `FanStateSnapshot` holds the control mode and raw PWM value the fan had before fan2go touched it, and for hwmon
  fans the driver value behind "automatic" (e.g. `pwm_enable=5`). All are pointers; `nil` means "unknown". While
  fan2go controls the fan, the snapshot is also saved in the database (see
  [Persist the original state](fan-controller-handback.md#persist-the-original-state-until-the-fan-is-handed-back)).
- `lastTarget` is the last target fan2go wrote, before the `pwmMap`. `targetPwm` is the same value while the
  controller controls the fan (nil otherwise), exposed to the APIs and the statistics through `GetTargetPwm`.
- Stall detection of `neverStop` fans: `minPwmOffset`, `pwmFloorSetAt`, `rpmAvgSeeded`.
- Stall check of fans without `neverStop`: `stallCheckSince`, `stallCheckTarget`, `stallReported`,
  `lastRpmReading`, `rpmSpinSeen`, `rpmReadFailing`.
- Kick start from standstill: `kick`, `rpmSample`, `breakawayPwm`, `tachInterval`, `spinUpDelay`, `coastDown`.
- Failure states of the update loop: `sensorFailureAction`, `pwmWriteFailures`, `thirdPartyPwmChanges`.
- `clock` (`util.Clock`) is the time source for all waits, tickers and timestamps.

Startup timing: `Run` waits `startupSensorWarmup` (2 s) plus one `tempSensorPollingRate`, so the sensor monitors
have taken a few readings before the fan is touched (each sensor is already seeded once at startup, see
[sensors.md](sensors.md)). If the curve still can't be evaluated then, `Run` waits for it up to
`fanController.sensorWaitTimeout` (see [Wait for the curve before taking control](#wait-for-the-curve-before-taking-control)).
After the setup, the update loop waits `startupUpdateDelay` (1 s), then updates the fan once per curve evaluator
cycle. With the defaults, a fan whose analysis is saved is controlled about 3.2 s after start or reload.

## The update loop

### The update loop is driven by the curve evaluator, not by its own ticker

**Decision**: A central `curves.CurveEvaluator` evaluates every curve once per `fanController.adjustmentTickRate`
and then notifies each controller through a buffered channel of size 1 (`SetCurveCycles`, `Subscribe`). The
update loop reads the stored result with `CurrentResult()` and never evaluates a curve. Only a controller without a
subscription (tests) falls back to its own ticker at `updateRate`. If the evaluator has not evaluated the curve
yet (`curves.ErrCurveNotEvaluated`), the first update waits for the first cycle instead of treating it as a failure.

**Why**: Before #553, each controller evaluated its curve itself, so a curve shared by several fans was evaluated
several times per cycle. The reasons, alternatives and trade-offs of the central evaluator and its notifications are
in [One central evaluator](curves.md#one-central-evaluator-every-curve-once-per-cycle) and
[Notification instead of a second ticker](curves.md#notification-instead-of-a-second-ticker).

**Trade-offs**: For the controller, a slow fan (e.g. a `cmd` fan with slow commands) skips cycles instead of
queueing them. The update loop still selects on its own context, so stopping and restoring a fan doesn't depend on
the evaluator, which the daemon stops only after all controllers (`runOrchestratorCycle`).

### Injectable clock and context-aware waits

**Decision**: All time in the controller goes through `util.Clock` (`SetClock`, default `util.RealClock`). Waits
use `sleepWithContext`, tickers use `clock.NewTicker`. `startupSensorWarmup` and `startupUpdateDelay` are fields
with the defaults 2 s and 1 s. `internal/controller` has no `time.Sleep`.

**Why**: Tests used to sleep for seconds and raced with real tickers, and waits that ignored the context delayed
shutdown (#542). The stall detection (#547) and the PWM write failure timeout (#552) build on the clock. If `Run` is
cancelled during the warm-up, it returns without touching the fan.

**Who benefits**: Maintainers (fast, deterministic tests under `-race`); users (waits don't delay shutdown).

**Trade-offs**: The startup delays are not user-configurable. The controller still reads
`configuration.CurrentConfig` directly instead of getting its config passed in (kept on purpose in #542).

## PWM values

### From curve value to PWM value

**Decision**: `UpdateFanSpeed` turns the control loop output into a raw PWM value in fixed steps:

1. Clamp the output to `[0..255]` (logs a warning if it was out of range). NaN and ±Inf become 255. This is a safety
   net: `calculateTargetSpeed` already treats a curve value or a control loop output that is NaN or infinite as a
   curve failure (wrapping `util.ErrNotFinite`), so `onSensorFailure` applies, and resets the control loop in the
   second case. The clamp also keeps the conversions to `int` below in range: `int(math.Round(NaN))` is
   `math.MinInt64` on amd64, which the `pwmMap` mapped to PWM 0 with `useUnscaledCurveValues`.
2. Scale it, unless `useUnscaledCurveValues` is set:
   - output `< 1` and no `neverStop`: PWM target 0 (the fan may stop).
   - otherwise output `[1..255]` is mapped linearly to `[minPwm..maxPwm]`
     (`minPwm + round((output-1)/254 * (maxPwm-minPwm))`). With `neverStop`, an output below 1 is treated like 1.
3. With `useUnscaledCurveValues`, the output is used as is, but a value between 1 and `minPwm` is raised to
   `minPwm`, for every fan type. Only a value that rounds to 0 (below 0.5) stops the fan; in scaled mode, every
   output below 1 does. A configured `maxPwm` doesn't cap unscaled values (see below).
4. With `neverStop`, the target is raised to at least `minPwm + minPwmOffset` (see
   [`neverStop` stall detection](fan-controller-stalls.md#neverstop-stall-detection)).
5. If the fan has to start from standstill, the kick start replaces the target with a higher one for a while
   (see [Kick start from standstill](fan-controller-stalls.md#kick-start-from-standstill)).
6. `setTargetPwm` maps the target through the `pwmMap` (`applyPwmMapToTarget`) and writes the raw value.

Where `minPwm`, `startPwm` and `maxPwm` come from:

| Value | Configured | Not configured, with RPM curve data (`AttachFanRpmCurveData`) | Not configured, without RPM curve data |
|---|---|---|---|
| `minPwm` | always wins | the `startPwm` (configured or measured) | the configured `startPwm`, else 0 |
| `startPwm` | always wins | measured by the fan analysis | file and cmd fans: `minPwm`, at least 1; hwmon and nvidia fans: none (`GetStartPwm` returns 255; the `minPwm` rule and the kick start read a configured `startPwm` from the config) |
| `maxPwm` | always wins | full range (255), so curve value 255 (100 %) is full speed; with `maxPwmRule: saturation` the saturation point of the fan | full range (255) |

The saturation point is the lowest PWM value with 98 % of the peak RPM (see
[maxPwm](max-pwm.md#maxpwm-is-the-full-range-the-saturation-point-is-opt-in)). The rules per fan
type are in the [next section](#one-set-of-pwm-rules-for-every-fan-type).

- The scaling doesn't use `startPwm` directly: it reaches the targets through `minPwm`, and it is a kick value (see
  [Kick start from standstill](fan-controller-stalls.md#kick-start-from-standstill)). `Run` logs it and warns if
  `minPwm > startPwm`.
- A derived `minPwm` or `startPwm` above `maxPwm` (e.g. `maxPwm: 100` and a measured start of 120) makes
  `AttachFanRpmCurveData` log a warning and clamp (`clampDerivedPwmBoundaries`), so the scaling can't run backwards.
  A configured value always wins. With a configured `maxPwm`, the derived `minPwm`/`startPwm` are lowered to it.
  Otherwise the derived `maxPwm` is raised to the (configured or derived) `minPwm`/`startPwm` (a higher PWM is the
  safe direction), as far as the fan allows (255); derived values still above it are lowered.
- For a fan with `maxPwmRule: saturation`, `Run` raises the saturation point to the first output level that reaches
  98 % of the peak RPM once the PWM mappings are known (`alignDerivedMaxPwmWithOutputLevels`, see
  [maxPwm](max-pwm.md)). It then applies the saturation rule saved by the analysis
  (`applyMaxPwmRule`): data analyzed by 0.16 or older keeps the `maxPwm` of 0.16 (full speed), and a fan saved with
  `fullRange` (no saturation point the analysis could rely on) or `unverified` uses the full range.
- The derived `maxPwm` is only the top of the scaling. The fail-safe paths use the [fail-safe speed](#glossary),
  and the kick is capped at it. With a configured `maxPwm`, the top of the scaling and the fail-safe speed are the
  same value.

**Why**: Curves describe the cooling demand on a fixed `0..255` (or `0..100%`) scale, independent of the fan.
The controller scales that to the range in which the fan spins, so 1 % means "slowest spinning speed" and 100 %
means full speed (with `maxPwmRule: saturation`: "the fastest useful speed"). The `pwmMap` then handles drivers that
accept only some values or a different range ([fan-analysis.md](fan-analysis.md)). `useUnscaledCurveValues` exists
for users who want to write exact PWM values from the curve.

**Who benefits**: Users who write curves in percent for fans with different or odd PWM ranges.

**Trade-offs**: Three value domains exist side by side (see the [glossary](#glossary)). The `minPwm` the fan uses
after an analysis is its start PWM, which is higher than needed to keep a spinning fan turning.

### One set of PWM rules for every fan type

**Decision**: `minPwm`, `startPwm` and `maxPwm` follow the same rules for hwmon, nvidia, file and cmd fans. Only
where the values come from differs: hwmon and nvidia fans with RPM curve data derive the values that aren't
configured from it (see above). File and cmd fans aren't analyzed, and hwmon/nvidia fans without RPM curve data
(e.g. without an RPM sensor) have nothing to derive them from (`unanalyzedMinPwm`, `unanalyzedMaxPwm`,
`unanalyzedStartPwm`):

- `minPwm`: the configured value, else the configured `startPwm`, else 0. The analysis uses the same rule: its
  `minPwm` is the (configured, else measured) `startPwm`. A configured `minPwm` always wins.
  With `neverStop`, this is the floor of the fan.
    - Validation (`validateNeverStopFloor`) rejects a file or cmd fan with `neverStop` whose floor is written as raw
      PWM 0. With a configured `pwmMap` (`identity`, `linear`, `values`), that is the value it maps the floor to,
      else the floor itself (no `minPwm` or `startPwm`, or a configured 0; the autodetected `pwmMap` is only known
      at runtime). A curve value of 0 would write raw PWM 0 and stop the fan. A `pwmMap` that maps 0 to a spinning
      value is accepted without `minPwm`. Most of these fans have no RPM sensor that would notice, and with one, the
      stall detection only reacts after the fan stopped.
    - hwmon and nvidia fans aren't checked: whether the analysis gives them a `minPwm` depends on their RPM sensor,
      which is only known at runtime.
- `startPwm` (file and cmd fans): the configured value, else `minPwm`, at least 1.
- `maxPwm`: the configured value, else full speed (255). A configured `maxPwm` is the top of the
  scaling, the fail-safe speed and the kick cap. It is a target value, before the `pwmMap`: with a `pwmMap` from
  `0..255` to a device range of `0..100`, `maxPwm: 100` limits the fan to `pwmMap[100]` (39). Validation warns
  (`warnAboutMaxPwmWithPwmMap`) if:
    - `maxPwm` is 0, or the configured `pwmMap` maps it to 0: the fan never spins while fan2go controls it (every
      fan type);
    - a file or cmd fan has a configured `pwmMap` that maps `maxPwm` to another value: up to 0.16, `maxPwm` didn't
      limit the scaling of these fans, so it may be written in device units;
    - on other fans, `maxPwm` is at least the highest value of the configured `pwmMap`, but the `pwmMap` maps it to a
      lower value: it then looks like a raw value, and the fan never reaches its top speed.
- With `useUnscaledCurveValues`, a value between 1 and `minPwm` is raised to `minPwm` (step 3 above). A configured
  `maxPwm` doesn't cap unscaled values: this mode writes the curve values as they are.

**Why**: The differences between fan types were never intended. File and cmd fans started as test stubs that
returned fixed values (`minPwm` 0, `maxPwm` 255), and the `minPwm`/`maxPwm` config keys were later wired only into
hwmon fans, although the README documented `maxPwm` ("limit the max speed of a fan") for every fan type. Up to 0.16,
file and cmd fans ignored a configured `minPwm`, `startPwm` and `maxPwm`, except that a configured `maxPwm` limited
their fail-safe speed: `onSensorFailure: max` meant less than the curve maximum.

- `minPwm` defaults to `startPwm` for every fan, not only through the analysis. Otherwise an hwmon fan without an
  RPM sensor and with `startPwm: 30` got a kick at 30 and then a low target (e.g. PWM 4), where it may stall without
  anything noticing, and `neverStop` gave it a floor of 0. Now it gets a steady target of at least 30 (34 for that
  curve value), and no kick, because the target is already at `startPwm` (`explicitKickStartLevel`).
- An unscaled value between 1 and `minPwm` is raised to `minPwm`. Up to 0.16 it became 0 ("the fan wouldn't spin
  anyway"), the only path where a curve value above 0 stopped a fan. The `minPwm` of an analysis is the start PWM,
  which is higher than the value that keeps a spinning fan turning, so 0 stopped fans that would have kept
  spinning. Raising it matches the scaled mode and `neverStop`: 0 means off, anything above means at least
  the lowest spinning speed.
- These rules only raise targets, except a configured `maxPwm` on file and cmd fans, which now limits them as
  configured. The scaled target grows with `minPwm`, unscaled values below it are raised, and the `neverStop` floor
  and the stall check (`max(minPwm, 1)`) only move up. Target 0 still stops the fan without `neverStop`.

**Alternatives considered**: Keeping "unscaled values below `minPwm` become 0" for all fan types. File and cmd fans
would then stop at values they ran at before, and most of them have no RPM sensor that would notice. Capping unscaled
values at a configured `maxPwm`: this mode is meant for exact values, so a cap would be a new rule, not a fix.

**Trade-offs**:

- A fan that ran fine below its `startPwm` (without RPM curve data) now runs faster at low curve values. Setting
  `minPwm` explicitly (e.g. `minPwm: 0`) restores the old range, and a `startPwm` above it still kicks the fan (not
  for a file or cmd fan with `neverStop`, whose floor must not be written as raw PWM 0).
- An unscaled curve that used values between 1 and `minPwm` as "off" now runs the fan at `minPwm`; such a curve has
  to use 0 for "off".
- A file or cmd fan with a configured `maxPwm` now runs slower at every curve value above 1, and at most at
  `maxPwm`, which is what the setting asks for.

### NVIDIA fans use 0..255 like every other fan type

**Decision**: All PWM values of an nvidia fan (`minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `onExit.speed`, the
`pwmMap`, `fan2go fan speed`, the saved RPM curve) are in the range 0..255, like for every other fan type. NVML takes
and reports fan speeds in percent, so `NvidiaFan.SetPwm` converts the value with `fans.NvidiaPwmToPercent`
(`ceil(pwm * 100 / 255)`: 0 is 0 %, every value above 0 is at least 1 %, 255 is 100 %), and `GetPwm` converts back
with `fans.NvidiaPercentToPwm` (`floor(percent * 255 / 100)`, the highest PWM value that converts to that percent).
Rounding up never sets the fan slower than the PWM value asks for, and every one of the 101 speeds is reachable.

Up to 0.16, nvidia fans used percent directly: their default `maxPwm` was 100, and `SetPwm` silently clamped values
above 100. Validation and the docs allowed 0..255, so a config copied from an hwmon fan (e.g. `maxPwm: 255`) or a
curve with `useUnscaledCurveValues` saturated the fan at 100 % from ~39 % of the range on, and every new feature
needed an nvidia exception (full range, kick step, output levels).

**Migration of saved data**: the analysis info records the range of the saved values (`pwmRange: 255`). When the fan
controller of an nvidia fan starts and its saved data has no `pwmRange` (saved by 0.16 or older, or by a 1.0.0
pre-release), `migrateSavedNvidiaPercentData` converts it once, in one transaction:

- The RPM curve keys and the `breakawayPwm` are converted with `NvidiaPercentToPwm`. Curve keys above 100 were
  written as 100 %: the lowest of them becomes 255 if there is no key 100, the others are dropped.
- The saved `setPwmToGetPwmMap` and `pwmMap` are deleted. nvidia fans have no PWM sensor, so they are computed again
  (the identity) without writing to the fan.
- A warning says that the config values are 0..255 now.
- A corrupt analysis info counts as missing (loading it deletes it, so every later start would see it missing too),
  and the data is converted. If it was in the PWM range already, its curve moves to higher PWM values, so the fan
  runs faster, not slower.
- The analysis saves its info before the curve (in two writes when the daemon analyzes a fan for the first time), so
  a curve saved by 1.0.0 never lacks it: if saving the curve fails, the next start analyzes the fan again.

**Why convert instead of analyzing again**: the analysis stops the fan, and nobody watches it when the daemon starts
(see [Persistence](../reference/hardware-quirks.md#persistence) for the same reasoning). The conversion keeps every
measured point at the same fan speed in percent, so the fan behaves as before, apart from config values that were
meant as percent.

**Trade-offs**:

- Configured PWM values of nvidia fans change their meaning: `maxPwm: 100` was full speed and is 40 % now.
- Unscaled curve values (`useUnscaledCurveValues`) change the same way: a plain `50` was 50 % and is 20 % now.
  Unscaled percent values (`"50%"` is 127) were clamped to 100 % from `"40%"` on, and now give the speed they name
  (`"50%"` is 51 %), so these fans run slower above 39 % too.
- A `pwmMap` whose values were percent now ends at 40 %.
- Validation warns about a configured `maxPwm` of 100 or less (`warnAboutNvidiaPercentMaxPwm`), a configured
  `pwmMap` whose highest value is 100 or less (`warnAboutNvidiaPercentPwmMap`) and `useUnscaledCurveValues`
  (`warnAboutNvidiaUnscaledCurveValues`) on an nvidia fan. The other keys can't be told apart from intended low
  values, so only the upgrade notes cover them.
- Values that count in PWM steps have finer steps on nvidia fans now, like on hwmon fans: e.g. the `neverStop` stall
  check raises `minPwmOffset` by about 0.4 % per step instead of 1 %.
- Every percent value is still reachable (e.g. 37 % is 92..94), but a percent value written as a plain number has to
  be converted; percent curves do that.

### Skip writes that would not change anything, restore any other value at once

**Decision**: If the fan can report its PWM (`FeaturePwmSensor`), `setTargetPwm` compares the reported value with
the value the write would produce (looked up in `setPwmToGetPwmMap`). It skips the write if they match, and writes
otherwise, on the same update. For an unchanged target, that write restores fan2go's value after something else
changed it (or after a read glitch), in both directions. `lastTarget` and `targetPwm` are only updated after a
successful write or a skipped write.

This doesn't depend on `sanityCheck.pwmValueChangedByThirdParty`. The check reads the PWM before each normal update
and only decides what is reported (see
[Confirm third-party changes](fan-controller-third-party.md#confirm-third-party-changes-before-reporting-them));
`setTargetPwm` then uses that read instead of reading again, so the check changes neither which values fan2go writes
nor when. Without the check, `setTargetPwm` reads the value itself.

Right after a write, the readback may still show an older value. Then `setTargetPwm` compares with the value written
last instead (see [Readback window](fan-controller-third-party.md#readback-window-compare-with-the-value-written-last)).

After a write of the control mode, `setTargetPwm` writes the target without comparing it with the readback first:
a mode write may set another PWM value (nvidia sets its `startPwm`).

**Why**: Another program, the BIOS or a driver with a "virtual" PWM can change the value behind fan2go's back
(#64). fan2go rewrites its value on the next update, as in 0.16: a fan that something else slows down or stops must
not stay there, and writing the same value again after a read glitch is harmless. Updating `lastTarget` only after
a successful write keeps a failed write from being reported as a third party change (#552).

**Alternatives considered**: Holding back the write until a second read confirms the change (#579 for both
directions, #590 for higher values only). It saves one write per read glitch, but a third party that writes its
value every second or two holds the fan there most of the time, and disabling the (reporting) check made fan2go
react faster.

**Trade-offs**:

- Every read glitch causes one write of the same value. On a racy Super I/O bus (firmware that accesses the chip
  too), every write is a small risk of landing in the wrong register.
- A readback that never matches (outdated `setPwmToGetPwmMap`) outside a readback window causes a write on every
  update, as in 0.16.

## Failures

### Sensor and curve failures: `restore` by default, `max` on request

**Decision**: A curve that can't be evaluated does not stop the controller. Causes:

- a stale sensor (no successful reading for `sensorStaleTimeout`, or never read, e.g. an hwmon sensor whose device
  hasn't appeared yet; see [sensors.md](sensors.md));
- a sensor that was skipped at startup or reload ("sensor not found", until the next reload);
- a failed sub-curve, or a panic in the curve;
- a curve value or control loop output that is NaN or infinite.

`handleCurveFailure` applies `onSensorFailure` and returns `ErrCurveEvaluation`, which the update loop ignores; the
next cycle tries again. How a sensor problem becomes a curve error is in
[Failure propagation](curves.md#failure-propagation-sensor-stale-curve-error-onsensorfailure).

- `restore` (default, `FanConfig.GetOnSensorFailure`): hand the fan back once, with the same logic as on exit. It
  only counts as success if the fan is [handed back](#glossary) (`restoreControlMode` returns `handedOver`).
  Otherwise the fan is set to the fail-safe speed like `max`, and the failure state is `max`. That happens with
  `onExit: none`, with only `onExit.speed`, with an original mode of manual PWM, with a mode that is not writable
  (e.g. `file` fans and `cmd` fans without `setMode`) or can't be written, and when the original state was never captured. The restore writes the
  original mode and PWM value before that, in the same update.
    - If writing the original control mode fails, `restoreControlMode` sets full speed itself, but doesn't count
      that as handed over: the mode didn't change, and nobody else keeps the fan at full speed (the EC, the driver
      or another tool may lower it). So this is a fallback to `max` as well: fan2go writes the fail-safe speed on
      every cycle, the state is `sensorFailureMax`, `restoreOnce` is armed again, and a stop restores the fan again.
- `max`: write the fail-safe speed (the configured `maxPwm`, else 255; through the `pwmMap`) on every cycle while
  the failure lasts. The saturation point (`maxPwmRule: saturation`) is not used: it is below full speed. A failed
  write is logged once per failure state, and it does not count towards the PWM write timeout.
- Entering the failure state is logged and notified once, after the fan is in a safe state. The stall detection is
  paused while the curve fails, because `UpdateFanSpeed` returns before it.

Recovery (`recoverFromCurveFailure`):

```mermaid
stateDiagram-v2
    direction LR
    running --> sensorFailureMax: curve fails, max<br/>(or restore can't hand back)
    running --> sensorFailureRestored: curve fails, restore<br/>and handed back
    sensorFailureMax --> running: first update that<br/>evaluates the curve
    sensorFailureRestored --> holding: curve evaluable
    holding --> sensorFailureRestored: curve fails again<br/>(hold starts over)
    holding --> takeOver: evaluable for<br/>sensorFailureRecoveryHold
    takeOver --> running: manual control taken
    takeOver --> takeOver: taking manual control fails<br/>(retried every cycle, no new hold)
    takeOver --> sensorFailureRestored: curve fails again
```

`holding` and `takeOver` are steps inside `sensorFailureRestored`, not states of their own: the state stays
`sensorFailureRestored` until manual control is taken again.

- After `max`, normal control resumes on the first update that can evaluate the curve.
- After `restore`, the curve must be evaluable in every update for `sensorFailureRecoveryHold` first: twice the
  `sensorStaleTimeout`, so 20 s by default while `tempSensorPollingRate` is at most 1 s. The hold has no upper
  limit: with a long `sensorStaleTimeout` (e.g. 5 min for a slow `cmd` sensor), the fan stays with the firmware for
  twice that time after each failure. A failure in between starts the hold over (`curveEvaluableSince`). Meanwhile
  the fan stays handed back, and the state stays `sensorFailureRestored` with an error that names the hold time.
- Then fan2go saves the original state again (`markMayWriteToFan`), arms a new `restoreOnce` and takes manual
  control again (like at startup). After that, it resets `pwmFloorSetAt`, so a `neverStop` fan that the firmware
  stopped meanwhile gets the full reaction period to spin up before its `minPwm` is raised, like at startup.
- If taking manual control fails, the fan stays handed back, the state stays `sensorFailureRestored` with the error,
  and fan2go tries again on every cycle. The first failed attempt is warned about and notified once; the following
  ones are only logged at debug level. Only after manual control was taken again (logged once) does a later failed
  attempt notify again; a new curve failure in between doesn't (its error replaces the one in the state).
- `restoreOnce` is armed before the attempt, because the failed write may have changed the fan anyway. A stop while
  the fan stays handed back therefore runs the usual restore (see
  [Snapshot the original state](fan-controller-handback.md#snapshot-the-original-state-restore-it-exactly-once)):
  it writes the original mode (or `controlMode.onExit`) again, falls back to max speed if that fails, and deletes the
  saved original state if the restore is complete, instead of leaving it in the database.
- Before it cycles the control loop, `calculateTargetSpeed` makes the loop continue from the fan's speed: `Preset`
  at the curve value 255 (with `useUnscaledCurveValues`: the fail-safe speed) after `max`, `Reset` (start at the
  target) after `restore`. So the fan comes down from max with the smoothing of the control algorithm instead of
  jumping (see [control-algorithms.md](control-algorithms.md#the-control-loop-continues-from-the-fans-speed-after-a-curve-failure)).
- Recovery is logged once, and so is a recovery that can't take manual control again.

**Why `restore` is the default**:

- It is what fan2go 0.16 did for curve errors: an error of `UpdateFanSpeed` (a PID curve, a curve whose sensor was
  not found) handed the fan back to its original mode. The maintainer described this as the design in #415: "If a
  failure occurs during runtime the fan is restored to its original state as configured". 0.16 had no stale
  detection: a sensor that stopped delivering readings kept its last value, and the fan kept following the curve
  with it. #551 had made `max` the default; 1.0 returns to the hand-back, but keeps the controller running, so
  control resumes when the sensor recovers (0.16 stopped the controller until a restart).
- The firmware curve keeps controlling the fan: most boards hand a fan back to an automatic curve that reacts to
  temperature. That is the state the fan was in before fan2go, and the state it returns to when fan2go exits.
- Several sensor losses are normal states, not faults: a GPU that isn't ready at boot (#510; a sensor skipped at
  startup stays missing until the next reload), a GPU that powers down, a sleeping disk, a flaky `cmd` sensor. With
  `max`, the fans that use such a sensor run at full speed meanwhile.
- `restore` is never worse than a fixed speed: where the hand-back would leave the fan at a fixed PWM value, it
  uses `max`. This includes a fan whose original mode was manual: 0.16 put such a fan back to its old fixed value
  (e.g. 30% set by the BIOS), 1.0 sets it to its fail-safe speed.

**Why the hold time before taking control again**: a single successful reading keeps a sensor fresh for
`sensorStaleTimeout`. A sensor that only succeeds now and then (a slow `cmd` sensor, a device that answers only
sometimes) would otherwise hand the fan back and take it over again on every reading. Each switch writes the control
mode (`pwm_enable` on hwmon), a read-modify-write that is risky on racy Super I/O buses (see
[Confirm third-party changes](fan-controller-third-party.md#confirm-third-party-changes-before-reporting-them)),
and each hand-back notifies the user. Twice the timeout needs at least two readings in a row that are at most
`sensorStaleTimeout` apart. The hold costs nothing in safety: the firmware controls the fan meanwhile. `max` has no
hold time: its recovery doesn't switch the control mode, and keeping a fan at full speed longer than needed is
only loud.

**Who benefits**: Users with GPUs that power down or appear late at boot, removed or sleeping disks, flaky `cmd`
sensors, unloadable drivers: their fans follow the BIOS instead of running at full speed.

**Alternatives considered**: `max` as the default (#551): it can't overheat anything, but it is loud for the normal
sensor losses above, and it departs from 0.16. Keeping the last speed (not safe if the temperature rises); handing
back with a fixed PWM value (not fail-safe, so `restore` falls back to `max`). A hold time for `max` as well (not
needed, see above). A hold time that grows with every flap (more state for little gain over a fixed hold).

**Trade-offs**:

- `restore` relies on the firmware curve. Some boards' automatic mode is poor, and a BIOS curve usually follows the
  CPU temperature only: a case fan that fan2go drives from a GPU sensor may stay slow while the GPU is under load
  and its sensor is gone. Users who want full cooling whenever a sensor fails set `onSensorFailure: max`.
- After the sensor recovers, the fan stays with the firmware for the hold time (20 s by default).
- While handed back, a `neverStop` fan follows the firmware and may stop there (e.g. a zero RPM mode of the BIOS);
  fan2go 0.16 did the same. Users who need the fan to keep spinning set `onSensorFailure: max`.
- A sensor that flaps with `max` notifies on every flap. A sensor that flaps with `restore` keeps the fan handed
  back as long as it flaps.

### Wait for the curve before taking control

**Decision**: After the sensor warm-up, `Run` checks the result of the fan's curve (`waitForCurve`). If it can't be
used (an error, or not finite), the controller waits on the curve evaluator's cycles until it can, at most
`fanController.sensorWaitTimeout` (default 60 s), before it touches the fan: before the analysis, the `pwmMap`
detection and taking manual control. The state is `waitingForSensors` with the curve error. When the curve
recovers, `Run` goes on as usual. After the timeout, it logs a warning and goes on too: the first update then applies
`onSensorFailure`. A stop while it waits returns without touching the fan. `0` disables the wait.

**Why**: A sensor whose driver is still initializing during boot (amdgpu registered its hwmon device 2 s after
fan2go started) made `onSensorFailure: max` run the fan at full speed, although nothing was wrong: the fan was
under the control of its firmware until then, and could stay there a few seconds longer. Together with the
in-place resolution of missing hwmon sensors (see [daemon.md](daemon.md)), the fan is taken over only once the
sensor has a reading.

**Alternatives considered**: Applying `onSensorFailure` right away (the old behaviour: loud, and with `restore` it
takes and hands back the fan for nothing). Waiting forever (a sensor that never appears would leave the fan
uncontrolled by fan2go without a failure state).

**Trade-offs**: Only at the start of `Run` (startup and reload). A sensor that fails later applies `onSensorFailure`
right away, as before. While it waits, the fan runs as its firmware (or the previous owner) left it; if that is a
fixed low PWM, the fan stays there for up to the timeout.

### Persistent PWM write failures: restore and stop after 10 s and 3 attempts

**Decision**: `handlePwmWriteResult` counts consecutive failed writes (`consecutiveFailures`). It logs the first
failure, every 25th and the recovery. If writes keep failing for `pwmWriteFailureTimeout` (10 s, on the
controller's clock) and for at least `pwmWriteFailureMinAttempts` (3) attempts, `UpdateFanSpeed` returns
`ErrPwmWriteFailed`. The update loop then restores the fan once (like on exit), notifies the user and stops. A
successful write resets the series. Leaving the sensor failure state also resets it. A failed write also reads the
control mode at once (see
[Sanity checks switch themselves off](fan-controller-third-party.md#sanity-checks-switch-themselves-off-when-they-cannot-work)):
a fan that a third party switched to automatic mode, where `it87` rejects PWM writes with `EBUSY`, gets its mode back
within about 2 s.

**Why**: Before #552, a failed write was logged every cycle and ignored forever. The fan stayed at whatever speed
it had, and `onSensorFailure: max` can't help when writes fail. Restoring hands the fan to a control path that may
still work (e.g. the BIOS). The minimum of 3 attempts keeps a single write that blocks for a long time (a slow
`cmd` fan) from stopping the controller.

**Who benefits**: Users whose driver gets unloaded, whose device disappears, or who have permission problems.

**Trade-offs**: The thresholds are constants, not config options. A short outage (> 10 s) stops control of the
fan until restart or reload; there is no automatic retry. The restore itself may fail for the same reason the
writes failed.

## State and concurrency

### Controller state

**Decision**: Each controller keeps its state (`controller/status.State`), the time it entered it and the error that
caused it, under `statsMutex`. `GetStatus` returns a snapshot. The Prometheus metric `fan2go_controller_state{id,state}`
and the REST API (`/controller`, `/controller/<fan id>`) show it.

| State | Meaning |
|---|---|
| `stopped` | Not started yet, or stopped cleanly (shutdown, reload, cancelled during startup) |
| `initializing` | `Run` started: sensor warm-up, fan initialization, `setPwm -> getPwm` detection, until the first update |
| `waitingForSensors` | `Run` waits for its curve before touching the fan (up to `fanController.sensorWaitTimeout`), with the curve error |
| `running` | Normal control (set by the first update that could evaluate the curve) |
| `sensorFailureMax` | The curve fails, the fan is held at `maxPwm` (`onSensorFailure: max`, or `restore` that couldn't hand the fan over) |
| `sensorFailureRestored` | The curve fails, the fan was handed back (`onSensorFailure: restore`) |
| `stoppedPwmWriteFailed` | Stopped after `ErrPwmWriteFailed` |
| `stoppedStalled` | Stopped after `ErrFanStalledAtMaxPwm` |
| `stoppedError` | `Run` returned another error (e.g. initialization, manual control, panic) |

- The update loop records the reason when it stops the controller (`stopAfterUpdateError`); `Run` doesn't
  overwrite it when it returns.
- A `Run` that starts again (after a failed reload) starts with `initializing`.
- While the curve fails, every update sets the `sensorFailure*` state again. `running` is only set by an update
  that could evaluate the curve, so a controller whose curve still fails when `Run` starts again re-enters the
  failure state on its first update, without reporting `running` in between: alerts on the failure state don't
  resolve and fire again.
- If the curve recovers but manual control can't be taken again, the state stays `sensorFailureRestored` with that
  error.

**Why**: Before, a fan in a failure state or a stopped controller was only visible in the log and a desktop
notification. Headless users couldn't alert on it.

**Who benefits**: Users who monitor fan2go with Prometheus, and UI clients of the REST API.

**Trade-offs**: The state is per run of the controller; a reload creates new controllers that start at `stopped`.
The metric has one series per state and controller (9 per fan).

### Locking: leaf locks in the fans, snapshots for JSON

**Decision**: Each fan has a `sync.RWMutex` that protects all mutable fields. It is a leaf lock: no sysfs, NVML or
command I/O and no call to another fan method happens while it is held. Paths are copied under the lock, the I/O
runs unlocked, results are stored under the lock. `GetFanRpmCurveData` returns a copy, and so do `LastReadings` and
`PwmLimits` (for the APIs and the statistics). In the controller, `statsMutex` protects the statistics and `targetPwm`,
`curveMutex` protects the curve reference, and `rpmAvgSeeded` is an `atomic.Bool`. Everything else (`lastTarget`,
`minPwmOffset`, failure states) is only used by the update loop.

**Why**: The RPM monitor, the update loop, the statistics collector and the REST API access the same fan from
different goroutines. Several of these accesses were unsynchronized, and copying a `FanConfig` while it changes can
produce torn values (#544). A leaf lock can't deadlock, and slow I/O (a 2 s `cmd` command) never blocks readers.

**Who benefits**: REST API and Prometheus users; maintainers (`make test` runs with `-race`).

**Trade-offs**: A fan's fields can change between two getter calls, so callers must not assume a consistent view
across calls. The "update loop only" rule for most controller fields is a convention documented in comments, not
enforced.

### Reload rebuilds everything

**Decision**: On SIGHUP or a changed config file, the daemon first reads and validates the new config while the
controllers keep running; an invalid config leaves them untouched. While a controller analyzes its fan
(`IsInitializing`), the reload is deferred. Then the daemon stops all controllers (each restores its fan) and the
curve evaluator, and starts new fans, a new evaluator and new controllers (`runOrchestrator`, `applyConfiguration`).
If the new objects can't be created, the old controllers and evaluator are started again with the old config.

`Run` resets the runtime state of a controller at its start (`resetRuntimeState`: failure states, last PWM,
`minPwmOffset`, stall timers, RPM average seed, the control algorithm via `ControlLoop.Reset`), so a restarted
controller controls the fan like a new one. It keeps:

- the fan state from before fan2go first took over the fan;
- whether the fan still has to be handed back (`handbackPending`);
- what it knows about the saved original state in the database (`originalFanStateSaved`,
  `originalFanStateUnusable`);
- the cumulative statistics counters and the log-once flags.

If its last restore was incomplete, that counts as a write (`mayHaveWrittenToFan` starts as `handbackPending`), so
`Run` restores the fan also on early errors. A failed save of the original state is tried again in the next `Run`.

**Why**: New objects don't carry stale state (offsets, overrides, failure states) into a changed config, and the
reload reuses the tested shutdown path.

**Who benefits**: Users who tune their config while fan2go runs.

**Trade-offs**: During a reload, each fan is handed back for about 3.2 s (warm-up plus update delay) before the
new controller takes over. The `minPwmOffset` and runtime sanity check overrides are lost. The new controller takes
its snapshot after the old one restored the fan; if that restore was incomplete, the old controller kept the saved
original state in the database, and the new controller uses it (without a working database, the new snapshot is
fan2go's own state).

## Configuration

| Key | Default | Effect |
|-----|---------|--------|
| `fanController.adjustmentTickRate` | `200ms` | Curve evaluator cycle, so the fan update rate. Must be > 0. |
| `controllerAdjustmentTickRate` | - | Removed in 1.0.0: validation rejects it and shows the `fanController.adjustmentTickRate` that replaces it. |
| `fanController.pwmSetDelay` | `5ms` | Wait before the first read-back during PWM map detection and the analysis ([fan-analysis.md](fan-analysis.md)); in the control loop, the readback window is `max(readbackDelay, pwmSetDelay)` once a readback delay was measured. |
| `fanController.sensorWaitTimeout` | `60s` | Longest wait at the start of `Run` for a valid curve result before the fan is touched; `0` disables it. See [Wait for the curve before taking control](#wait-for-the-curve-before-taking-control). |
| `rpmPollingRate` | `1s` | RPM monitor rate; also the unit of the stall reaction period (3 periods). |
| `rpmRollingWindowSize` | `10` | n of the RPM moving average (α = 1/n). |
| `tempSensorPollingRate` | `200ms` | Added to the 2 s startup warm-up; also sets the default `sensorStaleTimeout`. |
| `sensorStaleTimeout` | max(10s, 10 x `tempSensorPollingRate`) | When a sensor counts as stale, so when `onSensorFailure` applies. See [sensors.md](sensors.md). |
| `fans[].id` | - | Required, unique. Used in logs, the CLI (`--id`), the API and as the key of the saved data in the database. |
| `fans[].curve` | - | Required, the id of the curve that gives the fan's target. |
| `fans[].hwMon.platform`, `rpmChannel`, `pwmChannel` | `pwmChannel`: the channel `fan2go detect` shows for the fan | hwmon fan: platform regex, and the fan by its `rpmChannel`, or only by its `pwmChannel` for a fan without an RPM sensor (`rpmChannel` is -1 then once it is resolved). The resolved sysfs paths (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `hwmonName`, `modalias`) are filled in by fan2go; setting one in the config is an error. |
| `fans[].nvidia.device`, `index` | - | NVIDIA fan: device regex (not empty) and the 1-based fan index of the GPU. Only in builds with NVML. |
| `fans[].file.path`, `rpmPath` | - | File fan: the file that gets the raw PWM value (0..255) and the optional file with the RPM. A leading `~/` is expanded. |
| `fans[].cmd.setPwm`, `getPwm`, `getRpm` (`exec`, `args`) | - | Cmd fan: `setPwm` is required, `%pwm%` in its `args` is the raw PWM value; without `getPwm` the original PWM value is unknown, without `getRpm` the fan has no RPM sensor. |
| `fans[].pwmSetDelay` | `fanController.pwmSetDelay` | Per fan override, a duration. |
| `fans[].controlAlgorithm` | `direct` with `timeConstant: 2s`, `deadband: 1%` | See [control-algorithms.md](control-algorithms.md#configuration). |
| `fans[].neverStop` | `false` | Floor at `minPwm`; with an RPM sensor, stall detection. Validation rejects it on a file or cmd fan whose `minPwm` (else `startPwm`, else 0) is written as raw PWM 0 (directly or through the configured `pwmMap`). |
| `fans[].minPwm`, `startPwm`, `maxPwm` | from analysis (`maxPwm`: full range); without RPM curve data `minPwm` = configured `startPwm`, else 0 | Range for scaling, for every fan type (target values, before the `pwmMap`); validation requires `minPwm`, `startPwm` <= `maxPwm` if set and warns about a `maxPwm` that looks like a raw value of the `pwmMap`; derived values are clamped. |
| `fans[].maxPwmRule` | `fullRange` | `saturation`: an unconfigured `maxPwm` is the saturation point of the fan instead of the full range. A configured `maxPwm` wins. |
| `fans[].useUnscaledCurveValues` | `false` | Skip the scaling to `[minPwm..maxPwm]`. Values between 1 and `minPwm` are raised to `minPwm`, a configured `maxPwm` doesn't cap them. |
| `fans[].pwmMap`, `setPwmToGetPwmMap` | autodetect | See [fan-analysis.md](fan-analysis.md). |
| `fans[].controlMode.active` | `pwm` | Mode written when fan2go takes control: `pwm`/`manual`, `disabled`, `auto`, or an integer >= 0 (0..2 on nvidia fans and cmd fans with `setMode`; validation rejects other integers, also in `onExit.mode`). See [Control modes](fan-controller-handback.md#control-modes-take-manual-control-no-fallback). |
| `fans[].controlMode.onExit` | `restore` | `restore`, `none`, or `mode` and/or `speed` (0..255, through the `pwmMap`). See [Snapshot the original state](fan-controller-handback.md#snapshot-the-original-state-restore-it-exactly-once). |
| `fans[].onSensorFailure` | `restore` | `restore` or `max`. See [Sensor and curve failures](#sensor-and-curve-failures-restore-by-default-max-on-request). |
| `fans[].sanityCheck.pwmValueChangedByThirdParty.enabled` | `true` | Report PWM values that fan2go didn't set (it restores its value either way). |
| `fans[].sanityCheck.fanModeChangedByThirdParty.enabled` | `true` | Re-apply `controlMode.active` if the mode changed. |
| `fans[].sanityCheck.fanModeChangedByThirdParty.throttleDuration` | `10s` | Minimum time between two mode checks. |
| `fans[].sanityCheck.fanStalled.enabled` | `true` | Warn and notify once when a fan without `neverStop` doesn't spin at a target of at least `max(minPwm, 1)`. |
| `fans[].kickStart.mode` | `auto` | `auto`, `fixed` or `off`, see [Kick start from standstill](fan-controller-stalls.md#kick-start-from-standstill). |
| `fans[].kickStart.pwm` | none | Kick PWM value (before the `pwmMap`), 1..255, at most a configured `maxPwm`. Required for `mode: fixed`; with `mode: auto` the first kick value (raised if it fails), and it lets `auto` kick a fan without a working RPM sensor. |
| `fans[].kickStart.duration` | `0` (3 s) | 0..60 s, a unit is required (`3s`). The time a kick is held when fan2go can't read the RPM of the fan (default 3 s, at least 1 s). No effect with a working RPM sensor: the kick is held until the fan spins, `kickTimeout` is derived. |
| `fans[].cmd.setMode`, `getMode` (`exec`, `args`) | - | Cmd fan: `%mode%` in the `args` of `setMode` (required there) is `pwm`, `auto` or `disabled`; without `setMode` the fan has no control mode, without `getMode` (needs `setMode`) the original mode is unknown. See [Control modes of cmd fans](fan-controller-handback.md#control-modes-of-cmd-fans-setmode-and-getmode). |
| `fans[].cmd.setPwm/getPwm/getRpm/setMode/getMode.timeout` | `2s` | Command timeout of `cmd` fans. |

## Constants

Not configurable. The constants of the third-party checks, the stall detection and the kick start are listed on
their pages ([third-party changes](fan-controller-third-party.md#constants),
[stall detection and kick start](fan-controller-stalls.md#constants)).

| Constant | Value | Where |
|---|---|---|
| `defaultStartupSensorWarmup` | 2 s | `internal/controller/controller.go` |
| `defaultStartupUpdateDelay` | 1 s | `internal/controller/controller.go` |
| `pwmWriteFailureTimeout`, `pwmWriteFailureMinAttempts` | 10 s and 3 attempts | `internal/controller/controller.go` |
| `failureLogInterval` | every 25th of a series of failures is logged (also by the third-party checks) | `internal/controller/controller.go` |
| `maxReadbackDelay` | 2 s, the longest readback delay that is measured and stored, so the longest readback window with the default `pwmSetDelay` | `internal/controller/controller.go` |
| `sensorFailureRecoveryHold()` | derived: 2 × `sensorStaleTimeout` | `internal/controller/controller.go` |

## Known limitations and open questions

Limitations of the topics on the other pages are listed there:
[taking and handing back control](fan-controller-handback.md#known-limitations),
[third-party changes](fan-controller-third-party.md#known-limitations),
[stall detection and kick start](fan-controller-stalls.md#known-limitations).

- A stopped controller (`ErrPwmWriteFailed`, `ErrFanStalledAtMaxPwm`, panic) is not restarted, and the daemon keeps
  running even if no fan is controlled anymore.
- Saved analysis data of an nvidia fan in percent (0.16 and older) is converted when its fan controller starts.
  Until then, `fan2go fan curve` shows the RPM curve with percent keys.
- One global update rate for all fans (see [the update loop](#the-update-loop-is-driven-by-the-curve-evaluator-not-by-its-own-ticker)).
- A reload hands every fan back for about 3.2 s and loses `minPwmOffset` (see
  [Reload rebuilds everything](#reload-rebuilds-everything)).
- Without config values, `minPwm` is the measured `startPwm` (see
  [Stall detection and kick start](fan-controller-stalls.md#known-limitations)).
