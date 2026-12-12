# Fan analysis

Before fan2go can control a fan well, it needs to know how the fan reacts to PWM values: which values the driver
accepts, what it reports back, at which PWM value the fan starts to spin and how the RPM grows with the PWM value.
fan2go measures this once per fan (the fan analysis, called "initialization sequence" in the code) and stores the
result in a local database, so later starts skip the measurement.

This document covers when the analysis runs, how it measures, the two PWM maps, the readback delay, the breakaway PWM
value, how fans with `neverStop` are protected from sweeps, and the serialized analysis. Two parts have their own
documents: how `maxPwm` is derived from the measured curve ([`maxPwm`](max-pwm.md)), and how the result is stored,
locked and replaced by `fan2go fan init` ([persistence](persistence.md)).

The code lives in `internal/controller/fan_analysis.go` (the RPM curve measurement),
`internal/controller/fan_analysis_breakaway.go` (the breakaway measurement), `internal/controller/kick_start.go` (the
kick start that uses it), `internal/controller/controller.go` (when to analyze, the PWM mappings, locking and hand
back), `internal/fans/common.go` (deriving `startPwm`/`maxPwm`), `internal/persistence` (storage, see
[persistence](persistence.md)) and `cmd/fan/init.go` / `cmd/fan/reset.go` (CLI).

## Overview

### Questions

- **Why did the analysis stop my fan or pump?** It looks for the lowest PWM value at which the fan spins, so it writes
  values down to the lowest one, and with `kickStart.mode: auto` it stops the fan several times to measure the value
  that starts it from standstill. `minPwm`, `startPwm` and `neverStop` don't limit it. It runs only when the fan has
  no usable saved data. See [`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended).
- **How long does it take?** About one to a few minutes per fan: the curve takes about 1.5 minutes, the breakaway
  measurement up to about 2 minutes more for a large fan, and the verification of the curve top roughly 1 minute
  more for a fan with `maxPwmRule: saturation` that saturates early. With `runFanInitializationInParallel: false`
  the fans are analyzed one after the other. A config reload waits until it is done.
- **How do I run it again?** Stop the daemon, then run `fan2go fan --id <id> init`; or run `fan2go fan --id <id>
  reset` and start the daemon, which analyzes the fan on its next start. See
  [`fan2go fan init`](persistence.md#fan2go-fan-init-fresh-data-replaced-on-success).
- **Why is `maxPwm` 255?** That is the default: curve value 100% is full speed. See [`maxPwm`](max-pwm.md).
- **Why won't the daemon start, or why did one fan stop being controlled?** A database of a newer fan2go (exit code
  78), another fan2go process such as `fan init` holding the database (exit code 1), or a `dbPath` that isn't
  writable (exit code 78) stop the daemon, see [Startup sequence](daemon.md#startup-sequence). A database read error
  and the refused sweep of a `neverStop` fan only stop that fan's controller, see
  [Re-analyze only on missing or corrupt data](#re-analyze-only-on-missing-or-corrupt-data).

### Terms

- **Target value**: a PWM value in fan2go's internal range 0..255, before the `pwmMap`. `minPwm`, `startPwm`,
  `maxPwm` and the keys of the RPM curve are target values.
- **Raw value**: the value written to the fan, after the `pwmMap`.
- **`setPwmToGetPwmMap`** (`map[int]int`): for each raw value written to `pwm`, the value the driver reports back.
  Used to verify writes during the analysis and for the "third party changed the PWM" sanity check.
- **`pwmMap`** (`pwmMapping`, `[256]int`): maps target values 0..255 to the raw values that are written to the fan.
- **Distinct target values** (`targetValuesWithDistinctPWMValue`): the target values whose mapped raw values differ.
  The analysis only measures these, so a fan with four raw speeds is measured at four target values, not 256.
- **RPM curve** (`map[int]float64`): target value 0..255 to RPM. After cleanup it has a key for every value 0..255.
- **Start boundary**: the lowest target value at which the fan spins (at least 50 RPM). It becomes `startPwm` and
  `minPwm`.
- **Breakaway PWM value**: the lowest target value that starts the fan from standstill, for the kick start.
- **Readback delay**: how long the driver takes to report a written PWM value.
- **Sweep**: writing every raw value 0..255 to measure the `setPwmToGetPwmMap`. It includes 0, so it can stop the fan.
- **Saturation point**: the lowest target value with 98% of the peak RPM, the `maxPwm` of `maxPwmRule: saturation`
  (see [`maxPwm`](max-pwm.md)).

`FanCurveAnalyzer` runs the measurement. It writes through the controller (`setTargetPwm`), so the `pwmMap` is
applied exactly once (#541).

## How it works

### When the analysis runs

A fan controller (`DefaultFanController.Run`) goes through these steps before it starts its control loop:

```
Run
 ├─ prepareController, storeInitialFanState    db directory, snapshot for the hand back
 ├─ wait 2s + tempSensorPollingRate, waitForCurve (up to sensorWaitTimeout)
 ├─ runInitializationIfNeeded
 │    checks of the saved data          (table below)
 │    LoadFanRpmData ── usable ─────────────────────────────┐
 │    otherwise (table below): RunInitialization            │
 │       lock (runFanInitializationInParallel: false)       │
 │       computeFanSpecificMappings   the two maps          │
 │       RunInitializationSequence    the RPM curve         │
 │       SaveFanAnalysisInfo, SaveFanRpmData                │
 ├─ AttachFanRpmCurveData ◄─────────────────────────────────┘  startPwm, maxPwm, minPwm
 ├─ computeFanSpecificMappings          load the maps, may sweep (table below)
 ├─ alignDerivedMaxPwmWithOutputLevels, applyMaxPwmRule, loadReadbackDelay, loadKickStartInfo
 └─ takeManualControl, control loop     (see fan-controller.md)
```

`runInitializationIfNeeded` first checks the saved data, in this order, before `LoadFanRpmData`:

| Check | Fans | Result |
|---|---|---|
| `checkKnownQuirksOfSavedAnalysisData`: the [known hardware quirks](../reference/hardware-quirks.md#persistence) entry differs from the one the data was measured with | hwmon | Usable data is kept, and a warning recommends `fan init`. Without usable data, the stale maps and analysis info are deleted, so the analysis doesn't use them |
| `refuseSetPwmToGetPwmMapSweepOfNeverStopFan`: `neverStop`, an RPM sensor and a usable saved curve, but no saved `setPwmToGetPwmMap` and no formula or configured map | hwmon | The controller stops with an error before it writes to the fan (see [`neverStop` fans](#neverstop-fans-arent-swept-unattended)) |
| `migrateSavedNvidiaPercentData`: data saved in percent (no `pwmRange` in the analysis info) | nvidia | Converted to 0..255, see [fan-controller.md](fan-controller.md#nvidia-fans-use-0255-like-every-other-fan-type) |

Then the result of `LoadFanRpmData` decides:

| Saved RPM curve | Fans | Result |
|---|---|---|
| Usable (or `null`, saved for a fan without an RPM sensor that still has none) | all | No analysis; the saved data is used |
| Missing, corrupt, or `null` although the fan has an RPM sensor now (`errAnalyzedWithoutRpmSensor`) | hwmon, nvidia | `RunInitialization`: the maps, the RPM curve, the analysis info |
| Missing | file, cmd | The fixed linear curve is saved (they aren't analyzed) |
| Other error (e.g. the database is locked) | all | The controller stops with an error |

After that, `computeFanSpecificMappings` loads the saved maps. It sweeps again if the `setPwmToGetPwmMap` is missing
or corrupt, or was assumed for a fan that has no `neverStop` now. File and cmd fans are swept here on their first
start. Fans with `neverStop` aren't swept here: hwmon fans with an RPM sensor and saved data stopped with an error
before `LoadFanRpmData`, the others get an assumed 1:1 map (see
[`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended)).

