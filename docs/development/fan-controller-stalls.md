# Stall detection and kick start

A fan can stop although fan2go writes a PWM value that should keep it spinning: it is broken or blocked, its
`minPwm` is too low, or it needs more to start from standstill than to keep turning. The
[fan controller](fan-controller.md) watches the RPM of fans with an RPM sensor and reacts in three ways:

- `neverStop` fans get a higher floor until they spin ([`neverStop` stall detection](#neverstop-stall-detection)).
- Other fans are reported once ([Stall check for fans without `neverStop`](#stall-check-for-fans-without-neverstop)).
- Every start from standstill is supervised, and a fan that doesn't start gets a kick
  ([Kick start from standstill](#kick-start-from-standstill)).

All three use the RPM average of the [RPM monitor](#rpm-monitoring-with-an-exponential-moving-average) and the 50 RPM
threshold of `fans.IsRpmLikelySpinning` (`rpmNoiseThreshold` in `internal/fans/common.go`). The terms (target value,
fail-safe speed, kick, credible tach) are explained in the [glossary](fan-controller.md#glossary).

## Design decisions

### RPM monitoring with an exponential moving average

**Decision**: The RPM monitor goroutine (only for fans with an RPM sensor) reads the RPM every `rpmPollingRate` and
updates `fan.SetRpmAvg` with an exponential moving average, α = 1/`rpmRollingWindowSize`. The first successful
reading seeds the average, a failed reading leaves it unchanged, and once the average is within 0.5 of the reading,
it takes the reading's value exactly (`util.UpdateExponentialMovingAvg`). `rpmAvgSeeded` stays false until the
first successful reading; the stall checks don't use the average before that.

Like the sensor monitor ([sensors.md](sensors.md)), it logs only the first failed reading of a series and the
recovery (with the number of failed readings), not every poll (`rpmReadFailures`).

**Why**: Raw tach readings are noisy. Seeding avoids an average that starts at 0 and causes a spurious stall at
startup. Snapping to the input fixes averages that stayed just below a constant input forever (#547).

**Who benefits**: `neverStop` users; users of the RPM values in the statistics and REST API.

**Trade-offs**: `rpmRollingWindowSize` is not a window, despite its name. A tach that fails for a long time is only
visible in the first log line; there is no metric for failed RPM reads yet.

### `neverStop` stall detection

**Decision**: For a fan with `neverStop: true` and an RPM sensor, the update loop treats the fan as stalled when
its RPM average is below 50 RPM (`fans.IsRpmLikelySpinning`) while the target is unchanged since the last update
and the average has been seeded. It then raises `minPwmOffset` by 1 and the target by 1.

- After the first update and after each raise, the fan gets 3 `rpmPollingRate` periods to react
  (`minPwmIncreaseRpmPollingPeriods`, `hadTimeToReactToPwmFloor`).
- The floor can rise above a saturation point used as `maxPwm`. If the fan is still stalled at the
  [fail-safe speed](fan-controller.md#glossary) (the configured `maxPwm`, else 255), `UpdateFanSpeed` returns
  `ErrFanStalledAtMaxPwm`, and the controller restores the fan and stops.
- The offset is in the statistics (`MinPwmOffset`, `IncreasedMinPwmCount`), but it is not persisted.
- The first detection of a run, or the first since the fan was last seen spinning (RPM average at least 50 RPM),
  counts one stall in `StallCount` (`neverStopStallCounted`, `countNeverStopStall`), whether it raises the offset or
  stops the controller at the fail-safe speed. Further raises during the same stall don't count again. So
  `StallCount` counts the stalls of every fan with an RPM sensor, with and without `neverStop`. Unlike `checkStall`,
  this path counts regardless of `rpmReadFailing` and `sanityCheck.fanStalled.enabled`: it counts exactly when it
  raises the offset or stops the controller.
- Without an RPM sensor, `neverStop` only sets the PWM floor, and fan2go logs a warning at startup.
- A fan that stands still when the controller starts is kicked first (see
  [Kick start from standstill](#kick-start-from-standstill)). The detection is paused during the kick and gives the
  fan its reaction period after it, so the offset is only raised if the kicks didn't start the fan.

Like `checkStall` and the kick start, the raise requires a [credible tach](fan-controller.md#glossary). A fan that
reads 0 RPM at its floor while its tach hasn't been seen working may be stopped, or may have no tach signal. fan2go
can't tell which, so it probes once per run (`startNeverStopTachProbe`, `continueNeverStopTachProbe`):

- It sets the fail-safe speed (`fans.FailSafeMaxPwm`) for `kickTimeout`, or until the RPM monitor reads the fan
  spinning. The probe lasts at least 4 s, 5 s with the defaults, and longer with a slower `rpmPollingRate` (the tach
  interval is at least `rpmPollingRate`; about 17 s at `5s`).
- If the RPM monitor reads the fan spinning, the tach is credible from then on, the fan gets its floor and its
  reaction period, and the detection above applies.
- If it doesn't, fan2go warns once and doesn't raise the offset or count a stall for this fan (`neverStopNoTach`)
  until the RPM monitor reads the fan spinning. The verdict is kept across an error restart of the controller like
  `kick.disabled`, and reset by a reload.
- A curve failure (`handleCurveFailure`, which may hand the fan back and take it over again) or a kick start
  supervision (`UpdateFanSpeed`) interrupts the probe without a verdict (`abortNeverStopTachProbe`). The fan gets its
  reaction period, and the probe runs again if the fan still reads 0 RPM.
- A third-party PWM change doesn't interrupt it: fan2go writes the probe value again on the next update, and a
  readback that lags behind the jump to the fail-safe speed would otherwise abort every probe.
- After 2 interrupted probes in a run (`maxNeverStopProbeAborts`), fan2go warns and gives the fan the step-by-step
  raise instead (`neverStopProbeGaveUp`), so a repeated interruption can't leave it without a verdict and without a
  raise.
- With `kickStart.mode: off` (e.g. a pump), there is no probe (no burst of a higher PWM value). The offset is raised
  step by step as above, also without a credible tach, so a stopped fan isn't left at a floor that doesn't start it.
  A fan without a tach signal then ends at the fail-safe speed and is handed back, as before.

**Why**: The old check was `avg <= 0`. An exponential moving average never reaches 0 from a positive value, so
the detection never fired for hwmon and nvidia fans, while file and cmd fans reacted to a single 0 reading (#547).
The reaction period replaced a hack (`SetRpmAvg(1)`) that overwrote the measured value, and it keeps a fan that
starts from standstill (zero-RPM mode) from being bumped at every start or reload.

**Who benefits**: Users who rely on `neverStop` to keep a CPU fan or pump spinning.

**Trade-offs**:

- A fan whose tach signal worked and then reports 0 RPM although the fan spins ends up at the fail-safe speed and
  then uncontrolled; fan2go logs a hint to check the tach or disable `neverStop`.
- A fan with a tach that was never seen working gets `kickTimeout` at the fail-safe speed once per run (the probe)
  instead of a ramp to full speed and a hand-back (about 10 minutes with a WARNING per step, then an uncontrolled
  fan). With `kickStart.mode: off`, or after 2 interrupted probes, it still gets the ramp. If the probe reads 0 RPM,
  fan2go can't keep that fan from stopping, like a fan without an RPM sensor.
- Detection is slow on purpose: from 1000 RPM with the defaults it takes 29 s until the average is below 50 RPM,
  plus 3 s per step.
- The check only runs while the target is constant, so a target that alternates between two values (e.g. PID
  jitter) mostly skips it (#547). The default control algorithm (low-pass plus deadband) keeps the target constant
  while the curve value jitters by less than 1 %, so the check runs; a ramp or a low-pass pauses it while the target
  changes.
- The floor `minPwm + minPwmOffset` is applied after the control algorithm, so smoothing can't push a fan below it.
- The step is 1 in the target domain (before the `pwmMap`), so with a coarse `pwmMap` many steps may not change the
  raw value at all.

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
- the tach is [credible](fan-controller.md#glossary) (`tachIsCredible`).

The warning names the RPM, the target, `minPwm` and how long the fan had to react, and suggests what to check.

- It is reported once per stall (`stallReported`) and counted in `StallCount` (metric
  `fan2go_controller_stalls_total`).
- When the RPM average is at least 50 RPM again, fan2go logs the recovery at INFO; the next stall is reported again.
  A target of 0 (or below `minPwm`) in between doesn't end the stall, because fan2go can't see whether the fan
  would spin.
- The check changes neither the PWM value nor the controller state.
- It is paused while the curve fails (`UpdateFanSpeed` returns before it) and starts over on every run (reload): a
  stall that lasts is reported again, and the tach has to be seen working again.

It is configured with `sanityCheck.fanStalled.enabled` per fan (default `true`). Fans with `neverStop` are never
checked here, whatever the config says: their own stall detection (above) raises the PWM and notifies when the fan
stalls at the fail-safe speed, so a fan is never reported by both. Both count their stalls in `StallCount`, once per
stall. Fans without an RPM sensor (`cmd`/`file` fans without an RPM source, NVIDIA fans that can't read the RPM) are
never checked.

**Why**: The only stall check used to be the `neverStop` one. A fan without it could read 0 RPM even at `maxPwm`
while the controller reported `running`, without a log line or notification. Typical causes are a broken or blocked
fan, or a configured `minPwm` below the PWM the fan needs to start (with `kickStart.mode: off`, or a kick that
didn't start the fan).

**Who benefits**: Users without `neverStop` who want to know that a fan stopped working.

**Alternatives considered**:

- Raising the offset like `neverStop`: it would stop the controller at the fail-safe speed, which breaks setups with
  an RPM input that has no tach connected.
- A start kick is a separate feature (see below).
- Only checking the RPM average would report a fan that spins up slowly (e.g. 100 RPM after a start, the average
  needs about 7 polls to reach 50 RPM), so the last reading must show a stopped fan too.

**Trade-offs**:

- A fan that a third party (e.g. the device firmware) stops on purpose while fan2go writes a positive PWM value is
  reported; disable the check for it.
- A tach that worked once and then fails with 0 RPM is reported as a stall.
- Like for `neverStop`, the first report takes a while: from 1000 RPM with the defaults, the average needs 29 s to
  drop below 50 RPM.
- A target that alternates at `minPwm` (e.g. PID jitter) keeps restarting the reaction period, and so does a fan
  whose reported PWM never matches the expected value while `pwmValueChangedByThirdParty` is on.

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
- the fan has a [credible tach](fan-controller.md#glossary). For fans without one, see
  [below](#fans-whose-rpm-cant-be-checked).

The phases of a supervised start:

```mermaid
stateDiagram-v2
    [*] --> kicking: direct reading and last 2 samples<br/>show standstill, kick value known<br/>and above the target
    [*] --> watching: otherwise
    watching --> kicking: 2 samples in a row show standstill (after responseDelay),<br/>or stopped at the target after a kick (once, one step higher)
    watching --> started: 2 samples in a row spinning at the target<br/>(after coastDown + responseDelay)
    watching --> unjudged: no verdict after<br/>coastDown + 2 × watch window
    watching --> tooLowTarget: stopped at the target again
    watching --> startEnded: standstill, mode fixed with<br/>kickStart.pwm not above the target
    watching --> gaveUp: standstill, mode auto and<br/>no kick value above the target
    kicking --> watching: 2 samples in a row spinning<br/>(after the readback delay)
    kicking --> kicking: failed after kickTimeout,<br/>mode auto: one step higher
    kicking --> gaveUp: failed at the fail-safe speed (mode auto)
    kicking --> startEnded: failed with mode fixed
    kicking --> unjudged: samples can't judge it<br/>for 3 × kickTimeout
    started --> [*]
    unjudged --> [*]
    startEnded --> [*]
    gaveUp --> [*]
    tooLowTarget --> [*]
```

`gaveUp` (mode `auto`) disables the kick start of the fan until a reload or restart (`kick.disabled`). `startEnded`
(mode `fixed`) only ends this start (`finishKickStart`): the next start from standstill is supervised and kicked
again. `tooLowTarget` stops the supervision of starts at that target or below for the run.
A target that stops the fan, or a curve failure, ends the supervision from every phase.

How a start is supervised:

- **Kick right away** if a direct RPM reading and the last 2 samples of the RPM monitor all show standstill (below
  50 RPM, `fans.IsRpmLikelySpinning`), and the kick value is above the target and configured or measured. A
  fallback kick value (`kick.levelGuessed`) never kicks right away: the target is always watched first (see below).
  At the first update of a run, the monitor usually has only one sample: the start is watched instead, and a fan
  that stands still when fan2go starts is kicked about 3–6 s later.
- **Otherwise the target is set and watched** (`kickPhaseWatching`). A single reading can be stale (a driver that
  caches the tach value), show a coasting fan, or be garbage (e.g. another program reading the same chip at the same
  time: one reading of all channels was wrong, 57 RPM for a fan at 800 RPM). If 2 samples in a row, taken after the
  fan could react (`responseDelay` after the write), show standstill, the fan is kicked.
    - This also covers a kick value that isn't above the target (e.g. `kickStart.pwm` at `minPwm`): the target is
      tried first, and if it doesn't start the fan, `mode: auto` kicks one step above it.
    - It also covers a fan without a measured breakaway and without an explicit kick value: the fallback kick value
      is a guess, so it is only used once the target didn't start the fan.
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
  configured `minPwm` that is too low).
    - It gets one more kick in this start, one step higher (`mode: fixed`: at the same value). If the fan then keeps
      spinning, `mode: auto` uses that value for later starts.
    - If it stops again, the start ends, and fan2go warns once per run that the target is below what keeps the fan
      spinning (raise `minPwm`, or set `neverStop: true`). Starts at that target or below aren't supervised for the
      rest of the run (`tooLowTarget`, kept across an error restart of the controller, reset by a reload). A higher
      target, e.g. after `minPwm` was raised or the `neverStop` floor rose, is supervised again.
    - Neither counts as a failed kick, raises the kick value by itself, or disables the kick start: a too-low target
      costs at most 2 kicks per run, never an escalation to full speed.
- A kick that didn't start the fan counts as failed after `kickTimeout`, and only if 2 samples in a row show the fan
  standing still and reading the RPM doesn't fail. While the samples can't judge the kick (reading the RPM fails, or
  they disagree), it is held, but at most `3 × kickTimeout`: then the fan gets its target unjudged, like a fan
  without an RPM sensor.
- A target that stops the fan ends the supervision; it doesn't count as failed. A curve failure ends it too, the
  `onSensorFailure` action decides the PWM value then.
- A kick is counted and its timer starts only after the write succeeded. A failed write changes nothing.

**RPM samples**: the RPM monitor stores each new reading as one immutable sample (`rpmSample`: value, time, the
number of samples in a row with the same state, the time of the previous one), so the update loop never mixes the
value of one reading with the time of another.

- A reading other than 0 that repeats the value of the last sample within 3/4 of the tach interval (at least 2.5 s,
  at most 5 s) is not a new sample: a driver that caches the RPM value reports the same sample (also a wrong one)
  again, while the value of a spinning fan changes from one tach update to the next.
- A reading of 0 is always a new sample, so a stopped fan is seen at once, also with a slow tach.
- Samples are judged by the time they were taken, not by their number: a sample taken before the fan could react
  doesn't count. For a standstill verdict, the last sample must be taken after `responseDelay`, the one before after
  `responseDelay - tachInterval`.
- Samples taken between two updates count too (an update loop slower than the RPM monitor).

**Timing** (derived from what the analysis measured, see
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

**The kick value** (before the `pwmMap`):

- `mode: fixed` uses `kickStart.pwm`.
- `mode: auto` uses the first of these that exists:
    1. `kickStart.pwm`;
    2. a configured `startPwm` above `minPwm`. Its documented meaning is "the lowest PWM value at which the fan
       starts from standstill". At or below `minPwm` it can't be a kick, since every spinning target is at least
       `minPwm` (the same rule as for fans without a working RPM sensor);
    3. the breakaway PWM value measured by the analysis plus a margin of 1/32 of the full range (8);
    4. without a measured value (data from an older version, `fan init` not run yet), `startPwm + (max - startPwm) /
       4`. That value is a guess: it is only used after the target didn't start the fan.
- The first kick value of a run is logged at INFO once the fan is kicked.
- Every kick is at most the fail-safe speed (`fans.FailSafeMaxPwm`: the configured `maxPwm`, else full speed). The
  target is written instead of the kick value if it rises above it. On it87 chips that report `pwm_enable` 0 at PWM
  255 (see [hardware-quirks.md](../reference/hardware-quirks.md)), a kick at full speed is not mistaken for a third
  party.

**When a start fails**:

- `mode: auto` raises the kick value by 1/8 of the full range (32; at least to the next value with
  another raw value in the `pwmMap`) and kicks again right away, up to the fail-safe speed. The raised value is
  kept for the rest of the run, so later starts use it at once. After 5 kicks in a row that started the fan at the
  first attempt, a raised value is lowered by half a step again: never below the first value of the run, and never
  to (or within half a step above) a value that failed in this run.
- If even the kick at the fail-safe speed fails, `mode: auto` gives up: it logs a warning and doesn't kick the fan
  again until its config is reloaded or fan2go restarts (this survives the restart of the controller after an error).
  A broken tach would otherwise get a full-speed burst at every start. The fan gets its target, and the stall checks
  take over. The same happens when the target didn't start the fan and no kick value above the target is left
  (the target is at the fail-safe speed already).
- `mode: fixed` doesn't raise `kickStart.pwm`: it logs a warning, ends this start, and the fan gets its target. It
  doesn't give up for the run: the next start from standstill is kicked again. The same happens when the target
  didn't start the fan and `kickStart.pwm` isn't above it (warned once per run).

#### Fans whose RPM can't be checked

A fan without an RPM sensor, or with one that hasn't been seen working, can't show standstill. fan2go assumes
standstill at every start from a stopping target and at the first update of a run.

- With an explicit kick value, the fan is kicked at it for `kickStart.duration` (default 3 s, at least 1 s). Explicit
  means `mode: fixed`, or `mode: auto` with `kickStart.pwm` or a configured `startPwm` above `minPwm`.
- `startPwm` is compared with the `minPwm` that the target is scaled to. Without a configured `minPwm`, a configured
  `startPwm` is also the `minPwm` for every fan type, so it doesn't kick the fan: the target is already at least
  `startPwm`.
- Without an explicit kick value, `mode: auto` doesn't kick the fan and logs that once at INFO, pointing to
  `kickStart.pwm` and `mode: fixed`. That log is skipped if a configured `startPwm` is at or below `minPwm`: such a
  fan needs no kick.

#### Interaction with the other checks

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
one that keeps it spinning. The analysis measures the start boundary while it moves the PWM value up and down, so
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

**Trade-offs**:

- A kick ends after two RPM readings that show the fan spinning, so the fan is briefly faster than its target (1–3 s
  at the kick value).
- A kick that fails costs `kickTimeout` (4–5 s with the defaults) per step: from a measured value that is too low,
  the fan starts a few steps later.
- A start whose first reading isn't clearly standstill is watched first, so a fan that really stands still is kicked
  one response delay later (about 3–6 s).
- Every start is supervised for about `coastDown + responseDelay + 2 × tachInterval` (about 10 s with the
  defaults), at most `coastDown + 2 × watch window` (15 s with the defaults) if the readings don't confirm it; the
  stall checks wait until then.
- Without a measured value, the first kick is a guess: it may be louder than needed, or fail and be raised. And
  since the target is tried first, a fan that needs a kick starts one response delay later at every start (about
  3–6 s), until `fan init` measured the breakaway.
- A fan whose target starts it gets no kick at all, as in 0.16.
- The RPM is read directly once per possible start (a command for cmd fans).
- With `mode: auto`, the analysis takes longer (see [fan-analysis.md](fan-analysis.md#measure-the-breakaway-pwm-value)).

## Constants

Not configurable.

| Constant | Value | Where |
|---|---|---|
| `rpmNoiseThreshold` | 50 RPM, below it a fan counts as standing still (`IsRpmLikelySpinning`) | `internal/fans/common.go` |
| `minPwmIncreaseRpmPollingPeriods` | 3 RPM polling periods to react, for both stall checks | `internal/controller/controller.go` |
| `maxNeverStopProbeAborts` | 2 interrupted tach probes, then the step-by-step raise | `internal/controller/controller.go` |
| `kickStartMarginDivisor` | margin of 1/32 of the full range above the measured breakaway | `internal/controller/kick_start.go` |
| `kickStartStepDivisor` | a failed kick raises the kick value by 1/8 of the full range | `internal/controller/kick_start.go` |
| `kickStartFallbackDivisor` | fallback kick value a quarter of the range above `startPwm` | `internal/controller/kick_start.go` |
| `kickStartStepDownAfter` | lower a raised kick value after 5 kicks in a row that worked at once | `internal/controller/kick_start.go` |
| `kickStartJudgeReadings` | 2 samples in a row for every verdict | `internal/controller/kick_start.go` |
| `minKickStartTimeout` | `kickTimeout` at least 4 s | `internal/controller/kick_start.go` |
| `defaultTachInterval`, `defaultSpinUpDelay` | 1 s and 2 s without measured values | `internal/controller/kick_start.go` |
| `maxKickTimingValue` | measured tach interval and spin-up delay capped at 10 s | `internal/controller/kick_start.go` |
| `defaultCoastDown`, `maxCoastDown` | 5 s without a measured value, capped at 30 s | `internal/controller/kick_start.go` |
| `minSpinningRepeatWindow`, `maxSpinningRepeatWindow` | a repeated reading is the same sample within 2.5–5 s | `internal/controller/kick_start.go` |
| `kickStartGiveUpTimeouts` | a kick that can't be judged ends after 3 kick timeouts | `internal/controller/kick_start.go` |
| `defaultTimedKickDuration` | 3 s, the kick of a fan whose RPM can't be checked | `internal/controller/kick_start.go` |

## Known limitations

- Without config values `minPwm` equals the measured `startPwm` (the start boundary of the analysis, closer to the
  PWM that keeps the fan spinning than to the one that starts it); the PWM that starts the fan is only used for the
  kick start. With `kickStart.mode: off`, a configured `minPwm` below `startPwm` without `neverStop` can leave a fan
  stopped; config validation warns about it, and the stall check reports it at runtime.
- Kick start:
    - The kick PWM value raised at runtime is not persisted: a restart or reload starts from the measured value
      again.
    - A fan that something else stops while fan2go sets a spinning target (e.g. firmware, a third party) is not
      kicked: only a start from a stopping target or the first update of a run is.
    - A fan without a working RPM sensor is only kicked with an explicit value, blindly at every such start
      (including every start or reload of fan2go).
    - A broken tach that reads 0 RPM makes `mode: auto` kick once up to full speed per run, then it stops kicking.
    - A fan without a measured breakaway and without an explicit kick value starts 3–6 s later when it needs a kick
      (the target is tried first).
- `neverStop` with a tach that was never seen working: one probe at the fail-safe speed per run, for `kickTimeout`,
  again if it was interrupted, at most 2 interrupted ones (with `kickStart.mode: off`, or after 2 interruptions: the
  step-by-step raise instead, up to the hand-back). If the tach still reads 0, the floor is never raised: fan2go
  can't keep the fan from stopping, like a fan without an RPM sensor, and warns once.
- A hwmon or nvidia fan with `neverStop`, without an RPM sensor and without a configured `minPwm` or `startPwm`
  has a floor of 0: a curve value of 0 stops it, and nothing notices. Validation can't reject it, because whether
  the fan has an RPM sensor is only known at runtime; fan2go only warns that it can't guarantee `neverStop`. The
  same applies to a configured `minPwm: 0`.
- The `neverStop` stall detection only runs while the target doesn't change between two updates. A fan whose
  target keeps changing (e.g. PID jitter, a ramp) can stand still without a `minPwm` raise, and without being counted
  in `StallCount`.
- `minPwmOffset` is not persisted, and its steps are in the target domain, before the `pwmMap` (see
  [`neverStop` stall detection](#neverstop-stall-detection)).
