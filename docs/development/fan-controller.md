# Fan controller (runtime)

fan2go runs one fan controller per configured fan. It takes the value of the fan's curve, runs it through the
fan's control algorithm, maps the result to a PWM value the hardware accepts, writes it, and watches the fan for
stalls, foreign changes and failures. When it stops, it hands the fan back. The code lives in
`internal/controller/controller.go` (`DefaultFanController`) and the fan backends in `internal/fans`
(`HwMonFan`, `NvidiaFan`, `FileFan`, `CmdFan`). The daemon wiring is in `internal/daemon.go` and `internal/factory.go`.

This document covers the controller after the fan is set up. The initial fan analysis, the detection of the
`pwmMap` and `setPwmToGetPwmMap` and their persistence are described in [fan-analysis.md](fan-analysis.md).
The control algorithms (`direct`, the default with a time constant and a deadband, and `pid`) are described in [control-algorithms.md](control-algorithms.md), sensor
polling and staleness in [sensors.md](sensors.md), and curves and the curve evaluator in [curves.md](curves.md).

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
  fan2go controls the fan, the snapshot is also saved in the database (see below).
- `lastTarget` is the last target fan2go wrote, before the `pwmMap`. `targetPwm` is the same value while the
  controller controls the fan (nil otherwise), exposed to the APIs and the statistics through `GetTargetPwm`.
- `minPwmOffset`, `pwmFloorSetAt`, `rpmAvgSeeded` (stall detection); `stallCheckSince`, `stallCheckTarget`,
  `stallReported`, `lastRpmReading`, `rpmSpinSeen`, `rpmReadFailing` (stall check of fans without `neverStop`); `kick`,
  `rpmSample`, `breakawayPwm`, `tachInterval`, `spinUpDelay`, `coastDown` (kick start from standstill); `sensorFailureAction`, `pwmWriteFailures`,
  `thirdPartyPwmChanges` (failure states of the update loop).
- `clock` (`util.Clock`) is the time source for all waits, tickers and timestamps.

Startup timing: `Run` waits `startupSensorWarmup` (2 s) plus one `tempSensorPollingRate`, so the sensor monitors
have taken a few readings before the fan is touched (each sensor is already seeded once at startup, see
[sensors.md](sensors.md)). If the curve still can't be evaluated then, `Run` waits for it up to
`fanController.sensorWaitTimeout` (see "Wait for the curve before taking control"). After the setup, the
update loop waits `startupUpdateDelay` (1 s), then updates the fan once per curve evaluator cycle. With the
defaults, a fan whose analysis is saved is controlled about 3.2 s after start or reload.

## Design decisions

### The update loop is driven by the curve evaluator, not by its own ticker

**Decision**: A central `curves.CurveEvaluator` evaluates every curve once per `fanController.adjustmentTickRate`
and then notifies each controller through a buffered channel of size 1 (`SetCurveCycles`, `Subscribe`). The
update loop reads the stored result with `CurrentResult()` and never evaluates a curve. Only a controller without a
subscription (tests) falls back to its own ticker at `updateRate`. If the evaluator has not evaluated the curve
yet (`curves.ErrCurveNotEvaluated`), the first update waits for the first cycle instead of treating it as a failure.
The evaluator itself is described in [curves.md](curves.md).

**Why**: Before #553, each controller evaluated its curve itself on its own ticker. A curve shared by several fans
was evaluated several times per cycle, which was a data race on stateful curves (PID, staircase) and stepped a
shared PID curve once per fan. Fans that share a curve also acted on values from different moments.

**Who benefits**: Users with curves shared between fans or inside `function` curves, and `pid` curve users.