### The RPM curve measurement

`RunInitializationSequence` skips the measurement for fans without an RPM sensor and returns no curve data. Otherwise
it switches the fan to manual mode (`takeManualControl`; if that fails, the analysis fails, see
[fan-controller.md](fan-controller.md)) and runs these phases over the distinct target values:

1. **Start boundary** (`detectStartBoundary`): binary search for the lowest target value at which the fan spins.
   "Spinning" means at least 50 RPM (`rpmNoiseThreshold`, `fans.IsRpmLikelySpinning`). Each step waits for the fan to
   settle, up to `analysis.settleTimeout`. Every non-spinning probe is stored as 0 RPM. If a probe is skipped
   because the fan doesn't report the expected PWM (see below), the search tries the next higher and then the next
   lower value in its window first; only if all three are skipped, it continues above the probe. If no value spins,
   the analysis fails with "unable to detect start boundary, no spinning PWM found".
   Then, only with `kickStart.mode: auto`, **breakaway** (`measureBreakawayPwm`): the lowest target value that
   starts the fan from standstill, and the tach interval and spin-up delay of the fan, for the kick start. See
   [Measure the breakaway PWM value](#measure-the-breakaway-pwm-value).
2. **Max boundary** (`detectMaxBoundary`, `confirmMaxBoundary`): a fast scan of the top distinct values (the top 65,
   or from the start boundary if that is higher) in steps of `analysis.coarseStep`, each with a plain
   `fanResponseDelay` wait. It then walks down from the top, measuring every value not yet measured, until one reaches
   95% of the peak RPM. It re-measures the top four values and the neighbours of that candidate with settle waits,
   and picks the highest value that reaches 95% of the confirmed peak. This boundary only decides where interior
   sampling stops; the saturation point (the `maxPwm` of `maxPwmRule: saturation`) is computed from the cleaned-up
   curve (see [`maxPwm`](max-pwm.md)).
3. **Interior** (`sampleInteriorCoarse`): measures every `max(2 * analysis.coarseStep, 8)`-th distinct value between
   the two boundaries, with settle waits for jumps of 8 or more target values (in practice always, since the step is
   at least 8 distinct values).
4. **Cleanup** (`rpmCurveMeasurementCleanup`): first drops the samples that are faster than the fan at higher PWM
   values (`removeRpmOutliers`, see
   [Ignore samples that are faster than the fan at higher PWM values](max-pwm.md#ignore-samples-that-are-faster-than-the-fan-at-higher-pwm-values)).
   Then it sets every sample below the noise threshold, and everything below the first spinning sample, to 0, adds
   anchors at PWM 0 and 255, fills the range below the start PWM with step interpolation and the rest with linear
   interpolation, makes the curve monotonically increasing, and smooths the range between the derived start PWM and
   255 (both exclusive) with a Kalman filter. The start PWM and PWM 255 keep their values. Finally it decides the
   saturation rule of the curve (`saturationRuleOfCurve`, see
   [The saved saturation rule](max-pwm.md#the-saved-saturation-rule-of-the-curve)), which is saved in the analysis info.
5. **Verification of the curve top** (`cleanUpAndVerifyCurveTop`): if the saturation point of the cleaned curve is
   more than 8 values below the highest measured target value (or below it at all, if the cleanup gave the full
   range), or the sample at the highest one is suspect, the samples that decide it are measured again, with readings
   that can't come from a driver cache, and the cleanup runs again. Only fans with `maxPwmRule: saturation` (and no
   configured `maxPwm`) are measured again; for the others the analysis saves the saturation rule `unverified` instead. See
   [Ignore samples that are faster than the fan at higher PWM values](max-pwm.md#ignore-samples-that-are-faster-than-the-fan-at-higher-pwm-values).

Each point is measured by `measureAtPwm`:

- Write the target value, wait `pwmSetDelay`, then read the PWM back every 5 ms until it matches the expected value
  from the `setPwmToGetPwmMap`, for up to `fanResponseDelay`. On a mismatch, write it again, up to 3 writes in total.
  If it still doesn't match, the point is skipped (not an error). The time until the readback matched is recorded
  as an observed readback delay (see below).
- Wait: `waitForFanToSettle` (if a settle timeout is given) or a plain `fanResponseDelay` sleep.
- Take `analysis.sampleCount` RPM samples, `analysis.sampleDelay` apart, and use their median.

`waitForFanToSettle` reads the RPM every 500 ms, runs it through a Kalman filter and keeps the last 8 values. After 6
values it checks drift of the mean, change of the noise range and the trend. The noise range is the range of the
values around their linear trend (`detrendedRange`), so a fan that still ramps steadily doesn't count as noisy (and
so as settled). It needs 3 stable checks in a row. If
`analysis.settleTimeout` runs out first, it logs a warning and measures anyway. So a settled point takes at least about
4 seconds.

### How the result is used

`AttachFanRpmCurveData` derives the boundaries from the stored curve with `ComputePwmBoundariesFromCurveData`:

- `startPwm`: the lowest target value with at least 50 RPM.
- `maxPwm`: by default (`maxPwmRule: fullRange` in the fan config) the full range: 255 (`fans.FullRangeMaxPwm`), so
  curve value 255 (100%) is full speed. With `maxPwmRule: saturation`, the saturation point. See
  [`maxPwm`](max-pwm.md) for how it is derived, checked against the output levels of the fan and verified.
- `minPwm`: set to `startPwm`.
- Then `clampDerivedPwmBoundaries` makes sure `minPwm` and `startPwm` aren't above `maxPwm`: a configured value
  wins, otherwise a derived `maxPwm` is raised to them as far as the fan allows, and only what is still above it is
  lowered.
- The breakaway PWM value is not a boundary: it is stored in the `fanAnalysisInfo` record and only used for the kick
  start (see [fan-controller.md](fan-controller.md#kick-start-from-standstill)).

A flat curve is the exception: if the RPM of target values 1..255 (target value 0 is ignored, many fans stop there)
varies by at most `max(5% of the peak RPM, 2 * maxRpmDiffForSettledFan)`, the fan doesn't react to PWM (e.g. a header
without working PWM/DC control). The 98% rule would give a saturation point of 1 then, so it is the full range (255)
instead (`fans.ComputeFanPwmBoundariesFromCurveData`, also shown by `fan init` and `fan curve`), and both
`fan init` and every daemon start log a warning (`fans.IsFlatRpmCurve`). The daemon also shows it in the REST API as
the fan warning `flatRpmCurve` until the fan controller starts again with a curve that isn't flat. Fans without an RPM
sensor are not checked.

Values configured in the fan config (`minPwm`, `startPwm`, `maxPwm`) always win; a configured `maxPwm` also wins over
`maxPwmRule`. The control loop maps curve values 1..255 to `minPwm..maxPwm` (see [Fan controller](fan-controller.md)).
The curve itself is also shown by `fan2go fan --id <id> curve` and returned by the API.

## Design decisions

### Analyze once, persist, and reuse

**Decision**: The analysis runs only when there is no usable saved curve for the fan. The result is saved under the
fan `id` (see [persistence](persistence.md)) and loaded on every later start and config reload (see
[Daemon](daemon.md)).

**Why**: The analysis moves the fan through its whole range, stops it, and takes about one to a few minutes per fan.
Doing that on every boot or reload would be loud and slow (#132 was about slow startup).

**Who benefits**: Everyone after the first start. Headless systems boot to normal fan control within seconds.

**Alternatives considered**: Measuring on every start (rejected for the reasons above). A config-only setup is
possible: with `pwmMap` and `setPwmToGetPwmMap` set to non-autodetect modes and `minPwm`/`startPwm`/`maxPwm` set, the
mappings and boundaries come from the config, but the RPM curve is still measured once.

**Trade-offs**: The data is keyed by the fan `id` only. It goes stale if the hardware behind an `id` changes (other
hwmon index, new fan) or if the `pwmMap` config changes. The user has to run `fan2go fan --id <id> init` (or `reset`)
then. A change of the [known hardware quirks](../reference/hardware-quirks.md#persistence) entry of a hwmon fan doesn't delete
usable data either: fan2go keeps it and logs a warning that recommends `fan init`.

### Re-analyze only on missing or corrupt data

**Decision**: `runInitializationIfNeeded` starts the analysis only if `persistence.IsMissingOrCorrupt(err)` is true.
Any other error (e.g. the database can't be opened) stops the fan's controller with an error. The same rule applies to
the saved `setPwmToGetPwmMap` and `pwmMap`: a read error doesn't trigger the detection sweep (#549).

Corrupt entries (unparsable JSON, a `pwmMap` without 256 entries) return `persistence.ErrCorruptData`. The `Load*`
functions delete the entry in a separate write transaction, so the fan is analyzed again exactly once and the new
result overwrites it.

Exception: a hwmon fan with `neverStop` and an RPM sensor that has a usable saved RPM curve but no saved
`setPwmToGetPwmMap` (missing or deleted as corrupt) isn't swept. The sweep would run unattended through PWM 0, and
the fan may be a pump. `refuseSetPwmToGetPwmMapSweepOfNeverStopFan` stops its controller with an error before it
writes to the fan; the error recommends `fan2go fan --id <id> init` or a configured `setPwmToGetPwmMap` (e.g.
`identity`). A hwmon fan with `neverStop` and without an RPM sensor gets an assumed 1:1 map instead, like on its first
start (`neverStopFanGetsAssumedSetPwmToGetPwmMap`). Fans with a known hardware quirks formula or a configured map
don't need the sweep. A fan without a usable saved curve is analyzed as before (see
[`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended)).

**Why**: Before #549, any load error started a new analysis. A database locked by another process for more than a
minute made the daemon sweep the fan, and then saving the result failed anyway. Corrupt entries were "deleted" inside
a read-only transaction, which always failed, and then reported as success with no data. The fan then ran forever
without curve data (`minPwm=0`, `startPwm=255`, `maxPwm=255`).

**Who benefits**: Users with a second fan2go process or a backup tool holding the database: no surprise sweeps. Users
with a damaged database: the fan is analyzed again instead of running with wrong boundaries.

**Trade-offs**: A database error now means "no control" for that fan. If fan2go already wrote to the fan, it hands the
fan back (see the next decisions); otherwise it leaves it alone. The user has to fix the cause and
restart or reload fan2go.

### `neverStop` fans aren't swept unattended

**Decision**: The daemon sweeps a fan with `neverStop` through all PWM values (the `setPwmToGetPwmMap` sweep and the
readback delay probe before it, which write 0) only as a part of an analysis of a fan with an RPM sensor
(`measuringRpmCurve`): measuring the RPM curve stops the fan anyway (see below). In every other case
(`sweepMayStopFan`), it doesn't sweep the fan. It assumes a 1:1 `setPwmToGetPwmMap`, saves it like the map of a fan
whose PWM value can't be read, marks it as assumed (`FanAnalysisInfo.AssumedSetPwmToGetPwmMap`) and logs a warning
that recommends `fan2go fan --id <id> init` or a configured `setPwmToGetPwmMap`. The warning is repeated on every
start while the saved map is marked. A start that may sweep the fan doesn't use a marked map as if it was measured:
if the fan has no `neverStop` anymore, or it is analyzed, the map is measured and replaces it. Data saved before the
mark existed has no mark: its map was measured.

The daemon analyzes a hwmon or nvidia fan with an RPM sensor if it has no usable saved RPM curve: on its first start,
after the saved curve was lost or deleted as corrupt (#549), if it was saved without an RPM sensor and the fan has one
now (`errAnalyzedWithoutRpmSensor`), or after a change of its [known hardware quirks](../reference/hardware-quirks.md#persistence)
left no usable data.

| Fan | No usable saved RPM curve (first start, curve lost or corrupt, RPM sensor appeared, quirks change) | Usable saved curve, map missing or corrupt | Saved map is assumed |
|---|---|---|---|
| hwmon with RPM sensor | analyzed, swept | error (`refuseSetPwmToGetPwmMapSweepOfNeverStopFan`) | analyzed: measured |
| hwmon without RPM sensor | 1:1 map, not swept | 1:1 map, not swept | used, warning |
| nvidia | analyzed if it has an RPM sensor; its PWM value can't be read, so it is never swept | | |
| file, cmd (with or without RPM sensor) | 1:1 map, not swept (they aren't analyzed) | 1:1 map, not swept | used, warning |

Without `neverStop`, a fan whose map is missing is swept in all of these cases, and an assumed map is measured on the
next start without `neverStop`.

The analysis stops a fan with `neverStop` and an RPM sensor: the `setPwmToGetPwmMap` sweep and the start boundary
search write PWM values down to the lowest one, and with `kickStart.mode: auto` the breakaway measurement stops the
fan several times and waits until it stands still (see [Measure the breakaway PWM value](#measure-the-breakaway-pwm-value)).
`minPwm`, `startPwm` and `neverStop` don't limit it, and `kickStart.mode` `fixed` or `off` only skips the breakaway
measurement. It only writes the values of the `pwmMap` (`targetValuesWithDistinctPWMValue`), so a configured `pwmMap`
whose lowest value keeps the fan spinning, together with a configured `setPwmToGetPwmMap` (no sweep), keeps the fan
running. Otherwise, the user can run the analysis attended, with `fan init`.

`fan2go fan init` (`freshAnalysis`) sweeps every fan, also with `neverStop`: the user starts it, and the messages that
recommend it tell them to watch the temperatures. It is the way to measure the map of such a fan.

**Why**: The fan may be a pump. File and cmd fans aren't analyzed, and the analysis of a fan without an RPM sensor
consists only of the sweep, so before 1.0.0 the sweep was the only part of their initialization that stopped them,
on their first start, unattended. A 1:1 map keeps the fan controlled: the control loop never goes below the
`neverStop` minimum. An error (like for hwmon fans with an RPM sensor and saved data, #587) would leave the fan
uncontrolled; for a fan without an RPM sensor it would also be worse than its first start. Sweeping only from the
minimum up wasn't chosen: a file or cmd fan without `minPwm` or `startPwm` has no minimum, and the map would miss
the values below it if the minimum changes later. The analysis of a fan with an RPM sensor still stops it: the start
boundary is the lowest PWM value that keeps the fan spinning, and the breakaway PWM value starts it from standstill,
so both need values at which the fan stops. The analysis runs only when the fan has no usable saved data.

**Who benefits**: Users of pumps and other devices that must never stop, behind a file or cmd fan with a readable PWM
value (e.g. a wrapper script) or on a header without a tach signal.

**Trade-offs**: If the fan reports other values than it was given (e.g. percent), the assumed 1:1 map is wrong. The
`pwmValueChangedByThirdParty` sanity check then sees a mismatch on every check: a readback lower than expected is
written again on every update, a higher one holds the writes until the mismatch is confirmed, then fan2go writes again
and logs a warning (rate-limited). Each new mismatch restarts the reaction period of the stall check
(`restartStallReactionPeriod`), so the stall check couldn't fire for such a fan. That check only applies to fans
without `neverStop`, whose assumed map is measured on the next start; the stall handling of `neverStop` fans doesn't
use that period. The autodetected `pwmMap` is the identity, so a fan with fewer output levels gets more writes than
needed. The analysis of a fan with `neverStop` and an RPM sensor still stops it, also when it runs again after the
saved curve was lost. If the analysis info is lost (e.g. deleted as corrupt) while the assumed map is kept, the map
counts as measured.

### Two maps for PWM values: `setPwmToGetPwmMap` and `pwmMap`

**Decision**: fan2go keeps two separate mappings (#372, #371). `setPwmToGetPwmMap` describes the readback of the
driver, `pwmMap` describes which raw values are written for a target value. Both can be configured
(`autodetect`, `identity`, `linear`, `values`; #446, #447). Configured modes other than `autodetect` bypass the
database.

In `autodetect` mode:

- `setPwmToGetPwmMap`: if the fan has a [known hardware quirks](../reference/hardware-quirks.md) entry with a readback formula
  (and `quirks.enabled` is not `false`), the map comes from that formula, without a
  sweep and without the database. Otherwise `computeSetPwmToGetPwmMapAutomatically` measures the readback delay
  (`probeReadbackDelay`, see below), then writes every value 0..255 and reads `pwm` back until it changes, for up to
  twice the measured delay (at least `pwmSetDelay`, at most 2 s). Values whose write fails are left out. Without a readable `pwm`
  (or with `fan init --assume-pwm-map-identity`), it assumes a 1:1 map. For a fan with `neverStop`, the daemon
  only sweeps as a part of an RPM curve measurement, see
  [`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended).
- `pwmMap`: `computePwmMapAutomatically` groups the keys of the `setPwmToGetPwmMap` (the raw values the driver
  accepted) by the value they read back: each group is one output level of the fan (`outputLevelValues`). Of each
  group it uses the value that reads back as itself, else the lowest one, and spreads these values evenly over
  0..255 as steps (`util.ExpandMapToFullRange`). If the driver accepts and reports all values, this is the identity.
  If it only accepts e.g. 0..100, or has 8 levels, the target range 0..255 is divided between those values. For a
  [known hardware quirks](../reference/hardware-quirks.md) formula, the groups are the entry's `OutputLevels()`. The grouping is
  not used (every accepted value is used, like before) if the readback decreases somewhere or has fewer than two
  levels.

**Why**: Some drivers don't report the value that was written (e.g. they report 0..100 or round), others only accept
part of the range. Mixing both into one map broke the third-party check (#371). Without the readback map, every
analysis write would look like a mismatch.

**Who benefits**: Users of unusual hardware (#213, #511). Users whose hardware is known can skip the sweep with
`identity` or set exact values.

**Trade-offs**: The sweep briefly writes every value from 0 to 255 in about 1.3 seconds (256 × 5 ms), including 0,
plus 4 writes of 0 and 255 to measure the readback delay. On a driver that caches its readback, the sweep takes
longer (about 256 × the cache period). The grouped `pwmMap` relies on the readback: a driver that reports every
value but has fewer real speeds (the readback doesn't show the levels) still gets an identity `pwmMap`.

The grouped `pwmMap` (since 1.0.0) changes which raw value a target value writes on quantized drivers: a target
range selects a level, instead of the raw value with the same number. Configured `minPwm`/`startPwm`/`maxPwm` are
target values, so on such a fan they select another raw value than before. Saved `pwmMap`s are kept: only a new
analysis (`fan init`, or `fan reset` and a start) computes the grouped map.

### Measure the readback delay

**Decision**: fan2go measures how long a fan takes to report a written PWM value, during the analysis:

- Before the sweep, `probeReadbackDelay` writes 0 and 255 alternately (4 writes, the first one far from the current
  value) and polls the readback every 5 ms until it changes, up to 2 s each.
- The sweep waits for each value until the readback changes (several values can have the same level), up to twice
  the longest observed delay, at least `pwmSetDelay`.
- `measureAtPwm` polls until the readback matches (see above) and records the time.

The longest delay observed (capped at 2 s, rounded up to ms) is saved as `readbackDelayMillis` in the `fanAnalysisInfo`
record ([persistence](persistence.md#the-buckets), [details](../reference/hardware-quirks.md#persistence)), for fans whose PWM can be read back (not nvidia fans: fan2go
doesn't use their reported value). A delay of 0 means the first read
after `pwmSetDelay` already showed the new value. The daemon loads it (`loadReadbackDelay`). While it controls the
fan, for `max(readbackDelay, pwmSetDelay)` after a write (`readbackMayBeStale`):

- the `pwmValueChangedByThirdParty` check is skipped, because the fan may still report the old value;
- `setTargetPwm` compares the target with the value it wrote last instead of the readback. Before, a write of A, B,
  A within the delay read back A (the old value) for the second A and skipped it, so B stayed. If the fan reports a
  value lower than any it may still report from before, it is written again at once (`restoreLowerPwmInStaleWindow`,
  at most once per window).

Without a measured delay (0, or a record without the field), all of this behaves like before.

**Why**: Some drivers report a written value only after a while. Older versions of the out-of-tree `nct6687`
driver cache register values for 1 s (#272, #358), and `pwmSetDelay: 200ms` helped a user with an unknown driver
(#378). With a fixed 5 ms wait, the sweep recorded the previous value for every write, and the control loop reported
third-party changes that were its own writes. The hwmon name doesn't tell old and new driver versions apart, so a
[known hardware quirks](../reference/hardware-quirks.md) entry can't describe it.

**Who benefits**: Users of drivers with a slow or cached readback: a correct `setPwmToGetPwmMap` and `pwmMap`, no
false warnings, no lost writes. Users of fast drivers: no change, the sweep still takes about 1.3 s.

**Alternatives considered**: A fixed, longer `pwmSetDelay` (slows every fan down; still the manual floor). A
registry field with a fixed delay per device (not possible without a primary source; may be added later if
measuring can't catch a device's delay).

**Trade-offs**: The delay of a caching driver depends on the phase of the cache, so the measurement can be shorter
than the cache period; the sweep waits twice as long, and the control loop only uses the longest observation. A
readback that never changes (e.g. some amdgpu cards, #148) can't be measured: the analysis logs a warning and uses
`pwmSetDelay`. Data analyzed by an older version has no measured delay until the next `fan init`. A ramping
controller (the readback moves towards the value over seconds) reports the time until the first change in the
probe, and the time until it matches in `measureAtPwm` (up to 2 s). With such a delay, the `pwmValueChangedByThirdParty`
check is skipped for that long after every write, so with a target that changes on most cycles it rarely runs. Only
the analysis saves the delay: a sweep that runs at startup because only the saved `setPwmToGetPwmMap` is missing
(e.g. it was corrupt) measures it, but doesn't save it.

### Measure the breakaway PWM value

**Decision**: With `kickStart.mode: auto` (the default), the analysis measures the lowest target value that starts the
fan from standstill (`measureBreakawayPwm` in `internal/controller/fan_analysis_breakaway.go`), right after the start
boundary, while the fan runs slowly and stops quickly. On the way it measures how the fan and its tach respond, for
the timing of the kick start:

1. Skip it if the start boundary is the lowest distinct value: the fan doesn't stop, so it never has to start.
2. Stop the fan (the lowest distinct value) and wait until at least 3 RPM readings in a row (100 ms apart), spanning
   at least max(1 s, 2 tach intervals), are below 50 RPM. Then pause for half the coast-down time (from the write
   until the fan counted as stopped), 2–10 s, so a large fan that coasts too slowly for its tach doesn't count as
   stopped. If it doesn't stop within `analysis.settleTimeout` (30 s if that is 0), skip the measurement.
3. Coarse search: try the start boundary, then the distinct values above it in steps of a sixteenth of them, without stopping in
   between. Each try first waits until the fan reports the written value (up to `fanResponseDelay`, for drivers
   that apply a value late), then gives the fan max(6 s, 3 tach intervals) to start: BLDC fans with locked-rotor
   protection only retry every few seconds. A try counts as started if 2 readings in a row show at least 50 RPM (a
   failed reading breaks the row). A spinning reading that repeats the value of the last counted one within the
   spinning repeat window (3/4 of the tach interval, 2.5–5 s, the same window as the kick start uses) is the same
   reading and doesn't count again: drivers like it87 update the RPM value only every tach interval (about 1.5 s) and
   report the cached value in between, so one wrong value would otherwise count as about 15 readings and save a
   breakaway value that is too low. A spinning reading at the end of the window gets up to max(2 tach intervals, the
   repeat window plus one reading) more to be confirmed.
   The value below the start boundary can't start the fan (it doesn't even keep it spinning).
4. Refine: bisect between the last value that didn't start the fan and the first that did, from standstill (step 2)
   each time, until they are at most a quarter of a coarse step apart (4 of 256 values). The result must have
   started the fan from standstill; a coarse result that doesn't (a fan that started late in the previous try) is
   moved up by that tolerance and tried again. The result errs on the high side.

Measured on the way:

- the **tach interval**: the median time between two changes of the reported RPM value (needs at least 3
  intervals). A driver that caches the tach value for a second reports a new value only once a second;
- the **spin-up delay**: the time from the readback of the result to the first spinning reading, from standstill;
- the **coast-down time**: the longest time from a stopping write until the fan counted as stopped.

They are saved as `breakawayPwm` (target value, before the `pwmMap`), `tachIntervalMillis`, `spinUpMillis` and
`coastDownMillis` in the `fanAnalysisInfo` record, and loaded by the daemon (`loadKickStartInfo`; the tach interval
and spin-up delay are capped at 10 s, the coast-down time at 30 s, a capped value is logged at INFO). A fan that
didn't stop or didn't start at all gets no breakaway value. A record without the values (data from an older version,
or analyzed with `kickStart.mode` `fixed` or `off`) is valid: the kick start uses its fallback value (only after the
target didn't start the fan) and default timing then (tach interval 1 s, spin-up delay 2 s, coast-down 5 s, see
[fan-controller.md](fan-controller.md#kick-start-from-standstill)). The fields can be added by a later separate
measurement of `minPwm`/`startPwm` without a format change.

**Why**: The start boundary is found by a binary search that moves the PWM value up and down, so it is closer to the
value that keeps a spinning fan turning than to the one that starts it (see
[Adaptive boundary search](#adaptive-boundary-search-instead-of-a-full-sweep)). For a large, slow fan the two were
32 and 116. The kick start needs the latter, and the smallest one that works, so it isn't louder than needed. Fixed
waits don't fit all fans: a slow tach or a slow-starting fan makes a short wait report a value that is too high (or a
failed kick at runtime), and a long wait for every fan makes the analysis and every failed kick slow.

**Who benefits**: Users of fans with static friction: they start reliably with a short, small kick.

**Alternatives considered**: Bisecting from standstill over the whole range (every successful try needs a stop with a
wait, which takes long for large fans; the coarse ascent only stops after the first success). Using the curve
measurement itself (it never starts from a known standstill). Learning only at runtime (the first starts would fail
or be loud). A separate measurement of the tach interval (it would need its own steady phase; the breakaway
measurement reads the RPM every 100 ms anyway).

**Trade-offs**: The analysis takes longer. A fan that starts at its start boundary costs one stop (about 3–15 s
depending on how fast it spins down) and one try (about 1–3 s). A fan whose breakaway value is far above its start
boundary (e.g. 116 and 40) costs about 5 failed tries of 6 s and 3–4 more stops: about 50 s for a fan that stops at
once, up to about 2 minutes for a large fan that coasts for 10–15 s (each stop then takes about 20 s: coast-down, the
standstill readings and a pause of half the coast-down). The tach interval is
only measured where the breakaway is (`kickStart.mode: auto`, a fan that stops). The value depends on the rotor
position and temperature; the kick start adds a margin and raises the value at runtime when a kick fails.

### Adaptive boundary search instead of a full sweep

**Decision**: The RPM curve is measured with a binary search for the start boundary, a top-band scan for the max
boundary and coarse interior sampling, followed by interpolation and smoothing (#480, which addressed #104 and #28).

**Why**: The previous approach stepped through the range and took about 7 minutes per fan, and single bad readings
produced spiky curves (#104). The adaptive approach took about 1.5 minutes and gives a smooth, monotonic curve. The
breakaway measurement (up to about 2 minutes) and the verification of the curve top (roughly 1 minute) came later, so
an analysis takes about one to a few minutes per fan.

**Who benefits**: Users with several fans and slow fans (less waiting, less noise). The controller, because a
monotonic, full-range curve has no gaps or spikes.

**Alternatives considered**: A full linear sweep with longer waits (#28): accurate, but slow.

**Trade-offs**:

- The binary search assumes "spins at PWM x" is monotonic and has no hysteresis. In practice a fan that slows down
  keeps spinning at lower PWM values than it needs to start from standstill. The search moves up and down, so the
  measured start boundary is a mix of both. fan2go therefore uses the same value for `minPwm` and `startPwm`. The
  PWM value that starts the fan from standstill is measured separately for the kick start (see
  [Measure the breakaway PWM value](#measure-the-breakaway-pwm-value)).
- Only the measured points are real data; the rest is interpolated and smoothed.

### Noise-aware, robust per-point measurement

**Decision**: A point is "spinning" only at 50 RPM or more. Each point is the median of `analysis.sampleCount`
samples. Large jumps wait for the fan to settle, judged adaptively against the observed noise (with
`maxRpmDiffForSettledFan` as the lower bound for the allowed drift), and give up after `analysis.settleTimeout`.

**Why**: Tach signals report small non-zero values for stopped fans and occasional outliers (#104). A fixed wait is
either too short for slow fans or wastes time for fast ones.

**Who benefits**: Users with noisy tach signals and slow-ramping fans or controllers.

**Trade-offs**: The 50 RPM threshold is hard-coded. Fans that really spin below 50 RPM are treated as stopped. The
500 ms sample interval and the settle rules are not configurable.

### Verify the PWM readback and wait `fanResponseDelay` between retries

**Decision**: Before measuring, `measureAtPwm` checks that the fan reports the expected PWM. Between retries it waits
`fanResponseDelay` (#512). A point that never matches is skipped. `fanResponseDelay` accepts sub-second values as a Go duration (`500ms`) (#542). Up to 0.16 it was
a plain number of seconds; since 1.0.0 it needs a unit like every duration.

**Why**: Some controllers (e.g. NCT6687 with the nct6687d driver) ramp the output slowly and serve cached values.
Retrying after only `pwmSetDelay` (5 ms) made every point a mismatch, and the analysis failed in under a second while
the fans were spinning (#511). Sub-second values let fast hardware finish the analysis sooner.

**Who benefits**: Users of slow embedded controllers (raise the delay) and of fast hardware (lower it).

**Trade-offs**: `fanResponseDelay` is a single global value; there is no per-fan override (unlike `pwmSetDelay`). A
skipped point in the start-boundary search makes the search try its neighbours first; if they are skipped too, the
search moves upwards, so the result can be too high.

### Optional serialized initialization (`runFanInitializationInParallel`)

**Decision**: With `runFanInitializationInParallel: false`, only one controller at a time runs a part that moves a
fan: the whole `RunInitialization` and the `setPwmToGetPwmMap` sweep. The lock is a channel
(`initializationSequenceLock`), so a waiting controller can be cancelled. Nested calls don't wait again. Fans whose
data is saved don't take the lock, unless their `setPwmToGetPwmMap` is missing and the sweep runs
again. A fan with `neverStop` and saved data is never swept like this: its controller stops with an error before it
writes to the fan (see "Re-analyze only on missing or corrupt data"). The default is `true` (parallel). A sweep that is needed because the
[known hardware quirks](../reference/hardware-quirks.md#persistence) entry of a fan doesn't apply anymore always takes the lock
(`initializeSequentially`), so only one such fan at a time is swept. A first analysis of another fan doesn't take
the lock in parallel mode, so it can run at the same time.

**Why**: Analyzing all fans at once stops all of them at the same time and heats up the system. Serializing keeps the
other fans under their previous control while one fan is measured. Before #549 the option had no effect: the lock was
only held in `computePwmMap`, which doesn't touch the hardware.

**Who benefits**: Systems with many fans or poor passive cooling (safety). Parallel analysis benefits users who want
the shortest first start.

**Trade-offs**: Serial analysis takes longer in total. The lock only covers one process; `fan2go fan init` can't run
next to the daemon anyway (see [the process lock](persistence.md#one-process-per-database-the-process-lock)).

### No continuous re-analysis at runtime

**Decision**: The saved curve, the derived boundaries and the breakaway PWM value don't change while fan2go runs. The
runtime adaptations are in memory only: the `neverStop` stall detection (if a fan with `neverStop: true` stalls, the
controller raises an in-memory offset on `minPwm` by 1), and the kick start (a kick that doesn't start the fan raises
the kick value for the rest of the run). They are not persisted and are lost on restart or reload (see
[Fan controller](fan-controller.md)).
`Fan.UpdateFanRpmCurveValue` exists, but nothing calls it.

**Why**: The curve is measured under controlled conditions (settle waits, median of samples). Runtime RPM readings are taken under changing PWM values and would add noise. Raising `minPwm` only in
memory is a safe reaction that doesn't spread a transient stall into the saved data.

**Who benefits**: Predictable behaviour; the saved data only changes on an explicit analysis.

**Trade-offs**: Fan aging, dust or a changed fan aren't picked up. The `minPwm` offset is learned again after every
restart.

## Configuration

Global keys (defaults from `setDefaultValues` in `internal/configuration/config.go`; `dbPath` is in
[persistence](persistence.md#configuration)):

| Key                              | Default                     | Used for                                                     |
|----------------------------------|-----------------------------|--------------------------------------------------------------|
| `runFanInitializationInParallel` | `true`                      | `false` analyzes one fan at a time (the example `fan2go.yaml` sets `false`) |
| `fanResponseDelay`               | `2s`                        | wait between readback retries and after small steps; a duration with a unit, plain numbers other than `0` are rejected |
| `maxRpmDiffForSettledFan`        | `20`                        | lower bound for the allowed mean drift when waiting for a fan to settle |
| `analysis.coarseStep`            | `16`                        | step of the max-boundary scan; interior uses `max(2 × coarseStep, 8)` |
| `analysis.sampleCount`           | `3`                         | RPM samples per point (median), must be >= 1                 |
| `analysis.sampleDelay`           | `200ms`                     | time between samples                                         |
| `analysis.settleTimeout`         | `30s`                       | max wait for a fan to settle                                 |
| `fanController.pwmSetDelay`      | `5ms`                       | in the sweep and `measureAtPwm`: the wait before the first readback. In the control loop, the readback counts as stale for `max(readbackDelay, pwmSetDelay)` after a write |

Per-fan keys:

| Key                 | Default      | Used for                                                          |
|---------------------|--------------|-------------------------------------------------------------------|
| `pwmMap`            | `autodetect` | `identity`, `linear`, `values` skip detection and the database. The bare map without `linear` or `values` was removed in 1.0.0: validation rejects it and shows the `values` block that replaces it |
| `setPwmToGetPwmMap` | `autodetect` | `identity`, `linear`, `values` skip the sweep and the database    |
| `minPwm`, `startPwm`, `maxPwm` | measured (`maxPwm`: full range) | override the values derived from the curve |
| `maxPwmRule`        | `fullRange`  | see [`maxPwm`](max-pwm.md#configuration)                          |
| `pwmSetDelay`       | global value | per-fan override of `fanController.pwmSetDelay`                   |
| `quirks.enabled`    | `true`       | `false` doesn't apply the [known hardware quirks](../reference/hardware-quirks.md) of the device |
| `kickStart.mode`    | `auto`       | only `auto` measures the breakaway PWM value, tach interval and spin-up delay ([fan-controller.md](fan-controller.md#kick-start-from-standstill)) |

CLI: `fan2go fan --id <id> init [--fan-response-delay <delay>] [--assume-pwm-map-identity]`,
`fan2go fan --id <id> reset`, `fan2go fan --id <id> curve` (see [persistence](persistence.md)).

## Known limitations and open questions

Measurement:

- `minPwm` and `startPwm` are not measured separately. The binary search mixes start-from-standstill and
  keep-spinning behaviour. The breakaway PWM value is measured separately, but only used for the kick start.
- A fan that spins at PWM 0 gets RPM 0 stored for PWM 0 anyway, and its `startPwm` becomes the next measured value.
- A fan whose output is quantized but whose readback isn't gets an identity `pwmMap` (see also
  [`maxPwm`](max-pwm.md#known-limitations-and-open-questions)).
- `fanResponseDelay` has no per-fan override; the settle sample interval (500 ms), the 50 RPM noise threshold and the
  2 s readback delay cap are hard-coded.

Fans that must not stop:

- An analysis of a hwmon or nvidia fan with `neverStop` and an RPM sensor stops the fan (first start, or after the
  saved RPM curve is lost or corrupt). A `neverStop` fan without an RPM sensor, or a file or cmd fan with `neverStop`,
  gets an assumed 1:1 `setPwmToGetPwmMap` until `fan init` measures it (or `neverStop` is removed).

Saved data that is older or stale:

- The breakaway measurement is skipped with `kickStart.mode` `fixed` or `off`; switching to `auto` later uses the
  fallback kick value (after trying the target) and the default kick timing until the next `fan init`. Data analyzed
  by an older version has no breakaway value or timing either.
- The readback delay is measured only during an analysis; data from older versions has none until `fan init`.
- Saved `pwmMap`s from before 1.0.0 are kept; quantized drivers get the grouped map only after a new analysis.
- Saved data is keyed by fan `id` and not invalidated when the hardware, the `pwmMap` config or the known hardware
  quirks entry changes (for the entry, fan2go warns, see [Persistence](../reference/hardware-quirks.md#persistence)).
  More limits of the storage are in [persistence](persistence.md#known-limitations-and-open-questions).

Runtime:

- A shutdown cancels a running analysis. The fan is handed back and no RPM curve is saved, so the next start measures
  it again from the beginning. A config reload (SIGHUP or a saved config file) doesn't: it is deferred until no fan is
  analyzed anymore, so the new config only takes effect after the analysis. See [Daemon](daemon.md#config-reload).
- The RPM curve is never updated at runtime; the `neverStop` `minPwm` offset and a kick value raised at runtime are
  not persisted.

## Moved sections

- <a id="maxpwm-is-the-full-range-the-saturation-point-is-opt-in"></a>`maxPwm` is the full range, the saturation point
  is opt-in: [`maxPwm`](max-pwm.md#maxpwm-is-the-full-range-the-saturation-point-is-opt-in).
