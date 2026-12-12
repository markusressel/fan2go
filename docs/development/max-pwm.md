# `maxPwm` and the saturation point

`maxPwm` is the target value a fan runs at for the highest curve value (255, 100%). By default it is 255, the full
range, so 100% is full speed. With `maxPwmRule: saturation`, fan2go derives it from the RPM curve that the
[fan analysis](fan-analysis.md) measured: the saturation point, where the fan stops getting faster. This document
describes how that point is derived, why the full range is the default, and how the analysis protects the saturation
point against bad RPM readings.

The code lives in `internal/fans/common.go` (`ComputePwmBoundariesFromCurveData`, `SaturationRule`,
`EffectiveSaturationRule`, `ApplySaturationRule`, `FailSafeMaxPwm`), `internal/controller/controller.go`
(`alignDerivedMaxPwmWithOutputLevels`, `applyMaxPwmRule`) and `internal/controller/fan_analysis.go`
(`removeRpmOutliers`, `cleanUpAndVerifyCurveTop`, `saturationRuleOfCurve`).

## Overview

### Terms

- **Full range**: `maxPwm` 255 (`fans.FullRangeMaxPwm`).
- **Peak RPM**: the highest RPM of the cleaned-up curve.
- **Saturation point**: the lowest target value (at or above `startPwm`) with at least 98% of the peak RPM
  (`fans.MaxPwmRpmRatio`), 255 if there is none.
- **Curve top**: the measured samples at the highest target values, which decide the saturation point.
- **Fail-safe speed** (`fans.FailSafeMaxPwm`): the configured `maxPwm`, or 255 without one. Never a derived value.

### The config key and the saved rule

Two things have similar names. The config key decides whether a fan uses its saturation point at all; the analysis
saves, with the curve, how far the saturation point of that curve can be trusted:

