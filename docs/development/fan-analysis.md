# Fan initialization and analysis

Before fan2go can control a fan well, it needs to know how the fan reacts to PWM values: which values the driver
accepts, what it reports back, at which PWM the fan starts to spin and how the RPM grows with the PWM value. fan2go
measures this once per fan (the "initialization sequence") and stores the result in a local bbolt database, so later
starts skip the measurement. The code lives in `internal/controller/fan_analysis.go` (the RPM curve measurement),
`internal/controller/controller.go` (when to analyze, the PWM mappings, locking and hand-back),
`internal/controller/fan_analysis_breakaway.go` (the breakaway measurement), `internal/controller/kick_start.go` (the
kick start that uses it), `internal/persistence/persistence.go` (storage), `internal/persistence/analysis_info.go` (the
`fanAnalysisInfo` record), `internal/persistence/process_lock.go` (the process lock), `internal/fans/common.go`
(deriving `startPwm`/`maxPwm`) and `cmd/fan/init.go` / `cmd/fan/reset.go` (CLI).

## How it works

A fan controller (`DefaultFanController.Run`) goes through these steps before it starts its control loop:

```
Run
 ├─ prepareController            create the db directory, warn if neverStop can't be checked
 ├─ storeInitialFanState         snapshot pwm_enable and PWM for the hand-back
 ├─ wait sensor warm-up          2s + tempSensorPollingRate
 ├─ waitForCurve                 up to sensorWaitTimeout for a valid curve result
 ├─ runInitializationIfNeeded
 │    checkKnownQuirksOfSavedAnalysisData, refuseSetPwmToGetPwmMapSweepOfNeverStopFan
 │                                (hwmon fans), migrateSavedNvidiaPercentData
 │    LoadFanRpmData ── ok ─────────────────────────────────────────────┐
 │        ├─ missing / corrupt / no curve although the fan has an RPM    │
 │        │  sensor (hwmon, nvidia) ─► RunInitialization                 │
 │        │      lock (if runFanInitializationInParallel: false)         │
 │        │      computeFanSpecificMappings                              │
 │        │         setPwmToGetPwmMap: config | formula | db |              │
 │        │                            probe readback delay + sweep 0..255│
 │        │         pwmMap:            config | db | one value per level  │
 │        │      FanCurveAnalyzer.RunInitializationSequence              │
 │        │         start boundary ─► breakaway (kickStart auto) ─►      │
 │        │         max boundary ─► interior ─► cleanup + verification   │
 │        │      AttachFanRpmCurveData, SaveFanAnalysisInfo (quirk,      │
 │        │                     readback delay, breakaway, tach          │
 │        │                     interval, spin-up, coast-down,           │
 │        │                     saturation rule), SaveFanRpmData         │
 │        ├─ missing (file, cmd fan) ─► save the fixed linear curve      │
 │        └─ other error (e.g. db locked) ─► stop with an error          │
 ├─ AttachFanRpmCurveData  ◄────────────────────────────────────────────┘
 │      derives startPwm, maxPwm (and minPwm = startPwm) unless configured
 ├─ computeFanSpecificMappings   (loads the saved mappings; sweeps again if
 │                                 setPwmToGetPwmMap is missing or corrupt, or
 │                                 was assumed for a fan without neverStop now;
 │                                 neverStop fans aren't swept here: hwmon fans
 │                                 with an RPM sensor and saved data stopped with
 │                                 an error before LoadFanRpmData, the others get an assumed
 │                                 1:1 map; file and cmd fans are swept here on
 │                                 their first start)
 ├─ alignDerivedMaxPwmWithOutputLevels, applyMaxPwmRule, loadReadbackDelay,
 │  loadKickStartInfo
 └─ takeManualControl, control loop  (see fan-controller.md)
```

Main types and data:

- `setPwmToGetPwmMap` (`map[int]int`): for each raw value written to `pwm`, the value the driver reports back. Used to
  verify writes during the analysis and for the "third party changed the PWM" sanity check.
- `pwmMapping` (`[256]int`, configured as `pwmMap`): maps fan2go's internal target range 0..255 to the raw values that
  are written to the fan.
- `targetValuesWithDistinctPWMValue`: the target values (pre-`pwmMap`) whose mapped raw values differ. The analysis
  only measures these, so a fan with four raw speeds is measured at four target values, not 256.
