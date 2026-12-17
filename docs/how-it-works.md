# How fan2go works

This page explains what fan2go does with your fans, from reading a sensor to writing a PWM value, and which config
key changes each step. For installation and configuration, see [Getting started](getting-started/install.md). The
[design documents](development/index.md) go into more detail; each section links to the matching one.

## From sensor to PWM value

Every fan goes through the same chain:

```text
sensor reading                 every tempSensorPollingRate
  -> moving average            tempRollingWindowSize
  -> curve                     the fan's curve turns the average into a curve value 0..255
  -> control algorithm         direct (default) or pid, every fanController.adjustmentTickRate
  -> scaled to minPwm..maxPwm  curve value 0 stays PWM 0, unless neverStop
  -> kick start, stall checks  only around standstill
  -> pwmMap                    translates the PWM value into the value written
  -> written to the fan
```

The scaling takes the value that the control algorithm passes on and spreads the curve values 1..255 over the fan's
range:

```text
PWM value = minPwm + round((curve value - 1) / 254 * (maxPwm - minPwm))
```

Without a configured `minPwm`, the [fan analysis](#initialization) measures it: the lowest PWM value that keeps the fan
spinning. Without a configured `maxPwm`, it is 255, or the saturation point with `maxPwmRule: saturation` (see
[maxPwm](#maxpwm)). `fan2go fan --id <id> curve` shows the values in use ("Min PWM", "Max PWM").

Curve value 0 gives PWM 0, so the fan stops. With `neverStop: true` it gives `minPwm` instead. For a fan with
`minPwm: 30` and `maxPwm: 200`:

| Curve value | PWM value |
|---|---|
| 0 | 0 (30 with `neverStop: true`) |
| 1 | 30 |
| 128 | 30 + round(127 / 254 × 170) = 115 |
| 255 | 200 |

The `pwmMap` then translates 115 into the value fan2go writes; for most fans that is 115 as well. With
`useUnscaledCurveValues: true`, the curve value is used as the PWM value without scaling and without `maxPwm`. Only
0 stops the fan; values from 1 up to `minPwm` become `minPwm`.

The polling rates, the window sizes and the cycle rate are global options; their defaults are in
[Global options](configuration/index.md#global-options).

## Find your symptom

| What you see | Where to look |
|---|---|
| The fan pulses or spins up briefly when it should start | [Kick start from standstill](#kick-start-from-standstill) |
| The fan gets faster on its own, or fan2go hands it back after a stall | [Stalled fans](#stalled-fans) |
| A `neverStop` fan stops anyway | [Fans that must never stop](#fans-that-must-never-stop), [Sensor failures](#sensor-failures) |
| The BIOS took over the fan | [Sensor failures](#sensor-failures), [Stalled fans](#stalled-fans), [Cycle](#cycle) (failed writes) |
| The fan runs at full speed | [Sensor failures](#sensor-failures), [Stalled fans](#stalled-fans) |
| The fan reacts slowly or lags behind the temperature | [Monitoring](#monitoring), [Direct Control Algorithm](#direct-control-algorithm) |
| The fan changes its speed too often | [Direct Control Algorithm](#direct-control-algorithm) |
| The fans stopped at the first start, or after `fan init` | [Initialization](#initialization), [Fans that must never stop](#fans-that-must-never-stop) |
| The fan reaches full speed at a low curve value, or never does | [maxPwm](#maxpwm) |
| A warning that another program changed the PWM value | [Slow drivers and fans](#slow-drivers-and-fans) |
| fan2go doesn't touch a fan for a while after boot | [Sensor failures](#sensor-failures) (`sensorWaitTimeout`) |
| A fan or sensor is missing | [Device detection](#device-detection) |

## Monitoring

fan2go reads temperature sensors every `tempSensorPollingRate` and fan RPM every `rpmPollingRate`, and smooths both
with an exponential moving average. Each reading moves the average by `1/n` of the difference, with `n` set by
`tempRollingWindowSize` or `rpmRollingWindowSize`. Despite the names, these aren't windows: older readings still count,
just less and less. Curves and controllers use the average. Failed readings don't change it.

A larger `n` is smoother but slower: after a jump, the average covers about two thirds of it after `n` readings.
More: [Sensors (design)](development/sensors.md#exponential-moving-average-with-a-window-size-parameter).

### Stalled fans

A fan counts as stalled when its RPM average stays below 50 while the PWM target doesn't change. What fan2go does
depends on the fan:

- **`neverStop` with a working RPM sensor** (fan2go has seen at least 50 RPM, in the analysis data or since it took
  control): fan2go raises the fan's minimum PWM by 1 (not saved), waits 3 `rpmPollingRate` periods, and repeats. If
  the fan still doesn't spin at the [fail-safe speed](#maxpwm), fan2go gives up and restores
  the state the fan had before. A broken tach signal on a spinning fan ends the same way, so check the tach, set
  [`rpmSensor: false`](configuration/fans.md#broken-rpm-signal), or turn off `neverStop` for that fan.
- **`neverStop` with an RPM sensor that hasn't been seen working**: a fan reading 0 RPM may just have no tach signal.
  fan2go runs it at the fail-safe speed once, for the kick timeout or until it reads as spinning. If it still reads
  0, fan2go warns and leaves the minimum PWM alone until the next restart or reload. With `kickStart.mode: off` there
  is no such burst: the minimum PWM goes up step by step, so a fan without a tach signal ends at the fail-safe speed
  and is handed back.
- **Without `neverStop`**: a fan whose RPM sensor has been seen working and that doesn't spin, although fan2go set at
  least its `minPwm`, gets one warning and one notification. fan2go doesn't change its speed and logs when it spins
  again. Usually `minPwm` is below what the fan needs to start and the kick start is off or failing: raise `minPwm`
  or set `neverStop: true`. If the firmware stops the fan on purpose, turn the check off with
  `sanityCheck.fanStalled.enabled: false`.

Each stall counts once in `fan2go_controller_stalls_total` (see [Metrics](reference/metrics.md)). More:
[Fan controller](development/fan-controller-stalls.md#neverstop-stall-detection).

## Fan Controllers

Each fan has a controller. The fan's curve gives the target, the control algorithm turns the target into the next PWM
value, and the controller writes it, within `minPwm`, `maxPwm` and `neverStop`.

### Cycle

One cycle is one run of the control loop, every `fanController.adjustmentTickRate`. At the start of a cycle, fan2go
evaluates every curve once, including curves no fan uses, so the API shows their values too. Fans that share a curve
see the same value, and a `pid` curve advances once per cycle however many fans use it. Then each controller:

1. takes its curve's value as the target,
2. runs the control algorithm,
3. applies `minPwm`, `maxPwm` and `neverStop`,
4. writes the PWM value,
5. checks whether another program changed the PWM value.

```yaml
fanController:
  adjustmentTickRate: 200ms
```

The top-level `controllerAdjustmentTickRate` was removed in 1.0.0. fan2go refuses to start with it and prints the
replacement.

If a write fails, fan2go tries again in the next cycle. If writes keep failing for 10 seconds, it hands the fan back
like on exit and notifies you. Typical causes are an unloaded driver, missing permissions, or a device that is gone.
Restart fan2go or reload the config to control the fan again. While a fan runs at the [fail-safe speed](#maxpwm) because
of a sensor failure, failed writes are only logged.

### Direct Control Algorithm

The default. It passes the curve value on, optionally smoothed. Fans without a `controlAlgorithm` use it with
`timeConstant: 2s` and `deadband: 1%`.

```yaml
fans:
  - id: some_fan
    ...
    # no smoothing at all
    controlAlgorithm: direct
```

```yaml
fans:
  - id: some_fan
    ...
    controlAlgorithm:
      direct:
        # Low-pass filter: after a change, the fan covers about 63% of it within this time,
        # and 99% within 5 times this time. A unit is required. Default: 0 (off)
        timeConstant: 2s
        # Maximum increase per second, in curve units (0..255) or percent ("10%" = 25.5). Default: 0 (no limit)
        rampUp: 10%
        # Maximum decrease per second. Default: 0 (no limit)
        rampDown: 2%
        # Ignore changes smaller than this. Off (0), full speed (255), and starting or stopping
        # the fan always go through. Default: 0 (off)
        deadband: 1%
```

All options are based on time, so they don't depend on the cycle rate. Values are curve units, before the scaling to
`minPwm`..`maxPwm`. `controlAlgorithm: direct` without options means no smoothing; an empty `direct:` key is rejected.

Starting points for `timeConstant` (with `deadband: 1%`):

| Setup | `timeConstant` |
|---|---|
| Laptop | `1s` (small heatsinks heat up fast) |
| Desktop CPU with an air cooler | `2s` to `3s` |
| GPU | `2s` |
| Water cooling | `5s` to `10s`, and use the coolant temperature as the curve's sensor |

To speed up fast but slow down gently, add `rampDown` (`2%`: full speed to off in 50 seconds).

`maxPwmChangePerCycle` was removed in 1.0.0 because it depended on the cycle rate. fan2go refuses to start with it and
prints the replacement: divide by the cycle rate in seconds, so `10` at `200ms` becomes `rampUp: 50` and
`rampDown: 50`.

### PID Control Algorithm

The default before 1.0.0. Set `controlAlgorithm: pid` to keep it. It doesn't measure the fan: it compares the curve
value with its own last output, so it works as a low-pass filter on the curve value. To control a temperature with
real feedback, use a [PID curve](configuration/curves.md#pid) instead.

```yaml
fans:
  - id: some_fan
    ...
    controlAlgorithm:
      pid:
        p: 0.05   # defaults
        i: 0.4
        d: 0.01
```

With the defaults and a `200ms` cycle, the output follows a change within a few seconds, without overshoot. Higher
`i` is faster; `p` and `d` matter little. The values depend on the cycle rate: at slow cycle rates the defaults
overshoot, so lower `i` if you raise `adjustmentTickRate`. The response times and limits are in
[Control algorithms](development/control-algorithms.md#pid-behaviour-with-the-default-values-and-its-dependence-on-the-cycle-rate).

fan2go checks the values when it loads the config:

- Omitted values take their defaults (before 1.0.0 they were 0). Set a value to `0` to turn its term off.
- `i` must be above 0.
- Values that make the loop oscillate at the configured cycle rate are rejected. The limits for the defaults are in
  [Control algorithms](development/control-algorithms.md#validation-computes-the-stability-of-the-pid-algorithm).
- fan2go warns about more than 1% overshoot. If `adjustmentTickRate` is shorter than `1s`, it also warns about values
  that would be unstable at `1s`, because slow `cmd` fans run the loop that slowly.

The `controlLoop` setting was removed in 1.0.0. fan2go refuses to start with it and prints the `controlAlgorithm`
block that replaces it. Its omitted values were 0, so write all three, with `i` above 0.

The first cycle after a start or reload applies the curve value directly, and the loop starts as if it had settled
there. After a pause (e.g. a sensor failure), it doesn't try to catch up all at once. More:
[Control algorithms](development/control-algorithms.md).

## Fans that must never stop

With `neverStop: true`, fan2go never sets the fan below its `minPwm`, even at curve value 0. Like every `minPwm`, it
is a value before the `pwmMap`.

- **hwmon and nvidia fans** get `minPwm` from the analysis, or from a configured `minPwm` or `startPwm`. A fan without
  an RPM sensor and without these values has no `minPwm` above 0, so configure one.
- **File and cmd fans** aren't analyzed. Their `minPwm` is the configured `minPwm`, else `startPwm`, else 0. If that
  ends up as raw PWM 0, config validation rejects the fan. Set `minPwm` to the lowest value that keeps the fan
  spinning, or use a `pwmMap` that maps 0 to such a value (e.g. `linear: {0: 40, 255: 255}`).

**The analysis of a hwmon or nvidia fan with an RPM sensor stops the fan**, even with `neverStop: true`, because
measuring the RPM curve needs it. That happens on the first start, and again when the saved curve is lost, when the
fan gained an RPM sensor, or when its [hardware quirks](#known-hardware-quirks) changed and no usable data is left.
`minPwm`, `startPwm` and `neverStop` don't limit the analysis.

To keep a pump or similar running during the analysis, configure a `setPwmToGetPwmMap` (e.g. `identity`) and a
`pwmMap` whose lowest value keeps it spinning (e.g. `linear: {0: 80, 255: 255}`). The analysis, like the controller
afterwards, only writes values from the `pwmMap`. Or stop the daemon and run `fan2go fan --id <id> init` while you
watch the temperatures.

Outside of an analysis, fan2go never sweeps a `neverStop` fan. If such a fan has no measured `setPwmToGetPwmMap`,
fan2go assumes a 1:1 map and warns on every start until it is measured (by `fan init`, or set it in the config). A
hwmon fan with an RPM sensor whose saved map was lost stops with an error instead.

## Kick start from standstill

A fan needs more power to start than to keep spinning. When fan2go sets a value that should start a stopped fan, it
watches the RPM for a few seconds. If the fan doesn't move, fan2go gives it a higher PWM value (a kick) until it spins,
then drops to the target. Fans that already spin, or targets high enough to start the fan anyway, get no kick. fan2go
needs two readings to decide, because some chips return a wrong value now and then, and some drivers update the RPM
only every second or two.

If the fan stops again right after a kick, the target is too low to keep it spinning. fan2go kicks once more, slightly
higher. If the fan stops again, it warns that `minPwm` is too low and stops kicking at that target until the next
restart or reload.

With `kickStart.mode: auto` (the default), the kick uses, in this order: `kickStart.pwm`, a configured `startPwm`
above `minPwm`, or the start value measured by the analysis plus a small margin. If a kick doesn't work within a few
seconds, fan2go raises it a step, up to the fail-safe speed, and keeps the higher value until the next restart or
reload. If even the fail-safe speed fails, it warns and stops kicking that fan. For cmd or file fans whose RPM updates
slowly, set `rpmPollingRate` to at least that interval.

Fans analyzed by an older fan2go have no measured start value. They try the target first, and only get a kick if that
fails. Run `fan init` to measure the value.

A fan without a working RPM sensor only gets a kick with an explicit value: `kickStart.pwm`, or with `mode: auto` a
configured `startPwm` above `minPwm`. It gets the kick for `kickStart.duration` every time it should start, including
when fan2go starts or reloads. Use `mode: off` for pumps and anything else that must never get a burst. The timing
and the size of the steps: [Fan controller](development/fan-controller-stalls.md#kick-start-from-standstill).

## Sensor failures

Curves don't read sensors; they use the values the sensor monitors recorded. A failed reading leaves the value
unchanged. Only the first failure in a row and the recovery are logged.

A sensor value is **stale** when its last good reading is older than `sensorStaleTimeout`, or when it was never read.
A curve with a stale sensor can't be evaluated, and neither can a `function` curve that uses such a curve.

While a fan's curve can't be evaluated, fan2go applies its `onSensorFailure` setting:

- `restore` (default): hand the fan back like on exit, usually to the BIOS. If that would leave the fan at a fixed
  manual PWM value, fan2go uses `max` instead. That is the case if its original mode was manual, it is a file or cmd
  fan, `controlMode.onExit` is `none` or only sets a `speed`, or writing the mode fails.
- `max`: set the fan to the [fail-safe speed](#maxpwm).

With `restore`, the BIOS curve usually follows the CPU temperature only, so a case fan cooling the GPU may stay slow
while the GPU sensor is gone. A `neverStop` fan may stop if the BIOS stops it. If you want full speed whenever a sensor
fails, use `onSensorFailure: max`.

fan2go keeps trying every cycle. After `restore`, it takes control again once the curve has worked for twice
`sensorStaleTimeout` in a row, so a flaky sensor doesn't flip the fan back and forth. After `max`, the control
algorithm starts from full speed and comes down gradually. Entering and leaving the failure state is logged and
notified once each.

At startup and after a reload, a controller whose curve can't be evaluated yet waits up to
`fanController.sensorWaitTimeout` (`0` turns it off) without touching the fan, e.g. for a hwmon device that appears
late during boot. fan2go keeps looking for missing hwmon devices and picks them up when they appear.

The config is rejected if a polling rate, `sensorStaleTimeout` or `fanController.adjustmentTickRate` isn't above 0, if
a rolling window size is below 1, or if `sensorStaleTimeout` isn't longer than `tempSensorPollingRate`. fan2go warns if
it is shorter than twice `tempSensorPollingRate`. More: [Sensors (design)](development/sensors.md),
[Fan controller](development/fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request).

## Initialization

The first time fan2go sees a fan, it measures how the fan responds to PWM values.

First, fan2go writes every PWM value from 0 to 255 and records what the fan reports back (`setPwmToGetPwmMap`). It
skips this if the map is configured, if a [known hardware quirk](#known-hardware-quirks) gives the driver's formula, or
if the PWM value can't be read. A `neverStop` fan is only swept as part of an analysis (see
[Fans that must never stop](#fans-that-must-never-stop)). File and cmd fans get this step, but no analysis.

Then it measures the RPM curve, at a few PWM values instead of all 256:

1. It searches for the lowest PWM value that keeps the fan spinning (`minPwm`). With `kickStart.mode: auto` (the
   default), it also measures the PWM value that starts the fan from standstill (for the
   [kick start](#kick-start-from-standstill)) and how fast the fan and its RPM sensor react.
2. It scans the upper range for the highest useful PWM value (`maxPwm`).
3. It measures a few points in between.
4. It cleans up the data: filtering, interpolation, and making the curve rise monotonically.

This takes about 1.5 minutes per fan. Measuring the start value for the kick start can add up to 2 minutes for a
large fan that coasts for a long time, and checking the curve top for [`maxPwmRule: saturation`](#maxpwm) adds about
a minute for a fan that saturates early. Slow drivers take longer. `analysis.settleTimeout`, `analysis.sampleCount`,
`analysis.sampleDelay` and `fanResponseDelay` change the timing. All fans are analyzed at the same time unless you set
`runFanInitializationInParallel: false`. Then the others wait; fans with saved data usually start right away.

The results go into the database at `dbPath`, so each fan is analyzed only once. If a fan's saved data is corrupt,
fan2go deletes it and analyzes the fan again. If the database itself can't be read (e.g. another process holds the
lock for more than a minute), the fan's controller stops with an error. If it had already changed the fan's settings,
it hands the fan back as configured in `controlMode.onExit`.

A newer fan2go reads the database of an older one. After a downgrade to a version that doesn't know the database
format, fan2go refuses to start (exit code 78) and leaves the database alone. Install the newer version again, or move
the database away (`sudo mv /var/lib/fan2go/fan2go.db{,.bak}`) to analyze all fans again.

### Re-running the analysis

- `fan2go fan --id <id> init` analyzes one fan again and hands it back afterwards (see `controlMode.onExit`). The
  saved data is replaced only if the analysis succeeds.
- `fan2go fan --id <id> reset` deletes the saved data, so the daemon analyzes the fan on its next start. If fan2go
  didn't hand the fan back the last time (killed, crashed, or the restore failed), `reset` does that first, and
  deletes the saved state even if that fails. This also works for a fan that is no longer configured or whose device
  is gone, e.g. to stop the warning about a saved state that can't be restored.

Stop the daemon first (`sudo systemctl stop fan2go`) and start it again afterwards. `fan init`, `fan reset`,
`fan speed` and `fan mode` refuse to run while the daemon uses the same database, and the daemon won't start while
one of them runs. fan2go holds an advisory lock on `<dbPath>.lock` for this, which the system releases when the
process exits, even if it was killed.

### maxPwm

Without a configured `maxPwm`, the fan uses its full range: curve value 255 is PWM 255. With
`maxPwmRule: saturation`, `maxPwm` is the lowest PWM value at which the fan reaches 98% of its peak RPM, so a fan that
is at full speed at PWM 150 spreads the whole curve over `minPwm` to 150. The analysis measures the top of the curve a
second time, so that a single bad reading doesn't decide `maxPwm`.

Some fans don't use their saturation point, even with this rule. fan2go logs on every start which `maxPwm`
it uses and why:

- If the analysis can't find a saturation point it trusts, the fan keeps the full range, and fan2go logs `Derived
  maxPwm 255: the full range, the analysis found no lower one it could rely on`. Running `fan init` again may find
  one; otherwise set `maxPwm` yourself.
- Fans analyzed by fan2go 0.16 or older keep the rule of those versions: `maxPwm` is the highest PWM value with 95% of
  the peak RPM. For their saved curves, that is the full range. If the saturation point is clearly lower, fan2go says
  so and recommends `fan init`.
- Fans analyzed without `maxPwmRule: saturation` keep the full range if their curve top would have needed a second
  measurement, until you run `fan init`.

`fan2go fan --id <id> curve` shows the rule ("Max PWM Rule") and the measured saturation point ("Measured Max PWM").
More: [Fan analysis](development/max-pwm.md#the-saved-saturation-rule-of-the-curve).

The **fail-safe speed** is the configured `maxPwm`, or 255, never a `maxPwm` derived by the analysis. fan2go uses it
with `onSensorFailure: max`, for a `neverStop` fan that doesn't spin, and as the highest kick.

### Slow drivers and fans

Some drivers report a newly written PWM value only after a while, e.g. older versions of the out-of-tree `nct6687`
driver. fan2go measures this delay during the analysis and doesn't mistake the old value for a change by another
program (see [Fan analysis](development/fan-analysis.md#measure-the-readback-delay)). Fans analyzed by an older
version have no measured delay until you run `fan init`. `pwmSetDelay` sets a minimum wait after each write.

If the analysis of a fan fails, the fan may need more time to react. Raise `fanResponseDelay` in the config, or pass
`--fan-response-delay <delay>` to `fan init`.

More: [Fan analysis](development/fan-analysis.md).

## Device detection

fan2go uses libsensors (lm-sensors) to find hwmon chips, sensors and fans. It loads `libsensors.so.5`,
`libsensors.so.4` or `libsensors.so` at runtime instead of linking it, so one binary works on all distributions.
Because libsensors reads `/etc/sensors3.conf`, its `ignore` statements hide sensors and fans from fan2go, and its
`compute` statements apply to the min and max values read during detection. Files in `/etc/sensors.d` are not read.
Sensor, fan and PWM values are read and written in sysfs directly.

Without libsensors, or if `/etc/sensors3.conf` can't be read, fan2go logs a warning and scans `/sys/class/hwmon`
itself, the same way libsensors 3.6.2 does. Everything works, except that `/etc/sensors3.conf` doesn't apply.

A fan's `index` counts only the inputs that are not ignored, so an `ignore` statement can change it. `channel` isn't
affected. Run `fan2go detect` to see what fan2go found. Details: [Sensors (design)](development/sensors.md).

## Known hardware quirks

For a few devices, fan2go knows from the kernel docs and driver sources how the driver behaves, and handles it
automatically, e.g. the formula that gives the `setPwmToGetPwmMap`. Applied entries are logged at startup and listed
in the `Quirks` column of `fan2go detect`. The devices, what each entry does, how it interacts with your config, and
recipes for devices without an entry: [Known hardware quirks](reference/hardware-quirks.md).