| | Config key `maxPwmRule` (per fan) | Saved saturation rule (`fanAnalysisInfo`, JSON field `maxPwmRule`, `fans.SaturationRule`) |
|---|---|---|
| Set by | the user | the analysis |
| Values | `fullRange` (default), `saturation` | `peakRatio`, `fullRange`, `unverified`; missing for data of 0.16 and older (no record) and for a record without the field (development versions) |
| Effect | `fullRange`: `maxPwm` is 255, whatever is saved. `saturation`: the saved rule decides | only with `maxPwmRule: saturation`, see the [table below](#deriving-maxpwm-with-maxpwmrule-saturation) |

A configured `maxPwm` wins over both.

### Questions

- **Why is my `maxPwm` 255?** It is the default (`maxPwmRule: fullRange`), see
  [the decision](#maxpwm-is-the-full-range-the-saturation-point-is-opt-in).
- **I set `maxPwmRule: saturation`, why is `maxPwm` still 255?** The saved rule is `unverified` (the fan was
  analyzed without the key), `fullRange` (the analysis found no saturation point it could rely on), or the fan doesn't
  saturate. The start of the fan controller logs which one. `fan2go fan --id <id> init` analyzes the fan again.
- **Why does `onSensorFailure: max` run the fan faster than the curve does at 100%?** Only with `maxPwmRule:
  saturation` and no configured `maxPwm`: then 100% is the saturation point, but the fail-safe paths use the fail-safe
  speed (255), never the saturation point.

## How it works

### Deriving `maxPwm` with `maxPwmRule: saturation`

`AttachFanRpmCurveData` derives the saturation point from the curve (see
[How the result is used](fan-analysis.md#how-the-result-is-used)). The saturation rule that the analysis saved can
raise it once the PWM mappings are known.

After the PWM mappings are known, `alignDerivedMaxPwmWithOutputLevels` checks the saturation point against the output
levels of the fan: target values whose raw values read back the same are one level. The curve between two measured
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
| `peakRatio` | an analysis of 1.0.0 or newer | the saturation point (see [Terms](#terms)) |
| `unverified` | an analysis of 1.0.0 or newer of a fan without `maxPwmRule: saturation`, whose curve top would have to be measured again | the full range (255); the start of the fan controller suggests `fan init` |
| `fullRange` | an analysis of 1.0.0 or newer that found no saturation point it could rely on ([below](#when-the-analysis-saves-fullrange)) | the full range (255); the analysis logs the reason as a warning, the start of the fan controller logs it as info |
| missing | fan2go 0.16 and older (no `fanAnalysisInfo` record), or a record without the field | the highest target value with 95% of the peak RPM (`fans.LegacyMaxPwmFromCurveData`), at least the `peakRatio` value: the rule of 0.16, which gives the full range for the curves 0.16 saved |
| unknown (e.g. a newer version) | | the full range, logged as a warning |

Development versions before 1.0.0 saved `peakRatio` without the config key: these fans use the full range too
until `maxPwmRule: saturation` is set.

### When the analysis saves `fullRange`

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
saturates early can get `fullRange` from a single fast sample of its noisy flat top. A fan that slows down by
less than about 5% gets the general message, which also suggests `maxPwm`.

??? note "Evidence: the 5% threshold"

    In a simulation with 3% noise on every reading (1000 analyses of a fan saturating at PWM 150, 75 of them
    `fullRange`), 3 runs got the message (with a single top sample compared to the fastest one and 2%: 17 of 200).

### Messages and `fan2go fan curve`

Only the two messages about the full range (slows down, implausible top) depend on the rule: the analysis logs them
as warnings only for fans with `maxPwmRule: saturation`, the others use the full range anyway. The warnings about
dropped outliers and "Unable to verify the top of the RPM curve" are logged for every fan.

`fan2go fan curve` applies the rule of the fan too, and shows it in the row "Max PWM Rule". Its row "Measured Max
PWM" is the saturation point of the saved data, also for fans that don't use it, marked "(unverified)" for the
saved saturation rule `unverified`; `fan init` logs it the same way. If the analysis info can't be
loaded (other than missing or corrupt), both the daemon and `fan2go fan curve` use the full range.

## Design decisions

### `maxPwm` is the full range, the saturation point is opt-in

**Decision**: Without a configured `maxPwm`, a fan uses the full range: `maxPwm` is 255, so curve value
255 (100%) is full speed, like in 0.14-0.16. The per-fan key `maxPwmRule: saturation` makes `maxPwm` the saturation
point instead: the lowest target value whose RPM is at least 98% of the peak RPM of the curve, raised to the first
output level that reaches it (see [Deriving `maxPwm`](#deriving-maxpwm-with-maxpwmrule-saturation)). `maxPwmRule: fullRange` is the default. A configured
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
255 on the cleaned-up curve. The ratio of the saturation point was chosen with a simulation (see the evidence
below).

??? note "Evidence: the simulation of the 98% ratio"

    The simulation ran the full analysis (`RunInitializationSequence` with median of 3 samples, interpolation,
    monotonic fill and Kalman smoothing), 30 runs per fan model and tach noise of 1% and 3%. The continuous models were simulated again with the outlier filter and the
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

**Who benefits**: Everybody: curve value 100% means full speed, as before 1.0.0, and the fail-safe speed is the
configured `maxPwm` or full speed, independent of the measurement. Fans that saturate early can use the whole curve range for speed changes with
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
3. **Fallback**: the analysis saves the saturation rule `fullRange` (the fan uses the full range, see
   [When the analysis saves `fullRange`](#when-the-analysis-saves-fullrange)) if the top of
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

In a simulation, no run with both the filter and the verification got a `maxPwm` more than 8 values too low (see
the evidence below).

??? note "Evidence: the simulation of bad readings"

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
noise, `maxPwm` of saturating fans is higher than without the verification (see the evidence of the 98% ratio).

The protection has limits. A bad reading below the verified range that stays below 98% of the RPM at `maxPwm` is
not measured again; it can only move `maxPwm` as far as the Kalman smoothing does. The verification doesn't help if
the bad readings repeat for longer than its readings are apart (2 s, or the measured readback delay), or if two of
its three readings at a value are bad. The filter misses a bad point only if more than half of all samples above
it are bad and two of the next three above it are bad too.

## Configuration

| Key | Default | Used for |
|---|---|---|
| `maxPwmRule` | `fullRange` | `saturation` uses the saturation point as `maxPwm` and verifies the curve top during the analysis |
| `maxPwm` | full range | overrides the derived value and `maxPwmRule`; validation warns if both are set |

## Known limitations and open questions

- With `maxPwmRule: saturation`, the saturation point cuts off the top 2% of the speed of fans that don't saturate.
  The 98% ratio is hard-coded.
- With `maxPwmRule: saturation`, data analyzed by an analysis without the key whose curve top needed verification
  (`unverified`) uses the full range until `fan init`. Data analyzed by 0.16 or older keeps the rule of those
  versions (the highest target value with 95% of the peak RPM), which gives the full range for the monotonic curves
  they saved; if the saturation point would be more than 8 values lower, the start of the fan controller says so and
  recommends `fan init`.
- The verification of the curve top makes the analysis of a fan with `maxPwmRule: saturation` that saturates early
  longer (roughly 1 minute). Its constants (3 readings, 2 s apart, 4 rounds, the threshold of 8 values) are
  hard-coded.
- With `maxPwmRule: saturation`, a fan that gets slower at high PWM values uses the full range until `maxPwm` is set
  in the fan config. The analysis only says why if the fan slows down by more than 5%; with heavy tach noise, it
  rarely says so for a fan that doesn't.
- A fan whose output is quantized but whose readback isn't gets an identity `pwmMap`, and with `maxPwmRule:
  saturation` its saturation point can be inside its second highest level. Set `maxPwm` (and a `pwmMap`) for such a
  fan.