- The RPM curve (`map[int]float64`): target value 0..255 to RPM. After cleanup it has a key for every value 0..255.
- `FanCurveAnalyzer`: runs the measurement. It writes through the controller (`setTargetPwm`), so the `pwmMap` is
  applied exactly once (#541).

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
   curve (see below).
3. **Interior** (`sampleInteriorCoarse`): measures every `max(2 * analysis.coarseStep, 8)`-th distinct value between
   the two boundaries, with settle waits for jumps of 8 or more target values (in practice always, since the step is
   at least 8 distinct values).
4. **Cleanup** (`rpmCurveMeasurementCleanup`): first drops the samples that are faster than the fan at higher PWM
   values (`removeRpmOutliers`, see
   [Ignore samples that are faster than the fan at higher PWM values](#ignore-samples-that-are-faster-than-the-fan-at-higher-pwm-values)).
   Then it sets every sample below the noise threshold, and everything below the first spinning sample, to 0, adds
   anchors at PWM 0 and 255, fills the range below the start PWM with step interpolation and the rest with linear
   interpolation, makes the curve monotonically increasing, and smooths the range between the derived start PWM and
   255 (both exclusive) with a Kalman filter. The start PWM and PWM 255 keep their values. Finally it decides the
   saturation rule of the curve (`saturationRuleOfCurve`, see "How the result is used"), which is saved in the
   analysis info.
5. **Verification of the curve top** (`cleanUpAndVerifyCurveTop`): if the saturation point of the cleaned curve is
   more than 8 values below the highest measured target value (or below it at all, if the cleanup gave the full
   range), or the sample at the highest one is suspect, the samples that decide it are measured again, with readings
   that can't come from a driver cache, and the cleanup runs again. Only fans with `maxPwmRule: saturation` (and no
   configured `maxPwm`) are measured again; for the others the analysis saves the saturation rule `unverified` instead. See
   [Ignore samples that are faster than the fan at higher PWM values](#ignore-samples-that-are-faster-than-the-fan-at-higher-pwm-values).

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
- `maxPwm`: by default (`maxPwmRule: fullRange` in the fan config) the full range: 255
  (`fans.FullRangeMaxPwm`), so curve value 255 (100%) is full speed. With `maxPwmRule: saturation`, the saturation
  point: the lowest target value (at or above `startPwm`) with at least 98% of the peak RPM (`fans.MaxPwmRpmRatio`),
  255 if there is none. The saturation rule that the analysis saved in the `fanAnalysisInfo` record (JSON
  field `maxPwmRule`, `fans.SaturationRule`) can raise it once the PWM mappings are known (`applyMaxPwmRule`, see below). See
  [`maxPwm` is the full range, the saturation point is opt-in](#maxpwm-is-the-full-range-the-saturation-point-is-opt-in).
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

The rest of this section is about fans with `maxPwmRule: saturation`. After the PWM mappings are known,
`alignDerivedMaxPwmWithOutputLevels` checks their saturation point against the output levels of the fan: target values whose raw values read back the same are one level. The curve between two measured
points is interpolated, so inside a level it can reach 98% although the level doesn't (8 levels: the curve reaches
98% inside level 6, which runs at 89%). The curve value at the first target value of a level counts for the whole
level, and `maxPwm` is raised to the first level that reaches 98% (255 if none).

Then `applyMaxPwmRule` applies the config key `maxPwmRule` of the fan (`fans.EffectiveSaturationRule`,
`fans.ApplySaturationRule`; it only raises `maxPwm`). Without `maxPwmRule: saturation` that is the full range,
whatever saturation rule the analysis saved, and it only logs at debug level. With it, it applies the saved saturation
rule and logs which one the fan uses, once per start of the fan controller. For data of an older version, it also
suggests `fan2go fan --id <id> init` if the saved data would give a saturation point more than 8 values lower
(`fans.LegacySaturationHintMinDifference`), so fans that don't saturate don't log the hint at every start.
`fan2go fan curve` uses the same threshold:

| Saved saturation rule | Saved by | `maxPwm` with `maxPwmRule: saturation` |
|---|---|---|
| `peakRatio` | an analysis of 1.0.0 or newer | the lowest target value with 98% of the peak RPM (above) |
| `unverified` | an analysis of 1.0.0 or newer of a fan without `maxPwmRule: saturation`, whose curve top would have to be measured again | the full range (255); the start of the fan controller suggests `fan init` |
| `fullRange` | an analysis of 1.0.0 or newer that found no saturation point it could rely on (below) | the full range (255); the analysis logs the reason as a warning, the start of the fan controller logs it as info |
| missing | fan2go 0.16 and older (no `fanAnalysisInfo` record), or a record without the field | the highest target value with 95% of the peak RPM (`fans.LegacyMaxPwmFromCurveData`), at least the `peakRatio` value: the rule of 0.16, which gives the full range for the curves 0.16 saved |
| unknown (e.g. a newer version) | | the full range, logged as a warning |

Development versions before 1.0.0 saved `peakRatio` without the config key: these fans use the full range too
until `maxPwmRule: saturation` is set.

The analysis saves the saturation rule `fullRange` if:

- the RPM values with at least 98% of the peak are backed by a single sample below the highest measured target value
  (a plateau of one sample, `saturationRuleOfCurve`). A plateau needs two samples, or the highest sample reaching 98% of
  the peak (a fan that doesn't saturate);
- the verification of the curve top can't measure a value again (the fan doesn't report the PWM value), or still
  needs to measure values after `maxCurveTopVerificationRounds` (4) rounds;
- the fan still doesn't spin at the highest measured target value after it was measured again, although it spins
  below.

A fan can get slower at high PWM values. The monotonic step lifts the top of the curve to the fastest sample, so
the curve can rest on a single sample and get `fullRange`. If the median of the verified samples at the three highest
verified target values is more than 5% slower than the median of the three fastest verified samples
(`isSlowingDownAtTop`; the sample at the highest measured value has to be verified), the analysis says that the fan
slows down at high PWM values and that `maxPwm` in the fan config limits it, instead of suggesting a new analysis,
which would give the same result. The medians and the 5% keep tach noise from triggering the message: a fan that
saturates early can get `fullRange` from a single fast sample of its noisy flat top. In a simulation with 3% noise
on every reading (1000 analyses of a fan saturating at PWM 150, 75 of them `fullRange`), 3 runs got the message
(with a single top sample compared to the fastest one and 2%: 17 of 200). A fan that slows down by less than about 5%
gets the general message, which also suggests `maxPwm`.

Only the two messages about the full range (slows down, implausible top) depend on the rule: the analysis logs them
as warnings only for fans with `maxPwmRule: saturation`, the others use the full range anyway. The warnings about
dropped outliers and "Unable to verify the top of the RPM curve" are logged for every fan.

`fan2go fan curve` applies the rule of the fan too, and shows it in the row "Max PWM Rule". Its row "Measured Max
PWM" is the saturation point of the saved data, also for fans that don't use it, marked "(unverified)" for the
saved saturation rule `unverified`; `fan init` logs it the same way. If the analysis info can't be
loaded (other than missing or corrupt), both the daemon and `fan2go fan curve` use the full range.

Values configured in the fan config (`minPwm`, `startPwm`, `maxPwm`) always win; a configured `maxPwm` also wins over
`maxPwmRule`. The control loop maps curve values
1..255 to `minPwm..maxPwm` (see [Fan controller](fan-controller.md)). The curve itself is also
shown by `fan2go fan --id <id> curve` and returned by the API.

## Design decisions

### Analyze once, persist, and reuse

**Decision**: The analysis runs only when there is no usable saved curve for the fan. The result is saved under the
fan `id` and loaded on every later start and config reload (see [Daemon](daemon.md)).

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

### `maxPwm` is the full range, the saturation point is opt-in

**Decision**: Without a configured `maxPwm`, a fan uses the full range: `maxPwm` is 255, so curve value
255 (100%) is full speed, like in 0.14-0.16. The per-fan key `maxPwmRule: saturation` makes `maxPwm` the saturation
point instead: the lowest target value whose RPM is at least 98% of the peak RPM of the curve, raised to the first
output level that reaches it (see "How the result is used"). `maxPwmRule: fullRange` is the default. A configured
`maxPwm` always wins. The fail-safe paths (`onSensorFailure: max`, and the `neverStop` stall check that stops the
controller "at max") never use the saturation point: they use the configured `maxPwm`, or full speed
(255) without one (`fans.FailSafeMaxPwm`).

**Why full range by default**: Users expect curve value 100% to be full speed. Every report about a derived `maxPwm`
before 0.14 was about one that was too low (#104, #184, #430: "My fan curve tells fan2go to go to 255 above 80
degrees, but it only goes to 210"), and the answer was always to configure `maxPwm: 255`. From 0.14 to 0.16 the
derived `maxPwm` was effectively always 255 (the highest value with 95% of the peak, on a curve the cleanup makes
monotonic), and nobody reported the unused top of the curve range of a saturating fan. A wrong saturation point
caps the fan silently and costs cooling; a full range that isn't needed only makes the top of the curve less fine.
The outlier filter and the verification (below) make the saturation point reliable against bad readings, but not
against a tach that clips at its highest measurable RPM, which looks like saturation. Finally, an opt-in can become
the default in a later major version, while changing a default after 1.0 breaks configs in either direction.

**Why `maxPwmRule` and not `maxPwm: auto`**: `maxPwm` stays a number in the config, the REST API and the code, and
numeric values keep working unchanged. An unset `minPwm`/`startPwm`/`maxPwm` already means "fan2go decides", so a
value `auto` would suggest that leaving `maxPwm` out is something else than automatic. The separate key names both
behaviours (`fullRange` can be written explicitly), follows other enum keys like `kickStart.mode` and
`onSensorFailure`, and leaves room for more rules. A configured `maxPwm` wins over it, like it wins over every
derived value, and validation warns if both are set.

**The 98% ratio**: Before 1.0.0, the derived `maxPwm` was the *highest* value with 95% of the peak, which was always
255 on the cleaned-up curve. For the saturation point, the ratio was chosen with a simulation of the full analysis
(`RunInitializationSequence` with median of 3 samples, interpolation, monotonic fill and Kalman smoothing), 30 runs
per fan model and tach noise of 1% and 3%. The continuous models were simulated again with the outlier filter and the
verification of the curve top (the test fan of the analysis tests, Gaussian noise on every reading, a fixed seed).
The quantized models are from the first simulation, before both:

| Fan model, noise | 95%: RPM at `maxPwm` (worst) | 98%: RPM at `maxPwm` (worst) | 98%: `maxPwm` (median) | 98%: `maxPwm` (median), first simulation |
|---|---|---|---|---|
| linear, 1% | 95.3% | 98.3% | 255 | 255 |
| linear, 3% | 94.0% | 97.9% | 255 | 255 |
| concave (`pwm^0.6`), 3% | 95.2% | 97.6% | 255 | 255 |
| saturates at PWM 150, 1% | 96.5% | 100% | 158 | 168 |
| saturates at PWM 150, 3% | 96.0% | 98.5% | 213 | 179 |
| soft saturation (`1-e^(-pwm/35)`), 3% | 95.6% | 98.4% | 237 | 214 |
| 101 levels (Corsair formula), 3% (first simulation) | 91.9% | 95.9% | 255 | 255 |
| 8 levels, with level alignment (first simulation) | 89.3% (without alignment) | 100% | 255 (top level from 224) | 255 |

The 95% column is the lowest target value with 95% of the peak of the same curves. With 3% noise, the verification
raises the median saturation point of a fan that saturates at PWM 150 from 179 to 213: it measures the samples that
decide it again, and a sample that reached 98% of the noisy peak only by its noise usually doesn't the second time.
That is the safe direction.

With 95%, fans that don't saturate lose up to 5-7% of their top speed at the highest curve value, about twice the
tach noise. 98% keeps that loss within the noise (1-3%) and still cuts off most of the flat top of a saturating fan.
The Kalman filter lags behind a rising curve, so smoothing can only move the saturation point up (towards full
speed). Without the level alignment, the interpolated curve of a fan with 8 levels reaches 98% inside the second
highest level, and the fan would never reach its top level.

The fail-safe paths need full speed, not "98% of it": a derived value can be wrong (noise, a fan that was replaced),
and the stall check shouldn't give up below full speed.

**Who benefits**: Everybody: curve value 100% means full speed, as before 1.0.0, and the fail-safe speed is full
speed, independent of the measurement. Fans that saturate early can use the whole curve range for speed changes with
`maxPwmRule: saturation` (a fan saturating at PWM 150 otherwise uses the upper 40% of the curve range for no change
in speed).

**Alternatives considered**: The saturation point as the default (the first design for 1.0.0): it changes what 100%
means for every fan without a configured `maxPwm`, and existing curves would run saturating fans slower (curve value
128 from PWM 143 to 89 for a fan saturating at 150). `maxPwm: auto` (above). For the ratio: 95% (the old constant)
loses too much top speed on linear fans; 99% is within the noise, so the result varies much more (first simulation,
fan saturating at 150, 3% noise: 169 to 255, median 199). Measuring the saturation point separately (a slow descent
from 255): slower, and the boundary search already measures the top range.

**Trade-offs**: By default, a fan that saturates early changes its speed only in the lower part of the curve range;
users who want the whole range for it set `maxPwmRule: saturation` (or `maxPwm`). With `maxPwmRule: saturation`, a
fan that doesn't saturate runs up to about 2-3% slower at the highest curve value (the measured 98% plus noise), and
a fan whose output is quantized but whose readback isn't (the levels are unknown) can get a saturation point inside
its second highest level; set `maxPwm` for such a fan. `fan2go fan curve` shows the value derived from the curve,
before the level alignment.

### The saved saturation rule of the curve

**Decision**: The analysis saves the rule that derives the saturation point from its curve in the `fanAnalysisInfo`
record (`fans.SaturationRule`, JSON field `maxPwmRule`: `peakRatio`, `fullRange` or `unverified`). Fans without `maxPwmRule: saturation` ignore it. For
fans with it, data without a saved rule (analyzed by 0.16 or older, which wrote no record, or by a development
version before the field existed) keeps the rule of 0.16: the highest target value with 95% of the peak RPM, which
is the full range for the curves 0.16 saved. Data with `unverified` uses the full range. `fan2go fan --id <id> init`
analyzes the fan again and saves a verified rule; every start of the fan controller says so (for data of older
versions only if the saturation point would be more than 8 values lower).

**Why**: The saved curves of 0.16 were measured without the outlier filter and the verification (below), so one bad
sample in them could cap the fan. The curve of an analysis without `maxPwmRule: saturation` isn't verified at the
top either (see the trade-offs below). Using the full range for such data until a new analysis is the safe
direction. Saving the rule with the curve, and not deciding it at every start, keeps a fan on the result its analysis
verified.

**Alternatives considered**: Plain 255 for old data: the same result for every curve 0.16 saved (the old rule gives
255 for a monotonic curve with the peak at 255), but the old rule also reproduces 0.16 for any other curve.
Analyzing old data again on the first start: makes every upgrade measure all fans, which takes minutes per fan.

**Trade-offs**: A fan that saturates early and was analyzed by an older version, or without `maxPwmRule:
saturation`, needs `fan init` after the key is set. A fan that doesn't saturate usually doesn't: its curve top needs
no verification, so the analysis saves `peakRatio` for it anyway.

### Ignore samples that are faster than the fan at higher PWM values

**Decision**: The analysis keeps a single bad RPM reading from lowering the saturation point (the `maxPwm` of
`maxPwmRule: saturation`, called `maxPwm` in this section) in three steps:

1. **Outlier filter** (`removeRpmOutliers`): before the cleanup makes the curve monotonic, it drops every spinning
   sample whose RPM times `rpmOutlierRatio` (95%) is above a reference: the lower of the median RPM of all spinning
   samples at higher target values and the median of the next three of them (`rpmOutlierReference`). Samples with
   fewer than two spinning samples above them are kept (so the highest one always is). Slow samples are kept: the
   monotonic step lifts them. The analysis logs the dropped samples as a warning.
2. **Verification of the curve top** (`cleanUpAndVerifyCurveTop`), only for fans with `maxPwmRule: saturation` and no
   configured `maxPwm`: the analysis still controls the fan at this point.
   If the derived `maxPwm` is more than 8 values below the highest measured target value
   (`curveTopVerificationMinPwmDifference`, the same threshold as the hint for data of older versions), or below it
   at all if the cleanup gave the full range, it measures again every measured value from
   the highest one at or below `maxPwm` up to the highest one, starting lower if a lower sample (except the dropped
   outliers) reaches 98% of the RPM at `maxPwm` (`curveTopValuesToVerify`). It also measures the highest value again
   if its sample is suspect: not spinning, or more than 2% slower than the median of the three spinning samples
   below it (`isTopSampleSuspect`). Each value is measured once more, with a settle wait and 3 readings at least 2 s
   apart (longer than the measured readback delay, if that is longer). Their median replaces the sample; changes of
   more than 2% are logged. Then the cleanup runs again, until `maxPwm` rests on verified samples only. For other
   fans, the analysis saves the saturation rule `unverified` if it would measure a value again, and doesn't
   measure it.
3. **Fallback**: the analysis saves the saturation rule `fullRange` (the fan uses the full range, see "How the
   result is used") if the top of
   the cleaned curve rests on a single sample (this includes a fan that gets slower at high PWM values), if a value
   can't be measured again, if the verification needs more than 4 rounds, or if the fan still doesn't spin at the
   highest measured value.

**Why**: A fan doesn't get slower when the PWM value rises, so such a sample is a bad reading. Each point is the
median of `analysis.sampleCount` samples taken `analysis.sampleDelay` apart, but drivers that cache the RPM value
(e.g. `it87`, about 1.5 s) report the same reading for all of them, so one garbage reading becomes the point. The
monotonic step then lifts every higher value to it, and the derived `maxPwm` drops to it: a reading of 2100 RPM at
PWM 64 on a fan that runs at 400-2000 RPM gave a `maxPwm` of 73, about 29% duty at the highest curve value.

A filter alone can't tell a bad reading close to the top speed from noise. A reading of e.g. the speed of another
fan at full speed (a channel mix-up of a Super I/O chip) passes it, and the monotonic step lifts the curve to it:
1990 RPM at PWM 82 and 114 on a fan that saturates at PWM 150 with 2000 RPM gave a `maxPwm` of 89 instead of 154.
Only measuring again tells them apart. The readings of the verification are further apart than a driver caches the
value, so a bad reading can't repeat from the cache, and their median ignores one bad reading among them. A slow bad
reading at the highest value hides a fan that only gets fast at full speed (2500 RPM at 255 and 1500 RPM at 254
gave a `maxPwm` of 252), so it is measured again too.

A simulation with the test fan of the analysis tests (one bad reading of 90-110% of the peak RPM at a random
measured value, cached for 1.5 s, 5000 runs per fan model) gave a `maxPwm` more than 8 values below the one without
the bad reading in 154 (linear), 325 (saturating at PWM 150) and 339 (soft saturation) runs without the filter and
the verification, in 111/97/163 runs with the filter only, and in none with both. With two bad readings (1000 runs
per model): 56/121/143 without, 36/44/71 with the filter only, none with both.

**Alternatives considered**: A Hampel filter (median and MAD of the neighbours): it needs a tolerance for the
legitimate jumps of quantized fans, and it can lower the top sample of a fan that jumps to full speed at 255. A
filter tolerance of 98% instead of 95%: it drops the fast samples of the noisy flat top of a saturating fan, except
the two highest ones, which raises the peak and so `maxPwm` of saturating fans (a test pins this,
`TestRpmCurveMeasurementCleanup_NoisyFlatTop_KeepsTheFastSamples`). Measuring every value twice: doubles the analysis time; the verification only measures the values
that decide `maxPwm`.

**Trade-offs**: The verification makes the analysis of fans with `maxPwmRule: saturation` longer: each value
measured again takes a settle wait and about 4 s of readings. Fans that use the full range don't need it, so their
analysis skips it; if `maxPwmRule: saturation` is set later, a fan whose curve top needs it has to be analyzed again
(`fan init`). A fan that doesn't saturate usually isn't measured again, because its `maxPwm` is within 8
values of the top. A fan that saturates early has every measured value of its flat top measured again (with a step of
16, e.g. the 8 values 146-255 of a fan that saturates at PWM 150, so roughly 1 minute). A bad reading that lowers
`maxPwm` by at most 8 values isn't measured again. With tach
noise, `maxPwm` of saturating fans is higher than without the verification (see the simulation above).

The protection has limits. A bad reading below the verified range that stays below 98% of the RPM at `maxPwm` is
not measured again; it can only move `maxPwm` as far as the Kalman smoothing does. The verification doesn't help if
the bad readings repeat for longer than its readings are apart (2 s, or the measured readback delay), or if two of
its three readings at a value are bad. The filter misses a bad point only if more than half of all samples above
it are bad and two of the next three above it are bad too.

### Measure the readback delay

**Decision**: fan2go measures how long a fan takes to report a written PWM value, during the analysis:

- Before the sweep, `probeReadbackDelay` writes 0 and 255 alternately (4 writes, the first one far from the current
  value) and polls the readback every 5 ms until it changes, up to 2 s each.
- The sweep waits for each value until the readback changes (several values can have the same level), up to twice
  the longest observed delay, at least `pwmSetDelay`.
- `measureAtPwm` polls until the readback matches (see above) and records the time.

The longest delay observed (capped at 2 s, rounded up to ms) is saved as `readbackDelayMillis` in the `fanAnalysisInfo`
record ([details](../reference/hardware-quirks.md#persistence)), for fans whose PWM can be read back (not nvidia fans: fan2go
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
next to the daemon anyway (see "`fan2go fan init`" below).

### Persistence: one bbolt file, opened per operation

**Decision**: Data is stored in a bbolt database at `dbPath` (default `/var/lib/fan2go/fan2go.db`). The daemon calls
`Persistence.Init`, which creates the parent directory (mode 0755); the file is created with mode 0600. In a
directory that fails the trust check (`persistence.CheckDatabaseTrust`, `internal/persistence/trust.go`), the file is
opened with `O_NOFOLLOW`. Every
`Load`/`Save`/`Delete` opens the database, runs one transaction and closes it again. bbolt takes an exclusive
file lock on open and waits up to 1 minute (`bolt.Options{Timeout: 1 * time.Minute}`) before it gives up.

Data format: five buckets, keyed by fan `id`, values are JSON, and the `meta` bucket with the format version of the
database (see [Database format version](#database-format-version-refuse-a-newer-one)):

| Bucket                 | Content                                  | Example                       |
|------------------------|------------------------------------------|-------------------------------|
| `fans`                 | RPM curve, target PWM to RPM (or `null`) | `{"0":0,"1":0,...,"255":1510}`|
| `fanSetPwmToGetPwmMap` | set PWM to reported PWM                  | `{"0":0,"1":1,...}`           |
| `fanPwmMapping`        | `pwmMap`, an array of exactly 256 values | `[0,1,2,...,255]`             |
| `fanOriginalState`     | state before fan2go took control, only while it controls the fan | `{"hardware":"hwmon:nct6798/1/pwm1","controlMode":2,"automaticControlMode":5,"pwm":120,"fan":{"version":1,"hwMon":{"platform":"nct6798","index":1,"rpmChannel":1,"pwmChannel":1,"hwmonName":"nct6798",...}}}` |
| `fanAnalysisInfo`      | known hardware quirks entry the analysis data of a hwmon fan was measured with ([details](../reference/hardware-quirks.md#persistence)), the measured readback delay (fans whose PWM can be read back), and the measured breakaway PWM value, tach interval, spin-up delay and coast-down time, the saturation rule of the curve, and whether the saved `setPwmToGetPwmMap` was assumed for a `neverStop` fan (`assumedSetPwmToGetPwmMap`, also for file and cmd fans; see [`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended)), and the range of the saved PWM values (`pwmRange`, 255; a record without it has nvidia values in percent, converted on start, see [fan-controller.md](fan-controller.md#nvidia-fans-use-0255-like-every-other-fan-type)) | `{"quirk":"corsaircpro","quirkVersion":1,"readbackDelayMillis":0,"breakawayPwm":116,"tachIntervalMillis":1000,"spinUpMillis":1800,"coastDownMillis":6500,"maxPwmRule":"peakRatio","pwmRange":255}` |

A fan without an RPM sensor stores `null` in `fans`: it counts as "analyzed, no curve" as long as the fan has no
RPM sensor. If a hwmon or nvidia fan has one later (a fixed `rpmChannel`, a driver that was loaded late), the `null`
curve counts as missing and the fan is analyzed again. File and cmd fans store their fixed linear curve (0..255 to
0..255). It isn't a measurement: their boundaries come from the config, and it doesn't count as a working tach for
the stall check and the kick start (`tachIsCredible`). `fan2go fan curve` shows it, though.

A database is used by one fan2go process at a time: the daemon, `fan init`, `fan reset` and the writing forms of
`fan speed` and `fan mode` take an advisory lock (`flock`) on `<dbPath>.lock` and refuse to run if another process
holds it (`persistence.AcquireProcessLock`). The file contains the PID of the holder for the error message. The kernel
releases the lock when the process exits, also after `SIGKILL`, so a lock file left behind never blocks and needs no
stale-PID check. If the directory of `dbPath` doesn't exist, `fan speed <value>` and `fan mode <value>` take no lock
(no daemon has used it). A user that can't write the lock file (`fan speed <value>` for a file fan, without root) takes a
shared lock on it instead (`persistence.AcquireProcessLockShared`). Read-only commands don't take the lock: `fan curve`,
`fan rpm`, and `fan speed` and `fan mode` without a value.

**Why**: bbolt is an embedded, pure Go key-value store: no external service, one file, crash-safe transactions. Opening
it per operation lets the read-only CLI commands (`fan curve`, `fan rpm`) read the file while the daemon runs,
because no process keeps the bbolt lock. `fan init` and `fan reset` take the exclusive process lock and refuse to run
next to the daemon. JSON values are easy to inspect and tolerant of small type changes. The reasons for bbolt and
JSON aren't documented; this is the likely rationale.

**Who benefits**: Packagers (no service dependency, one path to configure), users who run CLI commands while the
daemon runs.

**Trade-offs**: Every access pays for opening the file and taking the lock; parallel controllers in one process
serialize on it. If another process keeps the file open for more than a minute, loads fail and the affected
controllers stop (see above). Analysis data of fans that were removed from the config is never cleaned up.
`fanOriginalState` is not analysis data: it is described in [fan-controller.md](fan-controller.md), uses a 5 s lock
timeout, and its entries of removed fans are deleted at daemon start.

### Database format version: refuse a newer one

**Decision**: The `meta` bucket holds the key `formatVersion`, a decimal number (`persistence.FormatVersion`, 1). Every
open of the database (`openPersistenceFile`) checks it. A database without it has version 1 (the format of the
versions before it was introduced) and gets it written. A database with a newer version, or one that can't be read
as a number, is closed again without reading or changing anything: every `Load`/`Save`/`Delete` returns an error that
wraps `persistence.ErrUnsupportedFormat`, which is not `IsMissingOrCorrupt`, so no entry is deleted as corrupt and no
fan is analyzed again. The daemon checks the version right after it took the process lock, before it touches a fan
(`persistence.CheckFormatVersion`), and exits with a config error (code 78), so systemd doesn't restart it. `fan init`
and `fan reset` check it before they touch a fan (`openPersistenceExclusively`). The error says to install the newer
version again or to move the database away. RELEASING.md says when to increment the version.

**Why**: Without a version, an older fan2go (after a downgrade) deletes the entries that it can't parse as corrupt
(see above) and analyzes the fans again, which stops them. Worse, it may parse an entry whose meaning has changed and
control the fans with wrong data. Refusing to start leaves the fans with the firmware or driver, as before fan2go ran,
and keeps the data for the newer version. Running without the database was rejected: every fan without usable data
would have to be analyzed (and stopped) on every start, and the original fan states for the hand back after a crash
couldn't be saved.

**Who benefits**: Users who downgrade after a problem with a new release: the newer version keeps its data, and the
older one doesn't stop the fans for an analysis or run them with misread data.

**Trade-offs**: A downgrade across a format version needs the user to act (move the database away, which means a
new analysis). Releases up to 0.16.0 don't check the version: they ignore the `meta` bucket and may delete entries
they can't parse. While the daemon refuses to start, fans that a crashed newer version didn't hand back stay as it
left them: their saved original states are in the database the older version doesn't read.

### `fan2go fan init`: fresh data, replaced on success, and hand-back

**Decision**: `fan2go fan --id <id> init` measures the fan again with `RunInitializationAndRestore`: the
`setPwmToGetPwmMap` (unless it comes from the config or a known readback formula), the `pwmMap` and the RPM curve.
It doesn't use the saved data of the fan (`freshAnalysis`), and doesn't change it until the analysis succeeded. Then
it deletes the saved RPM curve, `setPwmToGetPwmMap`, `pwmMap` and analysis info, and saves the new ones
in one transaction (`Persistence.ReplaceFanAnalysisData`). A failed or interrupted run, or a failed save, keeps the saved
data. It prints the measured curve. It always hands the fan back afterwards: on success, on errors, on SIGINT/SIGTERM
and on panics (unless it failed before writing to the fan). Hand-back means the original control mode and PWM, or
`controlMode.onExit` (see [Fan controller](fan-controller.md)). Like the daemon, it saves the original state in
`fanOriginalState` while it controls the fan, uses a saved one (left behind by a killed daemon or `fan init`) instead
of the current state, and deletes it after a complete hand-back. Flags: `--fan-response-delay` (`-e`) and
`--assume-pwm-map-identity`. `fan2go fan --id <id> reset` deletes the data. If there is a saved original state, it
first hands the fan back to it like the start does for a fan without a controller (with the saved fan config and
`onExit`), and then deletes it, also if the hand back was incomplete, the fan can't be found, or the database fails
its permission check for the saved config of a `cmd` or `file` fan (the command doesn't run, the file isn't written;
see "Hand back the fans of an earlier run" in [daemon.md](daemon.md)). It accepts the id of a fan that is not configured anymore if it
has a saved original state. For a configured fan whose device can't be found (e.g. a removed hwmon chip), it still
hands back and deletes the saved original state, then fails with the lookup error: the analysis data is kept. Only a
config that can't be loaded stops it before the saved state is touched.
`fan init` sweeps fans with `neverStop` too (see [`neverStop` fans aren't swept unattended](#neverstop-fans-arent-swept-unattended)).

Both commands create the database directory (`Persistence.Init`), and both refuse to run while the daemon (or
another `fan init`/`reset`) uses the same database: "another fan2go process (PID 1234) uses the fan2go database
(lock file /var/lib/fan2go/fan2go.db.lock). Is the fan2go daemon running? Stop it first (e.g. 'sudo systemctl stop
fan2go'), then run this command again". The daemon refuses to start while one of them runs.

Errors saving the result are returned (the analysis fails), in `fan init` and in the daemon. Before, the daemon only
logged a failed save and then failed with a confusing "not exist" when it loaded the data again.

**Why**: Before #512, a failed or interrupted `fan init` left the fan in manual mode, in one case at PWM 255 (#511).
Before #549, a successful run left the fan in manual mode at the last PWM of the analysis while the daemon was stopped.
Before 1.0.0, `fan init` deleted the data before it measured, so a failed or interrupted run lost valid data and the
next start ran an unexpected analysis. It could also run next to the daemon: both wrote to the same fan, the
measurement was garbage, and the daemon kept its old data. The API can't be used to detect the daemon, because it is
off by default. On a system where the daemon never ran, the commands failed with "no such file or directory".

**Who benefits**: Users re-analyzing a fan by hand, especially without the daemon running: the fan never stays at an
arbitrary speed, and the old data survives a failed run.

**Trade-offs**: The daemon has to be stopped for `fan init` and `fan reset`, also to analyze a fan it doesn't control.
The daemon (which analyzes only fans without usable data) saves the analysis info and then the curve, in two
transactions; if it is killed in between, the curve is missing, and the next start analyzes the fan again. The other
order would leave a curve without its record, which counts as data of an older version (see
[Persistence](../reference/hardware-quirks.md#persistence)).

### No continuous re-analysis at runtime

**Decision**: The saved curve, the derived boundaries and the breakaway PWM value don't change while fan2go runs. The
runtime adaptations are in memory only: the `neverStop` stall detection (if a fan with `neverStop: true` stalls, the
controller raises an in-memory offset on `minPwm` by 1), and the kick start (a kick that doesn't start the fan raises
the kick value for the rest of the run). They are not persisted and are lost on restart or reload (see
[Fan controller](fan-controller.md)).
`Fan.UpdateFanRpmCurveValue` exists, but nothing calls it.

**Why**: The reason isn't documented. Likely: the curve is measured under controlled conditions (settle waits, median
of samples). Runtime RPM readings are taken under changing PWM values and would add noise. Raising `minPwm` only in
memory is a safe reaction that doesn't spread a transient stall into the saved data.

**Who benefits**: Predictable behaviour; the saved data only changes on an explicit analysis.

**Trade-offs**: Fan aging, dust or a changed fan aren't picked up. The `minPwm` offset is learned again after every
restart.

## Configuration

Global keys (defaults from `setDefaultValues` in `internal/configuration/config.go`):

| Key                              | Default                     | Used for                                                     |
|----------------------------------|-----------------------------|--------------------------------------------------------------|
| `dbPath`                         | `/var/lib/fan2go/fan2go.db` | bbolt database file; not reloadable (restart needed)         |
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
| `maxPwmRule`        | `fullRange`  | `saturation` uses the saturation point as `maxPwm` and verifies the curve top during the analysis |
| `pwmSetDelay`       | global value | per-fan override of `fanController.pwmSetDelay`                   |
| `quirks.enabled`    | `true`       | `false` doesn't apply the [known hardware quirks](../reference/hardware-quirks.md) of the device |
| `kickStart.mode`    | `auto`       | only `auto` measures the breakaway PWM value, tach interval and spin-up delay ([fan-controller.md](fan-controller.md#kick-start-from-standstill)) |

CLI: `fan2go fan --id <id> init [--fan-response-delay <delay>] [--assume-pwm-map-identity]`,
`fan2go fan --id <id> reset`, `fan2go fan --id <id> curve`.

## Known limitations and open questions

- `minPwm` and `startPwm` are not measured separately. The binary search mixes start-from-standstill and
  keep-spinning behaviour. The breakaway PWM value is measured separately, but only used for the kick start.
- The breakaway measurement is skipped with `kickStart.mode` `fixed` or `off`; switching to `auto` later uses the
  fallback kick value (after trying the target) and the default kick timing until the next `fan init`. Data analyzed by an older version has
  no breakaway value or timing either.
- An analysis of a hwmon or nvidia fan with `neverStop` and an RPM sensor stops the fan (first start, or after the
  saved RPM curve is lost or corrupt). A `neverStop` fan without an RPM sensor, or a file or cmd fan with `neverStop`,
  gets an assumed 1:1 `setPwmToGetPwmMap` until `fan init` measures it (or `neverStop` is removed).
- A fan that spins at PWM 0 gets RPM 0 stored for PWM 0 anyway, and its `startPwm` becomes the next measured value.
- Saved data is keyed by fan `id` and not invalidated when the hardware, the `pwmMap` config or the known hardware
  quirks entry changes (for the entry, fan2go warns, see [Persistence](../reference/hardware-quirks.md#persistence)).
- A fan whose output is quantized but whose readback isn't gets an identity `pwmMap`, and with `maxPwmRule:
  saturation` its saturation point can be inside its second highest level. Set `maxPwm` (and a `pwmMap`) for such a
  fan.
- Saved `pwmMap`s from before 1.0.0 are kept; quantized drivers get the grouped map only after a new analysis.
- The readback delay is measured only during an analysis; data from older versions has none until `fan init`.
- With `maxPwmRule: saturation`, the saturation point cuts off the top 2% of the speed of fans that don't saturate.
- With `maxPwmRule: saturation`, data analyzed by 0.16 or older, or by an analysis without the key whose curve top
  needed verification, uses the full range until `fan init`.
- The verification of the curve top makes the analysis of a fan with `maxPwmRule: saturation` that saturates early
  longer (roughly 1 minute). Its constants (3 readings, 2 s apart, 4 rounds, the threshold of 8 values) are
  hard-coded.
- With `maxPwmRule: saturation`, a fan that gets slower at high PWM values uses the full range until `maxPwm` is set
  in the fan config. The
  analysis only says why if the fan slows down by more than 5%; with heavy tach noise, it rarely says so for a fan
  that doesn't.
- A running daemon doesn't pick up data written by `fan init` until restart or reload; it has to be stopped for
  `fan init` anyway.
- A shutdown cancels a running analysis. The fan is handed back and no RPM curve is saved, so the next start measures
  it again from the beginning. A config reload (SIGHUP or a saved config file) doesn't: it is deferred until no fan is
  analyzed anymore, so the new config only takes effect after the analysis. See [Daemon](daemon.md#config-reload).
- `dbPath` changes need a restart: the daemon creates its persistence once (`RunDaemon`) and reuses it on reload
  (a reload logs a warning if `dbPath` changed).
- `fanResponseDelay` has no per-fan override; the settle sample interval (500 ms), the 50 RPM noise threshold, the
  98% max ratio and the 2 s readback delay cap are hard-coded.
- The RPM curve is never updated at runtime; the `neverStop` `minPwm` offset and a kick value raised at runtime are
  not persisted.
- Entries of fans removed from the config stay in the database.