**Alternatives considered**: An event-driven pipeline and per-fan tick rates were left out of scope (#553).

**Trade-offs**: All fans update at the same global rate. The notification channel drops a notification while the
controller still handles the previous one, so a slow fan (e.g. a `cmd` fan with slow commands) skips cycles
instead of queueing them. The update loop still selects on its own context, so stopping and restoring a fan does
not depend on the evaluator, which the daemon stops only after all controllers (`runOrchestratorCycle`).

### Injectable clock and context-aware waits

**Decision**: All time in the controller goes through `util.Clock` (`SetClock`, default `util.RealClock`). Waits
use `sleepWithContext`, tickers use `clock.NewTicker`. `startupSensorWarmup` and `startupUpdateDelay` are fields
with the defaults 2 s and 1 s. `internal/controller` has no `time.Sleep`.

**Why**: Tests used to sleep for seconds and raced with real tickers, and waits that ignored the context delayed
shutdown (#542). The stall detection (#547) and the PWM write failure timeout (#552) build on the clock. If `Run` is
cancelled during the warm-up, it returns without touching the fan. **Who benefits**: maintainers (fast,
deterministic tests under `-race`); users (shutdown isn't delayed by waits).

**Trade-offs**: The startup delays are not user-configurable. The controller still reads
`configuration.CurrentConfig` directly instead of getting its config passed in (kept on purpose in #542).

### From curve value to PWM value

**Decision**: `UpdateFanSpeed` turns the control loop output into a raw PWM value in fixed steps:

1. Clamp the output to `[0..255]` (logs a warning if it was out of range). NaN and ±Inf become 255. This is a safety net:
   `calculateTargetSpeed` already treats a curve value or a control loop output that is NaN or infinite as a curve
   failure (wrapping `util.ErrNotFinite`), so `onSensorFailure` applies, and resets the control loop in the second
   case. The clamp also keeps the conversions to `int` below in range: `int(math.Round(NaN))` is `math.MinInt64` on
   amd64, which the `pwmMap` mapped to PWM 0 with `useUnscaledCurveValues`.
2. Scale it, unless `useUnscaledCurveValues` is set:
   - output `< 1` and no `neverStop`: PWM target 0 (the fan may stop).
   - otherwise output `[1..255]` is mapped linearly to `[minPwm..maxPwm]`
     (`minPwm + round((output-1)/254 * (maxPwm-minPwm))`). With `neverStop`, an output below 1 is treated like 1.
3. With `useUnscaledCurveValues`, the output is used as is, but a value between 1 and `minPwm` is raised to
   `minPwm`, for every fan type. Only a value that rounds to 0 (below 0.5) stops the fan; in scaled mode, every
   output below 1 does. A configured `maxPwm` doesn't cap unscaled values (see below).
4. With `neverStop`, the target is raised to at least `minPwm + minPwmOffset` (see stall detection).
5. If the fan has to start from standstill, the kick start replaces the target with a higher one for a while
   (see [Kick start from standstill](#kick-start-from-standstill)).
6. `setTargetPwm` maps the target through the `pwmMap` (`applyPwmMapToTarget`) and writes the raw value.

`minPwm`, `startPwm` and `maxPwm` come from the config if set, otherwise from the saved fan analysis
(`AttachFanRpmCurveData`). Without a configured `maxPwm` it is the full range (255), so curve value
255 (100%) is full speed; with `maxPwmRule: saturation` it is the saturation point of the fan (the lowest PWM value
with 98% of the peak RPM, see [fan-analysis.md](fan-analysis.md#maxpwm-is-the-full-range-the-saturation-point-is-opt-in)). Without a configured `minPwm`, `minPwm` is set to the `startPwm` (configured or
measured). Fans without RPM curve data use a configured `startPwm` the same way (see below). The scaling doesn't use `startPwm`
directly: it reaches the targets through that `minPwm`, and it is a kick value (see
[Kick start from standstill](#kick-start-from-standstill)). `Run` logs it and warns if `minPwm > startPwm`. If a derived `minPwm` or
`startPwm` ends up above `maxPwm` (e.g. `maxPwm: 100` and a measured start of 120), `AttachFanRpmCurveData` logs a
warning and clamps (`clampDerivedPwmBoundaries`), so the scaling can't run backwards. A configured value always
wins: with a configured `maxPwm`, the derived `minPwm`/`startPwm` are lowered to it; otherwise the derived `maxPwm`
is raised to the (configured or derived) `minPwm`/`startPwm` (a higher PWM is the safe direction), as far as the
fan allows (255); derived values still above it are lowered. For a fan with `maxPwmRule: saturation`, after
the PWM mappings are known, `Run` raises the saturation point to the first output level that reaches 98% of the peak
RPM (`alignDerivedMaxPwmWithOutputLevels`, see [fan-analysis.md](fan-analysis.md)), and applies the saturation rule saved
by the analysis (`applyMaxPwmRule`): data analyzed by 0.16 or older keeps the `maxPwm` of 0.16 (full speed), and
a fan saved with `fullRange` (no saturation point the analysis could rely on) or `unverified` uses the full range.
The derived `maxPwm` is only the top of the scaling: the fail-safe paths (`onSensorFailure: max` and the `neverStop` stall check) use the configured
`maxPwm`, or full speed (255) without one (`fans.FailSafeMaxPwm`), for every fan type and in both
scaling modes. With a configured `maxPwm`, the top of the scaling and the fail-safe speed are the same value. The
kick is capped at the same value. A fan that has to start from
standstill gets a kick first (see [Kick start from standstill](#kick-start-from-standstill)).

**Why**: Curves describe the cooling demand on a fixed `0..255` (or `0..100%`) scale, independent of the fan.
The controller scales that to the range in which the fan spins, so 1 % means "slowest spinning speed" and 100 %
means full speed (with `maxPwmRule: saturation`: "the fastest useful speed"). The `pwmMap` then handles drivers that accept only some values
or a different range ([fan-analysis.md](fan-analysis.md)). `useUnscaledCurveValues` exists for users who want to
write exact PWM values from the curve.

**Who benefits**: Users who write curves in percent for fans with different or odd PWM ranges.

**Trade-offs**: Three value domains exist side by side (see the table below). Mixing them up caused bugs before
(#541, #543), and the code comments now mark the domain of each value. The `minPwm` the fan uses after an analysis is
really its start PWM, which is higher than needed to keep a spinning fan turning.

| Domain | Values |
|---|---|
| Curve value (`0..255`, `0%..100%`) | curve values, control loop output, `deadband`, `rampUp`/`rampDown` |
| Target (before the `pwmMap`) | `minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, `pwmMap` keys, unscaled curve values, `lastTarget`, `targetPwm` (API), metrics `fan2go_fan_target_pwm` and `fan2go_controller_kick_start_pwm` |
| Raw (written to the device) | `pwmMap` values, `setPwmToGetPwmMap` keys and values, `FanStateSnapshot.PwmValue`, `pwm` (API, the value read back), metric `fan2go_fan_pwm`, `fan2go fan speed <value>` |

### One set of PWM rules for every fan type

**Decision**: `minPwm`, `startPwm` and `maxPwm` follow the same rules for hwmon, nvidia, file and cmd fans. Only
where the values come from differs: hwmon and nvidia fans with RPM curve data derive the values that aren't
configured from it (see above); file and cmd fans aren't analyzed, and hwmon/nvidia fans without RPM curve data
(e.g. without an RPM sensor) have nothing to derive them from (`unanalyzedMinPwm`, `unanalyzedMaxPwm`,
`unanalyzedStartPwm`):

- `minPwm`: the configured value, else the configured `startPwm`, else 0. This is the rule of the analysis too,
  whose `minPwm` is the (configured, else measured) `startPwm`. A configured `minPwm` always wins.
  With `neverStop`, this is the floor of the fan. Validation (`validateNeverStopFloor`) rejects a file or cmd fan
  with `neverStop` whose floor is written as raw PWM 0: with a configured `pwmMap` (`identity`, `linear`, `values`),
  the value it maps the floor to, else the floor itself (no `minPwm` or `startPwm`, or a configured 0; the
  autodetected `pwmMap` is only known at runtime). A curve value of 0 would write raw PWM 0 and stop the fan. A
  `pwmMap` that maps 0 to a spinning value is accepted without `minPwm`. Most of these fans have no RPM sensor that would notice, and with one, the stall
  detection only reacts after the fan stopped. hwmon and nvidia fans aren't checked: whether the analysis gives
  them a `minPwm` depends on their RPM sensor, which is only known at runtime.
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
hwmon fans. The README documented `maxPwm` ("limit the max speed of a fan") for every fan type. Up to 0.16, file and
cmd fans ignored a configured `minPwm`, `startPwm` and `maxPwm`. On these fans a configured `maxPwm` limited the
fail-safe speed (`onSensorFailure: max`) below the normal maximum, so "max" meant less than the curve maximum.

The rule "`minPwm` is the `startPwm` unless configured" used to apply only through the analysis, so an hwmon fan
without an RPM sensor kept `minPwm` 0: with `startPwm: 30` and a low curve value, it got a kick at 30 and then e.g.
PWM 4, where it may stall, and nothing noticed without an RPM sensor. `neverStop` gave it no protection either (floor
`minPwm + minPwmOffset` = 0). Now it gets a steady target of at least 30 (34 for that curve value), and no kick,
because the target is already at `startPwm` (`explicitKickStartLevel`).

Up to 0.16, an unscaled value between 1 and `minPwm` became 0 ("the fan wouldn't spin anyway"). That stopped fans
that would have kept spinning, because the `minPwm` of an analysis is the start PWM, which is higher than the
value that keeps a spinning fan turning. It was the only path where a curve value above 0 stopped a fan. Raising it to
`minPwm` matches the scaled mode and `neverStop`: 0 means off, anything above means at least the lowest spinning
speed.

All three changes only raise targets, except a configured `maxPwm` on file and cmd fans, which now limits them as
configured: the scaled target grows with `minPwm`, unscaled values below it are raised, and the `neverStop` floor and
the stall check (`max(minPwm, 1)`) only move up. Target 0 still stops the fan without `neverStop`.

**Alternatives considered**: Keeping "unscaled values below `minPwm` become 0" for all fan types. File and cmd fans
would then stop at values they ran at before, and most of them have no RPM sensor that would notice. Capping unscaled
values at a configured `maxPwm`: this mode is meant for exact values, so a cap would be a new rule, not a fix.

**Trade-offs**: A fan that ran fine below its `startPwm` (without RPM curve data) now runs faster at low curve values.
Setting `minPwm` explicitly (e.g. `minPwm: 0`) restores the old range, and a `startPwm` above it still kicks the fan
(not for a file or cmd fan with `neverStop`, whose floor must not be written as raw PWM 0).
An unscaled curve that used values between 1 and `minPwm` as "off" now runs the fan at `minPwm`; such a curve has to
use 0 for "off". A file or cmd fan with a configured `maxPwm` now runs slower at every curve value above 1, and
at most at `maxPwm`, which is what the setting asks for.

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
pre-release), `migrateSavedNvidiaPercentData` converts it once, in one transaction: the RPM curve keys and the
`breakawayPwm` with `NvidiaPercentToPwm` (curve keys above 100 were written as 100 %: the lowest of them becomes 255
if there is no key 100, the others are dropped). The saved `setPwmToGetPwmMap` and `pwmMap` are deleted; nvidia fans
have no PWM sensor, so they are computed again (the identity) without writing to the fan. A warning says that the
config values are 0..255 now. A corrupt analysis info counts as missing (loading it deletes it, so every later start
would see it missing too), and the data is converted: if it was in the PWM range already, its curve moves to higher
PWM values, so the fan runs faster, not slower. The analysis saves its info before the curve (in two writes when the
daemon analyzes a fan for the first time), so a curve saved by 1.0.0 never lacks it: if saving the curve fails, the
next start analyzes the fan again.

**Why convert instead of analyzing again**: the analysis stops the fan, and nobody watches it when the daemon starts
(see [Persistence](../reference/hardware-quirks.md#persistence) for the same reasoning). The conversion keeps every measured point
at the same fan speed in percent, so the fan behaves as before, apart from config values that were meant as percent.

**Trade-offs**: Configured PWM values of nvidia fans change their meaning: `maxPwm: 100` was full speed and is 40 %
now. Unscaled curve values (`useUnscaledCurveValues`) change the same way: a plain `50` was 50 % and is 20 % now.
Unscaled percent values (`"50%"` is 127) were clamped to 100 % from `"40%"` on, and now give the speed they name
(`"50%"` is 51 %), so these fans run slower above 39 % too. A `pwmMap` whose values were percent now ends at 40 %.
Validation warns about a configured `maxPwm` of 100 or less (`warnAboutNvidiaPercentMaxPwm`), a configured `pwmMap`
whose highest value is 100 or less (`warnAboutNvidiaPercentPwmMap`) and `useUnscaledCurveValues`
(`warnAboutNvidiaUnscaledCurveValues`) on an nvidia fan; the other keys can't be told apart from intended low values,
so they are only covered by the upgrade notes. Values that count in PWM steps have finer steps on nvidia fans now,
like on hwmon fans: e.g. the `neverStop` stall check raises `minPwmOffset` by about 0.4 % per step instead of 1 %.
Every percent value is still reachable (e.g. 37 % is 92..94), but a percent value written as a plain number has to
be converted; percent curves do that.

### Skip writes that would not change anything, restore any other value at once

**Decision**: If the fan can report its PWM (`FeaturePwmSensor`), `setTargetPwm` compares the reported value with
the value the write would produce (looked up in `setPwmToGetPwmMap`). It skips the write if they match, and writes
otherwise, on the same update. For an unchanged target, that write restores fan2go's value after something else
changed it (or after a read glitch), in both directions. `lastTarget` and `targetPwm` are only updated after a
successful write or a skipped write.

This doesn't depend on `sanityCheck.pwmValueChangedByThirdParty`. The check reads the PWM before each normal update
and only decides what is reported (see the next section); `setTargetPwm` then uses that read instead of reading
again, so the check changes neither which values fan2go writes nor when. Without the check, `setTargetPwm` reads
the value itself.

**Readback window**: while the readback may still show a value from before the last write (`readbackMayBeStale`,
`max(readbackDelay, pwmSetDelay)` after the write; `readbackDelay` is the measured readback delay, see
[fan-analysis.md](fan-analysis.md)), the check doesn't read, and `setTargetPwm` compares the target with the value
written last. Otherwise a write of A, B, A within the delay would read back A for the second A and skip it, so B
would stay. When the target doesn't change, `setTargetPwm` still reads the PWM in the window: a value lower than
every value the readback may still show (`staleFloorPwm`) can't be a stale readback, so it is written again at once
(`restoreLowerPwmInStaleWindow`). Any other value waits until the window has passed. The floor is the lower of the
value written and the value read before the window, lowered by the values written in it, and raised by two reads in
a row in it (the readback moves towards the written value; a single garbage read doesn't raise it). A read of the
written value means the readback caught up: the floor becomes the written value. In a window, fan2go writes again
only for a value other than the one that made it write last, so a readback that always reads lower than written
(an outdated `setPwmToGetPwmMap`, firmware that caps the value) doesn't cause a write on every update. That write
doesn't restart the window.

After a write of the control mode, `setTargetPwm` writes the target without comparing it with the readback first:
a mode write may set another PWM value (nvidia sets its `startPwm`).

**Why**: Another program, the BIOS or a driver with a "virtual" PWM can change the value behind fan2go's back
(#64). fan2go rewrites its value on the next update, as in 0.16: a fan that something else slows down or stops must
not stay there, and writing the same value again after a read glitch is harmless. Updating `lastTarget` only after
a successful write keeps a failed write from being reported as a third party change (#552). The readback window
keeps a driver that reports a written value late (older `nct6687` versions, #272) from causing writes and false
reports, and its floor keeps a third party that writes a low value faster than the window from holding the fan there.

**Alternatives considered**: Holding back the write until a second read confirms the change (#579 for both
directions, #590 for higher values only): it saves one write per read glitch, but a third party that writes its
value every second or two holds the fan there most of the time, and disabling the (reporting) check made fan2go
react faster. Higher values in the readback window are not restored before the window has passed: that would need a
ceiling like the floor, for a value that doesn't slow the fan down.

**Trade-offs**: Every read glitch causes one write of the same value. On a racy Super I/O bus (firmware that
accesses the chip too), every write is a small risk of landing in the wrong register. A third party that sets a
higher value in the readback window, or the same low value twice in it without a read of the written value in
between, keeps it until the window has passed (at most 2 s, or a longer `pwmSetDelay`). A readback that alternates
between the written value and a lower one in the window can't be told apart from a third party: it causes a write
about every other update. A readback that never matches (outdated `setPwmToGetPwmMap`) outside a window causes a
write on every update, as in 0.16.

### Confirm third party changes before reporting them

**Decision**: When `pwmValueChangedByThirdParty` or `fanModeChangedByThirdParty` reads an unexpected value, the
controller doesn't warn or count it as a third party change yet. It remembers the mismatch (`pendingConfirmation`)
and reads the value again on every update. The confirmation delay is `max(readbackDelay, pwmSetDelay, 2 s)`; the
update loop doesn't wait for it. The confirmation only decides the report: the PWM value has been restored on the
update that read it (see above). The control mode is different (see below).

A pending mismatch is resolved like this:

- **Confirmed**: a read after the delay still shows an unexpected value, or a read before it shows one after a read
  of the expected value, without a write of fan2go in between (a value cached by the driver can't change back and
  forth; this catches a third party that writes again faster than the delay). A write of fan2go starts over,
  because a readback that lags behind may show fan2go's previous value after it (e.g. during a ramp). The PWM check
  counts it in `UnexpectedPwmValueCount` (metric `fan2go_controller_unexpected_pwm_values_total`) and warns
  (rate-limited: the first change, every 25th in a row and the recovery).
- **Restored**: a read after the delay shows the expected value after fan2go restored it. That was a read glitch or
  a third party change that the restore undid; fan2go can't tell. It is logged at debug level. Every restore is
  counted in `PwmRestoredBeforeConfirmationCount` (metric `fan2go_controller_pwm_restores_total`,
  at most once per readback window), whether the pending mismatch also saw a new target or not.
- **Repeated restores**: 3 restored mismatches within 60 s (`repeatedRestoreCount`, `repeatedRestoreWindow`) are
  reported as a third party change: one count in `UnexpectedPwmValueCount` and the warning "PWM of `<fan>` was
  changed by third party! fan2go had to restore its PWM value ... 3 times within 1m0s" (rate-limited per series:
  first, every 25th, and an INFO line once there was no restore for 60 s). Then the count starts over. A confirmed
  change resets it, because that one is reported already.
- **Glitch**: a read after the delay shows the expected value and fan2go didn't write in between: counted in
  `PwmReadGlitchCount` / `ControlModeReadGlitchCount` (metrics `fan2go_controller_pwm_read_glitches_total`,
  `fan2go_controller_control_mode_read_glitches_total`). Since every PWM mismatch is restored at once, this only
  happens for the PWM when the restore write failed.
- **Overwritten**: fan2go wrote a new target in between, and no restore: ignored.
- **Readback still settling**: a mismatch whose first read lies between the value fan2go wrote before and the new
  one, within 10 s after that new value (`readbackSettleWindow`, `readbackMaySettle`), is most likely a readback that
  lags behind or ramps towards the new value (no measured readback delay, e.g. for fans analyzed by an older version,
  or a readback that settles more slowly than the measured delay). Its restore doesn't count towards repeated
  restores, and a read that confirms it is only logged at debug level as long as it is still in that range.

A PWM value that can't be read drops a pending mismatch.

**Control mode**: a single unexpected read doesn't write the mode: on a racy bus, the `pwm_enable` write is a
read-modify-write of a configuration register, and a fan in automatic mode is under firmware control, not stopped.
The mode is read again on every update; once a read at least `modeRecheckDelay` after the first one (the measured
readback delay, but at least 1.5 s, the cache period of `it87`) still shows a mode other than the active one and
other than disabled, `trySetManualPwm` writes `controlMode.active`, before the confirmation. Disabled (full speed on
most drivers) is only restored after the confirmation. A restored mode is logged at debug level. Only a confirmed
automatic mode replaces the automatic mode fan2go writes to hand the fan back (hwmon: the last known `pwm_enable`
value >= 2); a glitched read doesn't.
The it87 quirk (`pwm_enable` reads 0 at PWM 255, see [hardware-quirks.md](../reference/hardware-quirks.md)) is resolved by the
fan before the check sees the mode: manual mode at full duty reads as manual PWM, and 0 at any other PWM reads as
disabled. Handing the fan back (`onSensorFailure: restore`) and a new run drop pending mismatches and restore
episodes.

**Why**: On a board with an ITE IT8665 Super I/O whose BIOS also reads the chip (through ACPI/WMI, with the
out-of-tree `it87` driver and `acpi_enforce_resources=lax`), single readings return garbage: both PWM channels of
the chip read the same wrong value, and the next reading is fine again, about once or twice per hour. The BIOS and
the driver most likely race on the index/data register pair of the chip. Without a confirmation, every such reading
was reported. A second read right away doesn't help: `it87` caches the register values for 1.5 s; after 2 s, the
read comes from a fresh update of the driver.

Because fan2go restores the PWM at once, a third party that changes it less often than the confirmation delay is
never confirmed by a second read. Firmware or tools that do that periodically are common (#64, #75, #378), so
repeated restores are reported. 3 within 60 s: a glitch causes at most one restore, so at one or two glitches per
hour, three within a minute happen about once in 3000 glitches (every few months at that rate), while anything that changes the value every 30 s or
faster is reported within a minute or two. Two restores would already be reported about once a day.

**Who benefits**: Users of Super I/O chips that firmware accesses as well: no false warnings. Users with competing
software: a warning, whether it writes every second or every 20 s.

**Trade-offs**: A one-off third party change, or one less often than 3 per minute, is restored but not reported;
it shows up in `fan2go_controller_pwm_restores_total`. A higher value is now restored at once
too, so a one-off raise is no longer reported either. Two garbage reads within one confirmation delay, with a good
read between them, are reported as a third party change. A third party change that fan2go overwrites with a new
target before the confirmation is not reported. With a target that changes on most updates and a measured readback
delay, the check rarely runs (see [fan-analysis.md](fan-analysis.md)). Without a measured readback delay, a stale
readback right after a write can be restored and counted as a restore. PWM reads that fail now and then drop a
pending mismatch each time. A third party that sets a value between fan2go's previous and new value within 10 s
after a target change is not reported for that change. A garbage mode read that a driver caches for longer than `modeRecheckDelay` still writes
the mode once. A fan switched to automatic mode by a third party stays in it for `modeRecheckDelay` plus one update
after the check reads it.

### Sanity checks switch themselves off when they cannot work

**Decision**: `sanityCheck.pwmValueChangedByThirdParty` needs a PWM readback, and
`sanityCheck.fanModeChangedByThirdParty` needs a readable control mode. If the fan lacks the feature, the
controller logs a warning once and calls `fan.DisableSanityCheck`, which sets a runtime override in the fan
config under the fan lock. The REST API shows the effective value, `"enabled": false`.

For hwmon fans, `Supports` reads `pwm` (and `pwm_enable`) up to 3 times before it reports the feature as missing,
and remembers a successful read for the lifetime of the fan, so that expensive reads (e.g. over SMBus) don't run
twice per update. A failed read isn't remembered: the next call tries again, so a transient read error only
affects that one update (or disables the sanity check). A fan whose `pwm` can't be read at all costs up to 3 reads
per call.

`fanModeChangedByThirdParty` reads the control mode at most once per `throttleDuration` (default 10 s), and on
every update while a mismatch is pending. If the mode is not the active one (`controlMode.active`, default pwm; a
driver specific mode >= 3 reads as automatic and matches), it calls `trySetManualPwm` again, which writes
`controlMode.active`: once a read after `modeRecheckDelay` shows an unexpected mode again, and for disabled (full
speed on most drivers; on some, e.g. `oxp-sensors`, it hands the fan to the embedded controller) only after a
confirming read (see "Confirm third party changes before reporting them"). The restore is logged at debug level
only. This check also runs inside `setTargetPwm`, so it covers the max PWM writes during a sensor failure.

A failed PWM write reads the mode at once, regardless of the throttle: `it87` rejects PWM writes with `EBUSY` while
the fan is in automatic mode. Without that, a third party switch to automatic right after a mode check left the
next check 10 s away, and the write failures stopped the controller first (see "Persistent PWM write failures"). Now
the mode is restored `modeRecheckDelay` (at most 2 s) plus one update after the first failed write.

**Why**: Some BIOSes and tools switch `pwm_enable` back to automatic while fan2go runs. The throttle avoids a
`pwm_enable` read and write every cycle. `DisableSanityCheck` replaced `fan.SetConfig(...)`, which swapped the whole
config while the RPM monitor read it (#544).

**Who benefits**: Users whose BIOS or vendor tools take back fan control; `cmd`/`file` fan users (no mode read).

**Trade-offs**: A config reload creates new fan objects, so the override and its warning come back after each
reload. While PWM writes keep failing for another reason, every failed write reads the mode once more; failed mode
reads and failed restores are logged rate-limited (the first, every 25th and the recovery). With
`fanModeChangedByThirdParty` disabled, a fan that a third party switches to a mode that rejects PWM writes stops
the controller after 10 s.

### Control modes: take manual control, no fallback

**Decision**: `takeManualControl` writes `controlMode.active` (default `pwm`) through `fan.SetControlMode`. There
is no fallback to another mode: if the write fails and the fan doesn't read back as manual PWM anyway, the error
(`fan2go can't control the fan: can't switch fan X to control mode pwm (1): <cause>`) is returned. `Run` then stops
with state `stoppedError` and that error (status, `fan2go_controller_state`, `/controller`), hands the fan back
(see below), and the daemon warns and notifies; other fans keep running. If the write fails but the fan reads back
as manual PWM (e.g. a read-only `pwm_enable` that is 1 already), the error is ignored. When the recovery after
`onSensorFailure: restore` can't take manual control again, the fan stays handed back (see "Controller state"). The fan analysis and the
set→get PWM sweep take manual control the same way and fail with that error instead of measuring a fan that fan2go
doesn't control. Fans that cannot write a control mode (file, cmd, hwmon without `pwm_enable`) skip this step. If
the fan has a [known hardware quirks](../reference/hardware-quirks.md) entry with a hint (e.g. `thinkpad_acpi fan_control=1`), the
hint is added to the error.

On hwmon, `SetControlMode` reads `pwm_enable` back to verify it. Any value `>= 2` counts as automatic; the last
automatic value seen (e.g. 5 on nct6775) is remembered and written when fan2go hands the fan back to automatic.
Integer `active` values `>= 3` are written as is. Config validation rejects negative integers (all fans) and
integers `>= 3` on nvidia fans, in `active` and `onExit.mode`. hwmon fans reject a negative mode and nvidia fans a
mode `>= 3` when it is set; on exit that meant full speed and an incomplete restore whose saved state warned on every
start. On nvidia fans a negative mode meant automatic control (use `auto`), on `cmd` and `file` fans the mode has no
effect. A write-only `pwm_enable` (e.g. `dell_smm_hwmon`, #229) is
accepted without verification. Many `it87` chips report manual mode at `pwm` 255 as `pwm_enable` 0; for them, the
[`it87` known hardware quirks entry](../reference/hardware-quirks.md#it87-pwm_enable-0-at-full-duty) makes 0 with `pwm` 255 count
as manual mode (also in the `fanModeChangedByThirdParty` sanity check).

**Why**: fan2go cannot set the speed unless the driver is in manual mode. Up to 0.16.0, a failed write of `pwm`
fell back to `disabled` (`pwm_enable=0`). That fallback came with the first working version (2021, 052cb34) without a
documented reason, and no issue names a device that needs it. Per the kernel hwmon docs and driver sources, `0` is
not supported by `dell_smm_hwmon`, `f71882fg` (`EINVAL`) and `it87` on IT8603E/IT8623E, so the fallback only
replaced the real error with a second one. On most other drivers (e.g. `nct6775`, other `it87` chips) `0` means full
speed, and PWM writes have no effect: the controller kept running and reported the fan as controlled while it ran at full speed. A
controller that can't control its fan must say so.

**Who benefits**: Users whose fan can't be switched to manual mode (missing permissions, `thinkpad_acpi` without
`fan_control=1`): they see the real error, the status shows that fan2go doesn't control the fan, and the fan
stays in its original mode instead of running at full speed. Drivers that reject `0` (`dell_smm_hwmon`, `f71882fg`)
log only the real error.

**Alternatives considered**: Keeping the fallback for drivers where `0` is known to work: on all of them `0` is
full speed without PWM control, which is not "controlled" either. Users who want that can set
`controlMode.active: disabled` explicitly.

**Trade-offs**: On a driver that rejects `1` but accepts `0`, the fan used to run at full speed; now it is handed
back to its original (usually automatic) mode and fan2go doesn't control it. This is a breaking change.

### Snapshot the original state, restore it exactly once

**Decision**: Before touching the fan, `Run` stores a `FanStateSnapshot` (`storeInitialFanState`). Only values
that were read successfully are stored. On every way out of `Run` (cancel, reload, error, panic, stall), the fan is
restored through `restoreControlMode`, which is the single place that resets a fan. A `sync.Once` that `Run`
creates anew on every call (`restoreOnce`) makes sure the normal stop, an update error and a panic restore only
once. What `restoreControlMode` does depends on `controlMode.onExit`:

| `onExit`              | Control mode written                                    | PWM written                                   |
|-----------------------|---------------------------------------------------------|-----------------------------------------------|
| unset or `restore`    | original mode (if known)                                | original raw PWM, unless the mode is automatic |
| `none`                | nothing                                                 | nothing                                        |
| `mode` and/or `speed` | `mode` if set; else the original mode unless it was auto | `speed` through the `pwmMap`; else original PWM unless handing back to auto |

Special cases:

- Original mode unknown, but writable (e.g. write-only `pwm_enable`), default `restore`: switch to automatic and
  write no PWM, because on some drivers a PWM write switches back to manual. Only if that fails, set manual mode at
  the original PWM, if known (`restoreUnknownControlMode`).
- Writing the control mode fails: write the mapped value of 255 instead (full speed).
- The original PWM is unknown (no readback, read failed), but needed (the fan isn't handed back to automatic, and
  `onExit` sets no `speed`): write the mapped value of 255 (full speed). Nobody controls the fan after fan2go, and
  the last speed fan2go set may be low or 0. This counts as a complete restore: the original PWM can't be known
  better. If the original mode is unknown and switching to automatic fails, full speed is written too (like a failed
  mode write: neither handed over nor complete).
- `onExit.speed` and the full-speed fallback go through the `pwmMap` (see "`onExit.speed` is a target value"
  below).
- Errors before fan2go may have written to the fan (`mayHaveWrittenToFan`) don't restore anything, so a fan fan2go
  never touched is not changed by an explicit `onExit.speed`.

**Why**: Leaving a fan in manual mode at the last PWM value after fan2go exits is unsafe: the fan does not react
to temperature anymore. The old snapshot made up values it could not read (PWM 0, mode `disabled`), and restoring
them stopped fans for good (#543). `onExit: none` exists for hardware controllers that remember their last setting
and would otherwise jump to full speed (#416).

**Who benefits**: Everyone who stops or reloads fan2go; fans without PWM readback (no made-up PWM 0 on exit).

**Alternatives considered**: Restoring the PWM before the control mode (#127, like `fancontrol`); instead, the
PWM is only written when the fan is not handed back to automatic.

**Trade-offs**: Fans whose original PWM could not be read run at full speed after fan2go exits, which may be louder
than before fan2go started (set `onExit.speed` to choose the speed). Before, they kept the last speed fan2go set,
which could leave a fan stopped with nobody controlling it. The restore is best effort: failures are
logged, not retried.

### `onExit.speed` is a target value

**Decision**: `controlMode.onExit.speed: N` is a target value like the ones the control loop sets: fan2go writes
`pwmMap[N]`, the same raw value it writes for target `N` while it runs. It is not scaled to `minPwm..maxPwm`, and
`minPwm`, `startPwm`, `neverStop` and kick-starts are not applied to it. The written value doesn't depend on when
the controller stops (`restorePwmMap` in `internal/controller/restore_pwm_map.go`):

- After the `pwmMap` was computed (the normal case): `pwmMap[N]`.
- Before that (stop during the startup or the fan analysis): the `pwmMap` the controller would compute, as far as it
  is known without measuring the fan (`ResolveRestorePwmMap`), in the order `computePwmMap` uses: the configured
  `pwmMap` (identity, values, linear), else the saved one, else the one autodetected from the set -> get PWM map.
  That map is the configured one or the formula of a known hardware quirk, else the saved one, else the one this
  run measured already, else the identity for a fan without PWM readback.
- During `fan2go fan init` (a fresh analysis), the same order is used also after the new `pwmMap` was computed: the
  new maps are only saved if the analysis succeeds, so an interrupted analysis (also by a panic) writes the value the
  next start uses. Once they are saved, the restore uses them.
- If none of these is known: full speed (raw 255), logged as a warning with the cause. This happens if a fan without
  a known map is stopped before its set -> get PWM sweep finished (on its first start, or after the sweep failed),
  or if the saved maps couldn't be loaded when the controller started (e.g. the database was locked) and the run
  didn't load or measure the set -> get PWM map since.

The restore doesn't access the database: the saved `pwmMap` and set -> get PWM map are loaded once when the
controller starts (`loadSavedPwmMapsForRestore`, with the short lock timeout of the original state functions, 5 s),
kept in the controller, and dropped when they are deleted because the known hardware quirks changed and the saved
RPM curve isn't usable (see [Persistence](../reference/hardware-quirks.md#persistence); usable data is kept). The map is
resolved at most once per restore. `ResolveRestorePwmMap` and `LoadRestorePwmMap` (which loads the saved maps with
the same short timeout) can also be used to map `onExit.speed` without a running controller.

Config validation warns (not an error) if the configured `pwmMap` maps `N` to 0 (with the autodetected `pwmMap`: if
`N` is 0), or if `N` is below `minPwm` (else below `startPwm`): the fan may stop after fan2go exits. With an
`onExit.mode` other than manual PWM, the warning says the fan "may" stop, since it may ignore the speed.

**Why**: Before, a stop before the `pwmMap` was computed wrote `N` unmapped. With a non-identity `pwmMap`, the same
config gave two different exit speeds, and the unmapped one could be much lower (e.g. `N = 128` with a `pwmMap`
that maps it to 200). Without a known `pwmMap`, neither `N` nor the unknown `pwmMap[N]` is the higher value in
general: a stepped map can map `N` above or below it. Full speed is never lower than either. The restore runs on
shutdown, where waiting for a locked database (up to 1 minute per access) could exceed the stop timeout of the
service manager and leave the fan in manual mode at whatever value it had, e.g. 0 during the sweep.

**Alternatives considered**: Writing `N` unmapped before the `pwmMap` exists (the old behaviour, inconsistent and
possibly too slow); using the identity in that case (the same). Keeping the original PWM value instead (not what the
user configured). Loading the saved maps on exit (blocks the restore on a locked database).

**Trade-offs**: A fan without a known map that is stopped during its set -> get PWM sweep (or whose saved maps
couldn't be loaded at start) runs at full speed after exit. The saved maps are loaded once more on every start of a
controller (one more database access, skipped if the `pwmMap` is configured).

### Persist the original state until the fan is handed back

**Decision**: The snapshot is also saved in the bbolt database (bucket `fanOriginalState`, keyed by fan id, see
[fan-analysis.md](fan-analysis.md)) while fan2go controls the fan (`internal/controller/original_state.go`):

- Saved right before fan2go may write to the fan (`markMayWriteToFan`: start of the initialization, the set -> get
  PWM sweep, `takeManualControl` in `Run`, and taking control again after `onSensorFailure: restore`). A `Run` that
  stops during the warm-up saves nothing.
- Deleted after a complete restore (`restoreControlModeOnceAndForget`): no write failed, no fallback to full speed,
  no panic. This covers exit, reload, update errors, panics, `fan2go fan init` and `onSensorFailure: restore` if
  the fan was handed over. `onExit: none` counts as complete. If `restore` falls back to `max`, fan2go still controls
  the fan and the entry stays. After an incomplete restore, the entry stays too, and the stopped controller reports
  the error "fan not handed back completely, see the log" in its status (`/controller`).
- On start, `storeInitialFanState` reads the fan as before, then loads the entry. A saved state wins over the
  read one (logged as a warning): the fan is presumably still in the state a killed run left behind. The hwmon
  driver value of the automatic mode is seeded into the fan (`fans.AutomaticControlModeKeeper`), so the restore
  writes e.g. 5 and not 2. Because the fan is not in its original state, the controller also restores it on errors
  or a stop before it touched the fan (`handbackPending`).
- The entry stores a hardware key built from stable config values (hwmon `platform/index/pwmChannel`, nvidia
  `device/index`, file `path`, cmd `setPwm` command), not from resolved sysfs paths, and the part of the fan config
  that is needed to find the device and hand it back (`FanOriginalState.Fan`, see below). An entry belongs to the fan
  if the key matches and, for hwmon fans, the saved identity of the hwmon device (`name`, `device/modalias`, the
  resolved path of the `device` link) matches the device the fan was resolved to (`SavedStateMismatch`). Otherwise the
  read state is used, and the entry is moved out of the way to the key `<id> (<hardware key>)`
  (`keepSavedStateOfOtherHardware`) instead of being overwritten: the exit of the daemon or the next start hands that
  device back, or forgets it if it isn't found. If that key holds the entry of another device already, the next free
  key `<id> (<hardware key>) #2`, `#3`, ... is used. If it holds an entry of the same device (e.g. its hand back was
  incomplete), that one is kept, since it is the earlier and so the more original state, and the entry of the fan id
  is deleted. If the move fails, the entry is treated like one that can't be loaded (neither overwritten nor
  deleted).
- `FanOriginalState.Fan` has its own JSON types (`internal/persistence/original_state_fan.go`, with a `version`),
  not the config types, whose decoding is made for the config file: the device config without resolved sysfs paths
  plus the identity of an hwmon device, `controlMode.onExit`, the configured `pwmMap` and `quirks.enabled`. A fan
  config that can't be read (e.g. another version) doesn't make the entry corrupt: the entry is used without it
  (`FanUnreadable`). When a controller uses an entry (or the start sets the fan to it), the entry is saved again
  with the current fan config if it differs (`saveWithCurrentFanConfig`): entries of older versions without it, and
  entries with the `onExit` or `pwmMap` of the killed run. The original control mode and PWM are kept. So a hand back
  without the controller (e.g. after an incomplete restore, when the daemon exits) uses the current `onExit`.
- With the saved fan config, every start hands back the fans of entries that no controller of the run uses, before
  any controller runs, also when the config is invalid or the fan was removed from it, and all fans if the start
  fails (see "Hand back the fans of an earlier run" in [daemon.md](daemon.md)). The saved commands of `cmd` fans and
  paths of `file` fans are only used if the database file and its directory are owned by root or the user fan2go runs
  as, and not writable by group or others.
- Corrupt entries (unparsable, PWM outside 0..255, control mode other than 0, 1, 2) are deleted and ignored.
- A `controlMode.onExit.mode` that can't be parsed counts as an incomplete restore. A fan that can't write
  its control mode counts as complete (nothing more can be done).
- Entries of fans that are no longer configured are handed back at daemon start, then deleted. If the device
  can't be found, or the entry was saved by an older version without the fan config, they are logged once and
  deleted (see [daemon.md](daemon.md)).
- Database errors never stop a controller. A load error (e.g. the database is locked): the read state is used,
  and this controller neither overwrites nor deletes the entry, so a later run can still use it. The load is retried
  once per `Run`, right before fan2go takes over the fan. A save error: fan2go
  takes control anyway (as before). A delete error: the next run restores to the same state again. These operations
  wait at most 5 s for the database lock, not 1 minute.

**Why**: Before, the snapshot lived in memory only. After SIGKILL or an OOM kill (`MemoryMax=256M` in the unit),
the fan stays in manual mode at the last PWM; systemd restarts fan2go, which took that state as "original" and
"restored" manual mode at a fixed PWM on its next exit. The same happened on reload when the old controller's
restore was incomplete: the new controller snapshotted fan2go's own state. An entry that only exists while fan2go
controls the fan is a precise marker for "not handed back".

**Who benefits**: Users running fan2go under systemd (OOM kills, crashes, hard restarts); hwmon users with a
driver specific automatic mode.

**Alternatives considered**: Treating manual mode at startup as unknown and handing the fan back to automatic
control (wrong for users who keep a fan in manual mode on purpose). A boot id check, so that entries from before a
reboot are ignored (rejected: a warm reboot can keep manual mode, and the saved state is still the one from before
fan2go touched the fan). An `ExecStopPost` helper that restores without a new start (not implemented). A state
file at a fixed path (e.g. in the `StateDirectory` of the unit) instead of the database, so the hand back doesn't
depend on the `dbPath` of the config: the default `dbPath` is in that directory already, the process lock is per
database, and `fan2go fan init` uses the same entries; only a config error with another `dbPath` in a config file that
others can change is not covered (the hand back then uses the default `dbPath`).

**Trade-offs**: A fan left behind by a killed run is only handed back when fan2go starts the next time, not right
after the kill (systemd restarts it after 10 s). If the user changes the fan state between the kill and the next
start, the saved state still wins. A configured fan whose controller uses its entry is only set to its saved state at
the start, not handed back like on exit, until its controller takes over. `onExit` only counts there where the saved
state doesn't say what to write: with `none`, a fan whose original PWM is unknown and that isn't handed back to
automatic control is left untouched instead of being set to full speed (the loud burst `none` is chosen to avoid); a
known original state is still written. `speed` replaces an unknown original PWM, which is written as full speed
otherwise. The hand back at
the start maps `onExit.speed` like a stop before the `pwmMap` was computed (configured, else saved, else full speed);
a `pwmMap` that would only be measured is not known there.
Without a working database, the behaviour is the old one. A fan whose restore always fails (e.g. a driver that
rejects automatic mode) keeps its entry, so every start logs the "didn't hand the fan back completely" warning; the
saved state is still its true original. `fan2go fan --id <id> reset` hands such a fan back once more and deletes the
entry (also for a fan that is not configured anymore). `fan2go fan init` refuses to run while the daemon uses the same database
(see [fan-analysis.md](fan-analysis.md)), so it can't use and delete the daemon's entry.

### Panics, signals and hanging commands must not skip the restore

**Decision**:

- `Run`, the RPM monitor and the update loop recover panics, log them with a stack trace and return them as
  errors. The update loop restores right away, because it is the only goroutine that writes to the fan. A panic in
  the RPM monitor stops the update loop first, and `Run` restores after `g.Run()` returns, so an in-flight
  `SetPwm` can't land after the restore. A panic inside the restore is logged too.
- On an update error, the fan is restored first and the user notified afterwards (`stopAfterUpdateError`), so a
  hanging notification (D-Bus, `systemd-run`) cannot delay the restore.
- The signal handler keeps its subscription until the process exits. Further SIGINT/SIGTERM/SIGHUP during shutdown
  are logged and ignored (`ignoreSignalsDuringShutdown`). Only SIGKILL forces an exit.
- `cmd` fan commands have a timeout (`timeout`, default 2 s). On timeout, the whole process group is killed, and
  a 500 ms wait delay bounds waiting for output held open by background processes.
- A failing controller only stops itself. The daemon logs and notifies ("Fan Controller: <id>"), and other fans
  stay controlled.

**Why**: Before #548, a second Ctrl-C crashed the process (`panic: send on closed channel`), a non-executable
`cmd` crashed the daemon, a background process could block a command (and the restore) forever, and any panic
left all fans in manual mode.

**Who benefits**: People running fan2go headless under systemd; `cmd` fan and sensor users.

**Trade-offs**: SIGKILL and OOM kills still leave the fan at its last PWM until the next start hands it back (see
above, and "Hand back the fans of an earlier run" in [daemon.md](daemon.md)). After a power loss, the firmware resets
the fan; the next start still finds the saved state of the run that was interrupted and handles it the same way.
Ctrl-C twice still waits for the restore. A stopped controller stays stopped until restart or reload.

### Sensor and curve failures: `restore` by default, `max` on request

**Decision**: A curve that can't be evaluated does not stop the controller. Causes: a stale sensor (no successful
reading for `sensorStaleTimeout`, or never read, e.g. an hwmon sensor whose device hasn't appeared yet; see
[sensors.md](sensors.md)), a sensor that was skipped at startup or reload ("sensor not found", until the next reload), a failed sub-curve, a panic in the curve, or a curve value
or control loop output that is NaN or infinite.
`handleCurveFailure` applies `onSensorFailure` and returns `ErrCurveEvaluation`, which the update loop ignores; the
next cycle tries again.

- `restore` (default, `FanConfig.GetOnSensorFailure`): hand the fan back once, with the same logic as on exit. It
  only counts as success if the fan ends up in a control mode other than manual PWM (`restoreControlMode` returns
  `handedOver`). Otherwise (`onExit: none`, only `onExit.speed`, original mode manual, mode unknown or not writable,
  e.g. `file` and `cmd` fans, original state never captured), the fan is set to the fail-safe speed like `max`, and
  the failure state is `max`. The restore writes the original mode and PWM value before that, in the same update. If
  writing the original control mode fails, `restoreControlMode` sets full speed itself, but doesn't count that as
  handed over: the mode didn't change, and nobody else keeps the fan at full speed (the EC, the driver or another
  tool may lower it). So this is a fallback to `max` as well: fan2go writes the fail-safe speed on every cycle, the
  state is `sensorFailureMax`, `restoreOnce` is armed again, and a stop restores the fan again.
- `max`: write the fail-safe speed (the configured `maxPwm`, else 255; through the `pwmMap`) on every
  cycle while the failure lasts. The saturation point (`maxPwmRule: saturation`) is not used: it is below full speed. A failed write is
  logged once per failure state, and it does not count towards the PWM write timeout.
- Recovery (`recoverFromCurveFailure`): after `max`, normal control resumes on the first update that can evaluate
  the curve. After `restore`, the curve must be evaluable in every update for `sensorFailureRecoveryHold` (twice the
  `sensorStaleTimeout`, so 20 s by default while `tempSensorPollingRate` is at most 1 s) first. The hold has no upper
  limit: with a long `sensorStaleTimeout` (e.g. 5 min for a slow `cmd` sensor), the fan stays with the firmware for
  twice that time after each failure. A failure in between starts the hold over
  (`curveEvaluableSince`). Meanwhile the fan stays handed back, and the state stays `sensorFailureRestored` with an
  error that names the hold time. Then fan2go saves the original state again (`markMayWriteToFan`), arms a
  new `restoreOnce` and takes manual control again (like at startup). After that, it resets `pwmFloorSetAt`, so a
  `neverStop` fan that the firmware stopped meanwhile gets the full reaction period to spin up before its `minPwm` is
  raised, like at startup. If taking manual control fails, the fan stays handed back, the
  state stays `sensorFailureRestored` with the error, and fan2go tries again on every cycle. The first failed
  attempt is warned about and notified once; the following ones are only logged at debug level. Only after manual
  control was taken again (logged once), a later failed attempt notifies again; a new curve failure in between
  doesn't (its error replaces the one in the state). `restoreOnce` is armed before the attempt, because the failed
  write may have changed the fan anyway. A stop while the fan stays handed back therefore runs the usual restore
  (see "Snapshot the original state"): it writes the original mode (or `controlMode.onExit`) again, falls back to
  max speed if that fails, and deletes the saved original state if the restore is complete, instead of leaving it
  in the database.
  Before that, `calculateTargetSpeed` makes the control loop continue from the fan's speed: `Preset` at the curve
  value 255 (with `useUnscaledCurveValues`: the fail-safe speed) after `max`, `Reset` (start at the target) after `restore`. So the fan comes down from max
  (with the time constant or ramps of the control algorithm) instead of jumping (see [control-algorithms.md](control-algorithms.md)).
- Entering the failure state is logged and notified once, after the fan is in a safe state. Recovery is logged
  once, and so is a recovery that can't take manual control again (see above). The stall detection is paused while the curve fails, because `UpdateFanSpeed` returns before it.

**Why `restore` is the default**:

- It is what fan2go 0.16 did for curve errors: an error of `UpdateFanSpeed`, including a curve error (a PID curve, a
  curve whose sensor was not found), handed the fan back to its original mode. 0.16 had no stale detection: a sensor
  that stopped delivering readings kept its last value, and the fan kept following the curve with it. The maintainer described this as the design in
  #415: "If a failure occurs during runtime the fan is restored to its original state as configured". #551 had
  made `max` the default; 1.0 returns to the hand-back, but keeps the controller running, so control resumes when
  the sensor recovers (0.16 stopped the controller until a restart).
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
mode (`pwm_enable` on hwmon), a read-modify-write that is risky on racy Super I/O buses (see "Confirm third party changes before
reporting them"), and each hand-back notifies the user. Twice the timeout needs at least two readings in a row that are at most
`sensorStaleTimeout` apart. The hold costs nothing in safety: the firmware controls the fan meanwhile. `max` has no
hold time: its recovery doesn't switch the control mode, and keeping a fan at full speed longer than needed is
only loud.

**Who benefits**: Users with GPUs that power down or appear late at boot, removed or sleeping disks, flaky `cmd`
sensors, unloadable drivers: their fans follow the BIOS instead of running at full speed.

**Alternatives considered**: `max` as the default (#551): it can't overheat anything, but it is loud for the normal
sensor losses above, and it departs from 0.16. Keeping the last speed (not safe if the temperature rises); handing
back with a fixed PWM value (not fail-safe, so `restore` falls back to `max`). A hold time for `max` as well (not
needed, see above). A hold time that grows with every flap (more state for little gain over a fixed hold).

**Trade-offs**: `restore` relies on the firmware curve. Some boards' automatic mode is poor, and a BIOS curve usually
follows the CPU temperature only: a case fan that fan2go drives from a GPU sensor may stay slow while the GPU is
under load and its sensor is gone. Users who want full cooling whenever a sensor fails set `onSensorFailure: max`.
After the sensor recovers, the fan stays with the firmware for the hold time (20 s by default). While handed back,
a `neverStop` fan follows the firmware and may stop there (e.g. a zero RPM mode of the BIOS); fan2go 0.16 did the
same. Users who need the fan to keep spinning set `onSensorFailure: max`. A sensor that
flaps with `max` notifies on every flap. A sensor that flaps with `restore` keeps the fan handed back as long as it
flaps.

### Wait for the curve before taking control

**Decision**: After the sensor warm-up, `Run` checks the result of the fan's curve (`waitForCurve`). If it can't be
used (an error, or not finite), the controller waits on the curve evaluator's cycles until it can, at most
`fanController.sensorWaitTimeout` (default 60 s), before it touches the fan: before the analysis, the `pwmMap`
detection and taking manual control. The state is `waitingForSensors` with the curve error. When the curve
recovers, `Run` goes on as usual. After the timeout, it logs a warning and goes on too: the first update then applies
`onSensorFailure`. A stop while it waits returns without touching the fan. `0` disables the wait.

**Why**: A sensor whose driver is still initializing during boot (amdgpu registered its hwmon device 2 s after
fan2go started) made `onSensorFailure: max` run the fan at full speed, although nothing was wrong: the fan was
under the control of its firmware until then, and could just stay there a few seconds longer. Together with the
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
control mode at once (see "Sanity checks switch themselves off when they cannot work"): a fan that a third party
switched to automatic mode, where `it87` rejects PWM writes with `EBUSY`, gets its mode back within about 2 s.

**Why**: Before #552, a failed write was logged every cycle and ignored forever. The fan stayed at whatever speed
it had, and `onSensorFailure: max` can't help when writes fail. Restoring hands the fan to a control path that may
still work (e.g. the BIOS). The minimum of 3 attempts keeps a single write that blocks for a long time (a slow
`cmd` fan) from stopping the controller.

**Who benefits**: Users whose driver gets unloaded, whose device disappears, or who have permission problems.

**Trade-offs**: The thresholds are constants, not config options. A short outage (> 10 s) stops control of the
fan until restart or reload; there is no automatic retry. The restore itself may fail for the same reason the
writes failed.

### `neverStop` stall detection

**Decision**: For a fan with `neverStop: true` and an RPM sensor, the update loop treats the fan as stalled when
its RPM average is below 50 RPM (`fans.IsRpmLikelySpinning`) while the target is unchanged since the last update
and the average has been seeded. It then raises `minPwmOffset` by 1 and the target by 1. After the first update
and after each raise, the fan gets 3 `rpmPollingRate` periods to react (`minPwmIncreaseRpmPollingPeriods`,
`hadTimeToReactToPwmFloor`). The floor can rise above a saturation point used as `maxPwm`. If the fan is still stalled at the
fail-safe speed (the configured `maxPwm`, else 255), `UpdateFanSpeed` returns
`ErrFanStalledAtMaxPwm`, and the controller restores the fan and stops. The offset is in the statistics
(`MinPwmOffset`, `IncreasedMinPwmCount`), but it is not persisted. The first detection of a run, or the first since
the fan was last seen spinning (RPM average at least 50 RPM), counts one stall in `StallCount`
(`neverStopStallCounted`, `countNeverStopStall`), whether it raises the offset or stops the controller at the
fail-safe speed: further raises during the same stall don't count again. So `StallCount` counts the stalls of every
fan with an RPM sensor, with and without `neverStop`. Unlike `checkStall`, this path counts regardless of
`rpmReadFailing` and `sanityCheck.fanStalled.enabled`: it counts exactly when it raises the offset or stops the
controller. Without an RPM sensor, `neverStop` only sets the PWM floor, and fan2go logs a warning at
startup.

Like `checkStall` and the kick start, the raise requires a credible tach (`tachIsCredible`). A fan that reads 0 RPM
at its floor while its tach hasn't been seen working (no spinning point in the measured RPM curve of a hwmon or
nvidia fan, no spinning reading in this run; file and cmd fans until they read a spinning value) may be stopped, or
may have no tach signal. fan2go can't tell which, so it probes once per run (`startNeverStopTachProbe`,
`continueNeverStopTachProbe`): it sets `fans.FailSafeMaxPwm` for `kickTimeout`, or until the RPM monitor reads the fan
spinning. If it does, the tach is credible from then on, the fan gets its floor and its reaction period, and the
detection above applies. If it doesn't, fan2go warns once and doesn't raise the offset or count a stall for this fan
(`neverStopNoTach`, kept across an error restart of the controller like `kick.disabled`, reset by a reload) until
the RPM monitor reads the fan spinning. The probe lasts `kickTimeout`: at least 4 s, 5 s with the defaults, and
longer with a slower `rpmPollingRate` (the tach interval is at least `rpmPollingRate`; about 17 s at `5s`). A curve
failure (`handleCurveFailure`, which may hand the fan back and take it over again) or a kick start supervision
(`UpdateFanSpeed`) interrupts it without a verdict (`abortNeverStopTachProbe`): the fan gets its reaction period, and
the probe runs again if the fan still reads 0 RPM. A third-party PWM change doesn't interrupt it: fan2go writes the
probe value again on the next update, and a readback that lags behind the jump to the fail-safe speed would otherwise
abort every probe. After 2 interrupted probes in a run (`maxNeverStopProbeAborts`), fan2go warns and gives the fan
the step-by-step raise instead (`neverStopProbeGaveUp`), so a repeated interruption can't leave it without a verdict
and without a raise. With `kickStart.mode: off` (e.g. a pump), there is no probe (no burst of a higher PWM value):
the offset is raised step by step as above, also without a credible tach, so a stopped fan isn't left at a floor
that doesn't start it; a fan without a tach signal then ends at the fail-safe speed and is handed back, as before. A fan that stands still when the controller starts is kicked
first (see [Kick start from standstill](#kick-start-from-standstill)); the detection is paused during the kick and
gives the fan its reaction period after it, so the offset is only raised if the kicks didn't start the fan.

**Why**: The old check was `avg <= 0`. An exponential moving average never reaches 0 from a positive value, so
the detection never fired for hwmon and nvidia fans, while file and cmd fans reacted to a single 0 reading (#547).
The reaction period replaced a hack (`SetRpmAvg(1)`) that overwrote the measured value, and it keeps a fan that
starts from standstill (zero-RPM mode) from being bumped at every start or reload.

**Who benefits**: Users who rely on `neverStop` to keep a CPU fan or pump spinning.

**Trade-offs**: A fan whose tach signal worked and then reports 0 RPM although the fan spins ends up at `maxPwm` and
then uncontrolled; fan2go logs a hint to check the tach or disable `neverStop`. A fan with a tach that was never seen
working gets `kickTimeout` at `maxPwm` once per run (the probe) instead of a ramp to full speed and a hand-back (about
10 minutes with a WARNING per step, then an uncontrolled fan); with `kickStart.mode: off`, or after 2 interrupted probes, it still gets the ramp. If the probe reads 0 RPM, fan2go can't keep that fan
from stopping, like a fan without an RPM sensor. Detection is slow on purpose: from 1000 RPM with the
defaults it takes 29 s until the average is below 50 RPM, plus 3 s per step. The check only runs while the target
is constant, so a target that alternates between two values (e.g. PID jitter) mostly skips it (#547). The default
control algorithm (low-pass plus deadband) keeps the target constant while the curve value jitters by less than
1 %, so the check runs; a ramp or a low-pass pauses it while the target changes. The floor `minPwm + minPwmOffset`
is applied after the control algorithm, so smoothing can't push a fan below it. The step is
1 in the pre-`pwmMap` domain, so with a coarse `pwmMap` many steps may not change the raw value at all.

### Stall check for fans without `neverStop`

**Decision**: For a fan without `neverStop` that has an RPM sensor, `checkStall` (called by `UpdateFanSpeed` after
the write) warns and notifies once when the fan doesn't spin although it should. All of these must hold:

- the target of the update (before the `pwmMap`) is at least `max(minPwm, 1)`, it was written successfully, and
  the `pwmMap` doesn't map it to 0;
- the fan had 3 `rpmPollingRate` periods to react to the target (`stallCheckSince`, the same reaction period as
  for `neverStop`). The period starts when the target reaches that range, and again on every change of the target
  to or from `max(minPwm, 1)`. A target that changes above it doesn't restart it: the fan was spinning before. It
  also restarts after a curve failure (the fan may have been handed back), when the PWM value was changed by a
  third party (`pwmValueChangedByThirdParty`), and when the control mode had to be set again
  (`fanModeChangedByThirdParty`): something else may have stopped the fan;
- the RPM average is seeded and below 50 RPM (`fans.IsRpmLikelySpinning`), and so is the last RPM reading, and
  the last RPM reading didn't fail (the average is frozen while it fails);
- the tach is credible (`tachIsCredible`): the RPM curve of an analyzed fan (hwmon, nvidia) has a point with at
  least 50 RPM, or the RPM monitor read at least 50 RPM in this run of the controller (`rpmSpinSeen`). The curve
  data of file and cmd fans is a fixed linear curve, not a measurement, so it doesn't count.

The warning names the RPM, the target, `minPwm` and how long the fan had to react, and suggests what to check.
It is reported once per stall (`stallReported`) and counted in `StallCount` (metric
`fan2go_controller_stalls_total`). When the RPM average is at least 50 RPM again, fan2go logs the recovery at INFO;
the next stall is reported again. A target of 0 (or below `minPwm`) in between doesn't end the stall, because fan2go
can't see whether the fan would spin. The check changes neither the PWM value nor the controller state. It is
paused while the curve fails (`UpdateFanSpeed` returns before it) and starts over on every run (reload): a stall
that lasts is reported again, and the tach has to be seen working again.

It is configured with `sanityCheck.fanStalled.enabled` per fan (default `true`). Fans with `neverStop` are never
checked here, whatever the config says: their own stall detection (above) raises the PWM and notifies when the fan
stalls at `maxPwm`, so a fan is never reported by both. Both count their stalls in `StallCount`, once per stall.
Fans without an RPM sensor (`cmd`/`file` fans without an RPM source, NVIDIA fans that can't read the RPM) are never
checked.

**Why**: The only stall check used to be the `neverStop` one. A fan without it could read 0 RPM even at `maxPwm`
while the controller reported `running`, without a log line or notification. Typical causes are a broken or blocked
fan, or a configured `minPwm` below the PWM the fan needs to start (with `kickStart.mode: off`, or a kick that
didn't start the fan).

**Who benefits**: Users without `neverStop` who want to know that a fan stopped working.

**Alternatives considered**: Raising the offset like `neverStop` (it would stop the controller at `maxPwm`, which
breaks setups with an RPM input that has no tach connected). A start kick is a separate feature (see below). Only checking the RPM average would report a fan that spins up slowly (e.g. 100 RPM after a start, the
average needs about 7 polls to reach 50 RPM), so the last reading must show a stopped fan too.

**Trade-offs**: A fan that a third party (e.g. the device firmware) stops on purpose while fan2go writes a positive
PWM value is reported; disable the check for it. A tach that worked once and then fails with 0 RPM is reported as a
stall. Like for `neverStop`, the first report takes a while: from 1000 RPM with the defaults, the average needs 29 s
to drop below 50 RPM. A target that alternates at `minPwm` (e.g. PID jitter) keeps restarting the reaction period,
and so does a fan whose reported PWM never matches the expected value while `pwmValueChangedByThirdParty` is on.

### Kick start from standstill

**Decision**: Every start of a fan from standstill is supervised for a short while. A fan that stands still gets a
kick: a higher PWM value until it spins, then its normal target (`kickStart` in `internal/controller/kick_start.go`,
issue #30). `UpdateFanSpeed` calls it after the scaling and the `neverStop` floor, before the `neverStop` stall
detection and the write.

When the supervision starts (all must hold):

- the new target (before the `pwmMap`) should make the fan spin: it is above 0, and the `pwmMap` doesn't map it to 0;
- the last target didn't, or there is none yet in this run of the controller (first update after a start or reload).
  A target that changes while the fan is supposed to spin never starts a supervision, even if the fan stopped: that
  is a target below what the fan needs to keep spinning, and kicking it would make it start and stop over and over.
  The stall checks handle that case. The supervision is armed again only by a target that stops the fan;
- the fan has an RPM sensor that has been seen working: an analyzed fan (hwmon, nvidia) whose RPM curve has a
  spinning point, or any fan that the RPM monitor saw spinning in this run (the curve data of file and cmd fans is
  not measured). For fans without one, see below.

How a start is supervised:

- **Kick right away** if a direct RPM reading and the last 2 samples of the RPM monitor all show standstill (below
  50 RPM, `fans.IsRpmLikelySpinning`), and the kick value is above the target and configured or measured (not the
  fallback, `kick.levelGuessed`: then the target is always watched first, see below). At the first update of a run, the
  monitor usually has only one sample: the start is watched instead, and a fan that stands still when fan2go starts
  is kicked about 3–6 s later.
- **Otherwise the target is set and watched** (`kickPhaseWatching`): a single reading can be stale (a driver that
  caches the tach value), show a coasting fan, or be garbage (e.g. another program reading the same chip at the same
  time: one reading of all channels was wrong, 57 RPM for a fan at 800 RPM). If 2 samples in a row, taken after the
  fan could react (`responseDelay` after the write), show standstill, the fan is kicked. This also covers a kick
  value that isn't above the target (e.g. `kickStart.pwm` at `minPwm`): the target is tried first, and if it doesn't
  start the fan, `mode: auto` kicks one step above it. It also covers a fan without a measured breakaway and without
  an explicit kick value: the fallback kick value is a guess, so it is only used once the target didn't start the
  fan.
- **During a kick** (`kickPhaseKicking`), the kick value is held until 2 samples in a row, taken after the readback
  delay, show the fan spinning. A single spinning reading doesn't end it. Then the target is written through the
  normal path (the control algorithm kept running during the kick), and the start is watched again. There is no ramp
  from the kick value down to the target: the fan slows down by its inertia. A kick that starts the fan takes 1–3 s,
  depending on the fan and its tach.
- **A start succeeds** once 2 samples in a row, taken after the coast-down allowance plus the response delay, show
  the fan spinning at its target. A fan that slowly coasts to a stop is still seen spinning before that. Without such
  samples, the supervision ends unjudged after `coastDown + 2 × watch window`.
- **A fan that stops at its target after a kick made it spin** didn't fail to start: the target doesn't keep it
  spinning. It wasn't up to speed yet, or the target is below the PWM value that keeps the fan spinning (e.g. a
  configured `minPwm` that is too low). It gets one more kick in this start, one step higher (`mode: fixed`: at the
  same value). If the fan then keeps spinning, `mode: auto` uses that value for later starts. If it stops again, the
  start ends, and fan2go warns once per run that the target is below what keeps the fan spinning (raise `minPwm`, or
  set `neverStop: true`). Starts at that target or below aren't supervised for the rest of the run (`tooLowTarget`,
  kept across an error restart of the controller, reset by a reload); a higher target, e.g. after `minPwm` was raised
  or the `neverStop` floor rose, is supervised again. Neither counts as a failed kick, raises the kick value by
  itself, or disables the kick start: a too-low target costs at most 2 kicks per run, never an escalation to full
  speed.
- A kick that didn't start the fan counts as failed after `kickTimeout`, and only if 2 samples in a row show the fan
  standing still and reading the RPM doesn't fail. While the samples can't judge the kick (reading the RPM fails, or
  they disagree), it is held, but at most `3 × kickTimeout`: then the fan gets its target unjudged, like a fan
  without an RPM sensor.
- A target that stops the fan ends the supervision; it doesn't count as failed. A curve failure ends it too, the
  `onSensorFailure` action decides the PWM value then.
- A kick is counted and its timer starts only after the write succeeded. A failed write changes nothing.

The RPM monitor stores each new reading as one immutable sample (`rpmSample`: value, time, the number of samples in
a row with the same state, the time of the previous one), so the update loop never mixes the value of one reading
with the time of another. A reading other than 0 that repeats the value of the last sample within 3/4 of the tach
interval (at least 2.5 s, at most 5 s) is not a new sample: a driver that caches the RPM value reports the same
sample (also a wrong one) again, while the value of a spinning fan changes from one tach update to the next. A
reading of 0 is always a new sample, so a stopped fan is seen at once, also with a slow tach. Samples are judged by
the time they were taken, not by their number: a sample taken before the fan could react doesn't count (for a
standstill verdict, the last sample must be taken after `responseDelay`, the one before after `responseDelay -
tachInterval`). Samples taken between two updates count too (an update loop slower than the RPM monitor).

Timing (derived from what the analysis measured, see
[fan-analysis.md](fan-analysis.md#measure-the-breakaway-pwm-value); defaults for data without it):

- `tachInterval` = the measured tach update interval (default 1 s), at least `rpmPollingRate`;
- `responseDelay` = readback delay + spin-up delay (measured, default 2 s) + `tachInterval`;
- watch window = `responseDelay + 2 × tachInterval` (5 s with the defaults);
- `kickTimeout` = max(watch window, 4 s). `kickStart.duration` doesn't change it: with a working RPM sensor a kick is
  held until the fan spins, and the timeout only decides when to try a higher value. An RPM source that updates
  more slowly than `rpmPollingRate` (e.g. a cmd or file fan whose RPM value is refreshed every few seconds) is covered
  by setting `rpmPollingRate` to at least its update interval, or by `fan init` measuring the tach interval (hwmon,
  nvidia); otherwise a kick may count as failed early, which only raises the next kick by one step;
- `coastDown` = the longest coast-down time measured by the analysis (default 5 s, at most 30 s): the allowance
  before spinning samples confirm a start.

Measured values above their limits (10 s; coast-down 30 s) are capped, and logged at INFO.

The kick value (before the `pwmMap`):

- `mode: fixed` uses `kickStart.pwm`.
- `mode: auto` uses, in this order, `kickStart.pwm`, a configured `startPwm` above `minPwm` (its documented meaning
  is "the lowest PWM value at which the fan starts from standstill"; at or below `minPwm` it can't be a kick, since
  every spinning target is at least `minPwm`, the same rule as for fans without a working RPM sensor), the breakaway
  PWM value measured by the analysis plus a margin of 1/32 of the full range (8), or, without a measured value (data
  from an older version, `fan init` not run yet), `startPwm + (max - startPwm) / 4`. That last value is a guess: it is
  only used after the target didn't start the fan. The first kick value of a run is logged at INFO once the fan is
  kicked.
- Every kick is at most `fans.FailSafeMaxPwm` (the configured `maxPwm`, else full speed). The target is written
  instead of the kick value if it rises above it. On it87 chips that report `pwm_enable` 0 at PWM 255 (see
  [hardware-quirks.md](../reference/hardware-quirks.md)), a kick at full speed is not mistaken for a third party.

When a start fails:

- `mode: auto` raises the kick value by 1/8 of the full range (32; at least to the next value with
  another raw value in the `pwmMap`) and kicks again right away, up to `fans.FailSafeMaxPwm`. The raised value is
  kept for the rest of the run, so later starts use it at once. After 5 kicks in a row that started the fan at the
  first attempt, a raised value is lowered by half a step again: never below the first value of the run, and never
  to (or within half a step above) a value that failed in this run.
- If even the kick at `fans.FailSafeMaxPwm` fails, `mode: auto` gives up: it logs a warning and doesn't kick the fan
  again until its config is reloaded or fan2go restarts (this survives the restart of the controller after an error).
  A broken tach would otherwise get a full-speed burst at every start. The fan gets its target, and the stall checks
  take over.
- `mode: fixed` doesn't raise `kickStart.pwm`: it logs a warning and the fan gets its target.

Fans whose RPM can't be checked (no RPM sensor, or one not seen working): fan2go can't see standstill, so it assumes
it at every start from a stopping target and at the first update of a run. With an explicit kick value (`mode: fixed`,
or `mode: auto` with `kickStart.pwm` or a configured `startPwm` above `minPwm`), the fan is kicked at it for
`kickStart.duration` (default 3 s, at least 1 s). `startPwm` is compared with the `minPwm` that the target is scaled
to. Without a configured `minPwm`, a configured `startPwm` is also the `minPwm` for every fan type, so it doesn't kick
the fan: the target is already at least `startPwm`. Without an explicit kick value, `mode: auto` doesn't kick it and
logs that once at INFO, pointing to `kickStart.pwm` and `mode: fixed`. That log is skipped if a configured `startPwm`
is at or below `minPwm`: such a fan needs no kick.

Interaction with the other checks:

- While a start is supervised, neither the `neverStop` stall detection (and its `minPwm` raise) nor `checkStall` run.
  When the supervision ends, both give the fan their full reaction period again (`pwmFloorSetAt`,
  `restartStallReactionPeriod`). So a fan with `neverStop` gets kicked first, and its `minPwm` offset is only raised
  if the kicks failed.
- The kick is written through `setTargetPwm` like any target, so `lastTarget` is the kick value and the
  `pwmValueChangedByThirdParty` check compares the readback with it: no false third-party warnings.
- Statistics: `KickStartCount` (every kick, also raised ones), `FailedKickStartCount`, `KickStartPwm` (value of the
  last kick, 0 if none in this run); metrics `fan2go_controller_kick_starts_total`,
  `fan2go_controller_failed_kick_starts_total`, `fan2go_controller_kick_start_pwm`. Kicks are logged at DEBUG, the
  first kick value of a run and a raised or lowered value at INFO, giving up as a WARNING.

**Why**: Fans have static friction: the PWM value that starts a stopped fan (breakaway) is often much higher than the
one that keeps it spinning, and the analysis measures the start boundary while it moves the PWM value up and down, so
it is closer to the latter. A large, slow case fan that spins down to PWM 32 needed PWM 116 to start. fan2go set it
to its `startPwm` 45 from standstill, and it stayed at 0 RPM. Without `neverStop`, it stayed stopped (the stall check
reported it). With `neverStop`, the stall detection raised `minPwm` by 1 every 3 s until PWM 116, logged every step,
and kept the higher floor for the run.

Tach readings are slow and sometimes wrong: some drivers update the RPM value only every second or two, a fan takes
a while to spin up (BLDC fans with locked-rotor protection retry only every few seconds), and a chip read by two
programs at once can return a garbage value. So no decision is made on a single reading, and the timing comes from
the measured fan instead of fixed values.

**Who benefits**: Users of large or slow fans, fans with a zero-RPM mode (curves that stop the fan), and `neverStop`
users whose fan stands still when fan2go takes over.

**Alternatives considered**:

- Always kick at full speed (like some BIOS fan controls): reliable, but an audible burst at every start.
- Use the derived `startPwm` as the kick value: that is the value that failed above.
- Decide on the first reading after the write: a stale reading of a spinning fan skips a needed kick, a garbage low
  reading kicks a spinning fan, a garbage high reading ends a kick too early. Two readings in a row cost about one
  tach interval more.
- A fixed kick duration with an RPM sensor: either too short for slow fans or longer than needed. Holding until the
  RPM shows the fan spinning is the shortest kick that works.
- Kick whenever a fan with a spinning target reads 0 RPM: kicks a fan whose target is below its keep-spinning PWM
  over and over (kick, start, slow down, stop, kick). Only starts from a stopping target or from the first update
  are supervised.
- Persist the value raised at runtime: the analysis data only changes on an explicit analysis so far (see
  [fan-analysis.md](fan-analysis.md#no-continuous-re-analysis-at-runtime)); a raised value is learned again quickly.
- Kick fans without an RPM sensor by default (`mode: auto`): fan2go could see neither standstill nor whether the kick
  worked, so every start would be a blind burst at a guessed value. An explicit value is required for them.
- Kick right away at the fallback value when the readings show standstill (the first version): fans analyzed by
  0.16 have no measured breakaway, so every start of a quiet setup (a curve that stops the fan) got a burst at a
  quarter of the range above `startPwm`, also for fans whose target starts them. Trying the target first costs a
  fan that needs a kick 3–6 s per start, until `fan init`.
- `kickStart.duration` as the failure timeout with a tach and the hold time without one (the first version): the
  same line had different effects depending on whether the tach worked, which can change at runtime. A separate
  timeout key was not added: the derived timeout covers the measured fan, and a timeout that is too short only
  raises the kick value one step.

**Trade-offs**: A kick ends after two RPM readings that show the fan spinning, so the fan is briefly faster than its
target (1–3 s at the kick value). A kick that fails costs `kickTimeout` (4–5 s with the defaults) per step: from a
measured value that is too low, the fan starts a few steps later. A start whose first reading isn't clearly standstill
is watched first, so a fan that really stands still is kicked one response delay later (about 3–6 s). Every start is
supervised for about `coastDown + responseDelay + 2 × tachInterval` (about 10 s with the defaults), at most
`coastDown + 2 × watch window` (15 s with the defaults) if the readings don't confirm it; the stall checks wait
until then. Without a
measured value, the first kick is a guess: it may be louder than needed, or fail and be raised; and since the target
is tried first, a fan that needs a kick starts one response delay later at every start (about 3–6 s), until
`fan init` measured the breakaway. A fan whose target starts it gets no kick at all, as in 0.16. The RPM is read
directly once per possible start (a command for cmd fans). With `mode: auto`, the analysis takes longer (see
[fan-analysis.md](fan-analysis.md#measure-the-breakaway-pwm-value)).

### RPM monitoring with an exponential moving average

**Decision**: The RPM monitor goroutine (only for fans with an RPM sensor) reads the RPM every `rpmPollingRate` and
updates `fan.SetRpmAvg` with an exponential moving average, α = 1/`rpmRollingWindowSize`. The first successful
reading seeds the average (`rpmAvgSeeded`), a failed reading leaves it unchanged, and once the average is within 0.5
of the reading, it takes the reading's value exactly (`util.UpdateExponentialMovingAvg`). `GetRpmAvg` returns
false until the average is seeded.

**Why**: Raw tach readings are noisy. Seeding avoids an average that starts at 0 and causes a spurious stall at
startup. Snapping to the input fixes averages that stayed just below a constant input forever (#547).

**Who benefits**: `neverStop` users; users of the RPM values in the statistics and REST API.

Like the sensor monitor ([sensors.md](sensors.md)), it logs only the first failed reading of a series and the
recovery (with the number of failed readings), not every poll (`rpmReadFailures`).

**Trade-offs**: `rpmRollingWindowSize` is not a window, despite its name. A tach that fails for a long time is only
visible in the first log line; there is no metric for failed RPM reads yet.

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

The update loop records the reason when it stops the controller (`stopAfterUpdateError`); `Run` doesn't overwrite
it when it returns. A `Run` that starts again (after a failed reload) starts with `initializing`. While the curve
fails, every update sets the `sensorFailure*` state again. `running` is only set by an update that could evaluate
the curve, so a controller whose curve still fails when `Run` starts again re-enters the failure state on its first
update, without reporting `running` in between: alerts on the failure state don't resolve and fire again. If the
curve recovers but manual control can't be taken again, the state stays `sensorFailureRestored` with that error.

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
If the new objects can't be created, the old controllers and evaluator are started again with the old config. `Run`
resets the runtime state of a controller at its start (`resetRuntimeState`: failure states, last PWM, `minPwmOffset`,
stall timers, RPM average seed, the control algorithm via `ControlLoop.Reset`), so a restarted controller controls
the fan like a new one. It keeps the fan state from before fan2go first took over the fan, whether the fan still
has to be handed back (`handbackPending`) and what it knows about the saved original state in the database
(`originalFanStateSaved`, `originalFanStateUnusable`), the cumulative statistics counters and the log-once flags.
If its last restore was incomplete, that counts as a write (`mayHaveWrittenToFan` starts as `handbackPending`), so
`Run` restores the fan also on early errors. A failed save of the original state is tried again in the next `Run`.

**Why**: New objects don't carry stale state (offsets, overrides, failure states) into a changed config, and the
reload reuses the tested shutdown path. **Who benefits**: users who tune their config while fan2go runs.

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
| `fanController.pwmSetDelay` | `5ms` | Minimum wait between set and read-back during PWM map detection and the analysis; the measured readback delay is used if longer ([fan-analysis.md](fan-analysis.md)). |
| `fanController.sensorWaitTimeout` | `60s` | Longest wait at the start of `Run` for a valid curve result before the fan is touched; `0` disables it. See "Wait for the curve before taking control". |
| `rpmPollingRate` | `1s` | RPM monitor rate; also the unit of the stall reaction period (3 periods). |
| `rpmRollingWindowSize` | `10` | n of the RPM moving average (α = 1/n). |
| `tempSensorPollingRate` | `200ms` | Added to the 2 s startup warm-up; also sets the default `sensorStaleTimeout`. |
| `sensorStaleTimeout` | max(10s, 10 x `tempSensorPollingRate`) | When a sensor counts as stale, so when `onSensorFailure` applies. See [sensors.md](sensors.md). |
| `fans[].id` | - | Required, unique. Used in logs, the CLI (`--id`), the API and as the key of the saved data in the database. |
| `fans[].curve` | - | Required, the id of the curve that gives the fan's target. |
| `fans[].hwMon.platform`, `index`, `rpmChannel`, `pwmChannel` | `pwmChannel`: the channel `fan2go detect` shows for the fan | hwmon fan: platform regex, and the fan by its `index` or `rpmChannel` (as shown by `fan2go detect`). The resolved sysfs paths (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `hwmonName`, `modalias`) are filled in by fan2go; setting one in the config is an error. |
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
| `fans[].controlMode.active` | `pwm` | Mode written when fan2go takes control: `pwm`/`manual`, `disabled`, `auto`, or an integer >= 0 (0..2 on nvidia fans; validation rejects other integers, also in `onExit.mode`). |
| `fans[].controlMode.onExit` | `restore` | `restore`, `none`, or `mode` and/or `speed` (0..255, through the `pwmMap`). |
| `fans[].onSensorFailure` | `restore` | `restore` or `max`. |
| `fans[].sanityCheck.pwmValueChangedByThirdParty.enabled` | `true` | Report PWM values that fan2go didn't set (it restores its value either way). |
| `fans[].sanityCheck.fanModeChangedByThirdParty.enabled` | `true` | Re-apply `controlMode.active` if the mode changed. |
| `fans[].sanityCheck.fanModeChangedByThirdParty.throttleDuration` | `10s` | Minimum time between two mode checks. |
| `fans[].sanityCheck.fanStalled.enabled` | `true` | Warn and notify once when a fan without `neverStop` doesn't spin at a target of at least `max(minPwm, 1)`. |
| `fans[].kickStart.mode` | `auto` | `auto`, `fixed` or `off`, see [Kick start from standstill](#kick-start-from-standstill). |
| `fans[].kickStart.pwm` | none | Kick PWM value (before the `pwmMap`), 1..255, at most a configured `maxPwm`. Required for `mode: fixed`; with `mode: auto` the first kick value (raised if it fails), and it lets `auto` kick a fan without a working RPM sensor. |
| `fans[].kickStart.duration` | `0` (3 s) | 0..60 s, a unit is required (`3s`). The time a kick is held when fan2go can't read the RPM of the fan (default 3 s, at least 1 s). No effect with a working RPM sensor: the kick is held until the fan spins, `kickTimeout` is derived. |
| `fans[].cmd.setPwm/getPwm/getRpm.timeout` | `2s` | Command timeout of `cmd` fans. |

Not configurable (constants in `internal/controller/controller.go` and `kick_start.go`): startup warm-up 2 s, update
delay 1 s, stall threshold 50 RPM, stall reaction 3 RPM polling periods, PWM write failure timeout 10 s and 3 attempts,
log interval 25 for repeated failures; kick start margin 1/32, step 1/8 of the full range, fallback a quarter of the
range above `startPwm`, step down after 5 kicks in a row that worked at once, 2 readings in a row for every verdict,
`kickTimeout` at least 4 s, default tach interval 1 s and spin-up delay 2 s (measured values capped at 10 s), default
coast-down 5 s (capped at 30 s), a kick that can't be judged ends after 3 kick timeouts, one extra kick after a stop
at the target.

## Known limitations and open questions

- Without config values `minPwm` equals the measured `startPwm` (the start boundary of the analysis, closer to the
  PWM that keeps the fan spinning than to the one that starts it); the PWM that starts the fan is only used for the kick
  start. With `kickStart.mode: off`, a configured `minPwm` below `startPwm` without `neverStop` can leave a fan
  stopped; config validation warns about it, and the stall check reports it at runtime.
- Kick start: the kick PWM value raised at runtime is not persisted, a restart or reload starts from the measured
  value again. A fan that is stopped by something else while fan2go sets a spinning target (e.g. firmware, a third
  party) is not kicked: only a start from a stopping target or the first update of a run is. A fan without a
  working RPM sensor is only kicked with an explicit value, blindly at every such start (including every start or
  reload of fan2go). A broken tach that reads 0 RPM makes `mode: auto` kick once up to full speed per run, then it
  stops kicking. A fan without a measured breakaway and without an explicit kick value starts 3–6 s later when it
  needs a kick (the target is tried first).
- `neverStop` with a tach that was never seen working: one probe at `maxPwm` per run, for `kickTimeout`, again if it
  was interrupted, at most 2 interrupted ones (with `kickStart.mode: off`, or after 2 interruptions: the step-by-step
  raise instead, up to the hand-back). If the tach still reads 0, the floor is never raised: fan2go
  can't keep the fan from stopping, like a fan without an RPM sensor, and warns once.
- A hwmon or nvidia fan with `neverStop`, without an RPM sensor and without a configured `minPwm` or `startPwm`
  has a floor of 0: a curve value of 0 stops it, and nothing notices. Validation can't reject it, because whether the fan has an RPM sensor is only known at runtime; fan2go only warns that it
  can't guarantee `neverStop`. The same applies to a configured `minPwm: 0`.
- The `neverStop` stall detection only runs while the target doesn't change between two updates. A fan whose
  target keeps changing (e.g. PID jitter, a ramp) can stand still without a `minPwm` raise, and without being counted
  in `StallCount`.
- A stopped controller (`ErrPwmWriteFailed`, `ErrFanStalledAtMaxPwm`, panic) is not restarted, and the daemon keeps
  running even if no fan is controlled anymore.
- Saved analysis data of an nvidia fan in percent (0.16 and older) is converted when its fan controller starts.
  Until then, `fan2go fan curve` shows the RPM curve with percent keys.
- Also see the trade-offs above: `minPwmOffset` is not persisted, stall detection skips alternating targets and
  steps before the `pwmMap`, a fan left behind by SIGKILL is only handed back by the next start, one global update
  rate, a ~3.2 s handback on every reload.
