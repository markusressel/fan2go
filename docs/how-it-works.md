# How fan2go works

This page explains what fan2go does with your fans, from detecting them to controlling them. For installation
and configuration, see [Getting started](getting-started/install.md). The
[design documents](development/index.md) go into more detail; each section links to the matching one.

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
automatically. Devices are matched by their hwmon name. Applied entries are logged at startup, and `fan2go detect`
lists them in the `Quirks` column.

| Entry          | Devices (hwmon name)                                       | Effect |
|----------------|------------------------------------------------------------|--------|
| `corsaircpro`  | Corsair Commander Pro, Obsidian 1000D (`corsaircpro`)      | `setPwmToGetPwmMap` from the driver formula (1% steps), no set/get sweep at the first start |
| `aquacomputer` | Aquacomputer D5 Next, Octo, Quadro, Aquaero (`d5next`, `octo`, `quadro`, `aquaero`) | set→get map from the driver formula (equal to the identity), no set/get sweep (which takes minutes on these devices) |
| `thinkpad`     | ThinkPad (`thinkpad`)                                      | hint about `thinkpad_acpi fan_control=1`; `config validate` advice for its 8 fan levels |
| `nzxtsmart2`   | NZXT RGB & Fan Controller, Smart Device v2 (`nzxtsmart2`)  | `setPwmToGetPwmMap` from the driver formula (1% steps); hint about fans connected after boot |
| `it87`         | ITE Super I/O chips with the `it87` driver, e.g. IT8665, IT8686, IT8688, IT8689 (`it8665`, ...) | `pwm_enable` 0 with `pwm` 255 counts as manual mode: the driver reports manual mode at full duty as 0 on these chips (all channels, or `pwm4` and above on IT8620/IT8628/IT8732) |

A `setPwmToGetPwmMap` in your config (`identity`, `linear` or `values`) wins over an entry; `autodetect` uses the
entry's formula. To measure the map instead, set `quirks.enabled: false` on the fan.

When a release adds an entry with a readback formula or changes one, fan2go keeps the saved data of the affected fans
and logs a warning on every start that recommends `fan2go fan --id <id> init`. Sources, and recipes for devices
without an entry (e.g. Dell laptops, AMD GPUs): [Known hardware quirks](reference/hardware-quirks.md).

## Initialization

The first time fan2go sees a fan, it measures how the fan responds to PWM values. It doesn't step through all 256
values:

1. It searches for the lowest PWM value that keeps the fan spinning (`startPwm`). With `kickStart.mode: auto` (the
   default), it also measures the PWM value that starts the fan from standstill (for the
   [kick start](#kick-start-from-standstill)) and how fast the fan and its RPM sensor react. That takes 5 to 15
   seconds for a fan that starts easily, and up to about 2 minutes for a large fan that coasts for a long time.
2. It scans the upper range for the highest useful PWM value (`maxPwm`).
3. It measures a few points in between.
4. It cleans up the data: filtering, interpolation, and making the curve rise monotonically.

Expect about 1.5 to 5 minutes per fan, longer for slow fans or slow drivers. `analysis.settleTimeout`,
`analysis.sampleCount`, `analysis.sampleDelay` and `fanResponseDelay` change the timing. All fans are analyzed at the
same time unless you set `runFanInitializationInParallel: false`. Then the others wait; fans with saved data usually
start right away.

Before that, fan2go writes every value from 0 to 255 and records what the fan reports back (`setPwmToGetPwmMap`).
It skips this if the map is configured or the PWM value can't be read. File and cmd fans get this step too, but no
analysis.

The results go into the database at `dbPath`, so each fan is analyzed only once. If a fan's saved data is corrupt,
fan2go deletes it and analyzes the fan again. If the database itself can't be read (e.g. another process holds the
lock for more than a minute), the fan's controller stops with an error. If it had already changed the fan's settings, it
hands the fan back as configured in `controlMode.onExit`.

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
is at full speed at PWM 150 spreads the whole curve over 0 to 150. To be sure, the analysis measures the top of the
curve a second time (about a minute for a fan that saturates early).

If the analysis can't find a saturation point it trusts, the fan keeps the full range, and fan2go logs `Derived maxPwm
255: the full range, the analysis found no lower one it could rely on`. Running `fan init` again may find one;
otherwise set `maxPwm` yourself. Fans analyzed by fan2go 0.16 or older, or without `maxPwmRule: saturation` and with
an unverified curve top, keep the full range until you run `fan init`; fan2go logs on every start whether that would
change it. `fan2go fan --id <id> curve` shows the rule ("Max PWM Rule") and the measured saturation point ("Measured
Max PWM").

Fail-safe speed (`onSensorFailure: max`, a `neverStop` fan that doesn't spin) is the configured `maxPwm`, or 255.

### Slow drivers and fans

Some drivers report a newly written PWM value only after a while (older versions of the out-of-tree `nct6687` driver
take up to a second). fan2go measures this delay during the analysis, up to 2 seconds, and doesn't mistake the old
value for a change by another program. Fans analyzed by an older version have no measured delay until you run
`fan init`. `pwmSetDelay` sets a minimum wait after each write.

If the analysis of a fan fails, the fan may need more time to react. Raise `fanResponseDelay` in the config, or pass
`--fan-response-delay <delay>` to `fan init`. The default is `2s`; like every duration it needs a unit, e.g. `500ms` (see [Durations](configuration/index.md#durations)).

More: [Fan analysis](development/fan-analysis.md).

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

## Monitoring

fan2go reads temperature sensors every `tempSensorPollingRate` and fan RPM every `rpmPollingRate`, and smooths both
with an exponential moving average. Each reading moves the average by `1/n` of the difference, with `n` set by
`tempRollingWindowSize` or `rpmRollingWindowSize`. Despite the names, these aren't windows: older readings still count,
just less and less. Curves and controllers use the average.

A larger `n` is smoother but slower. After a jump, the average covers about two thirds of it after `n` readings and
95% after `3n`. With `rpmPollingRate: 1s` and `rpmRollingWindowSize: 10`, a drop from 1000 to 0 RPM takes 29 seconds
to get below 50. Once the average is within 0.5 of the reading, it takes the reading exactly. Failed readings don't
change it.

### Stalled fans

For a `neverStop` fan with an RPM sensor, fan2go counts the fan as stalled when its RPM average stays below 50 while
the PWM target doesn't change. It then raises the fan's minimum PWM by 1 (not saved), waits 3 `rpmPollingRate`
periods, and repeats. If the fan still doesn't spin at its `maxPwm`, fan2go gives up and restores the state the fan had
before. A broken tach signal on a spinning fan ends the same way, so check the tach, or turn off `neverStop` for that
fan. Each stall counts once in `fan2go_controller_stalls_total` (see [Metrics](reference/metrics.md)).

fan2go only does this once it has seen the RPM sensor work (at least 50 RPM, in the analysis data or since it took
control). Before that, a fan reading 0 RPM may just have no tach signal. fan2go then runs it at `maxPwm` once, for the
kick timeout (5 s with the defaults) or until it reads as spinning. If it still reads 0, fan2go warns and leaves the
minimum PWM alone until the next restart or reload. With `kickStart.mode: off` there is no such burst, and the minimum
PWM goes up step by step, so a fan without a tach signal ends at `maxPwm` and is handed back.

A fan without `neverStop` whose RPM sensor has been seen working and that doesn't spin although fan2go set at least
its `minPwm` gets one warning and one notification. fan2go doesn't change its speed and logs when it spins again.
Usually `minPwm` is below what the fan needs to start and the kick start is off or failing: raise `minPwm` or set
`neverStop: true`. If the firmware stops the fan on purpose, turn the check off with `sanityCheck.fanStalled.enabled:
false`.

## Kick start from standstill

A fan needs more power to start than to keep spinning. When fan2go sets a value that should start a stopped fan, it
watches the RPM for a few seconds. If the fan doesn't move, fan2go gives it a higher PWM value (a kick) until it spins,
then drops to the target. A successful kick takes 1 to 3 seconds. Fans that already spin, or targets high enough to
start the fan anyway, get no kick. fan2go needs two readings to decide, because some chips return a wrong value now and
then, and some drivers update the RPM only every second or two.

If the fan stops again right after a kick, the target is too low to keep it spinning. fan2go kicks once more, slightly
higher, and if the fan stops again, it warns that `minPwm` is too low and stops kicking at that target until the next
restart or reload.

With `kickStart.mode: auto` (the default), the kick uses, in this order: `kickStart.pwm`, a configured `startPwm`
above `minPwm`, or the start value measured by the analysis plus a small margin. If a kick doesn't work within a few
seconds (at least 4, longer with a slow `rpmPollingRate`), fan2go raises it by 1/8 of the range, up to `maxPwm`, and
keeps the higher value until the next restart or reload. If even `maxPwm` fails, it warns and stops kicking that fan.
For cmd or file fans whose RPM updates slowly, set `rpmPollingRate` to at least that interval.

Fans analyzed by an older fan2go have no measured start value. They try the target first, and only get a kick
(`startPwm` plus a quarter of the range) if that fails. Run `fan init` to measure the value.

A fan without a working RPM sensor only gets a kick with an explicit value: `kickStart.pwm`, or with `mode: auto` a
configured `startPwm` above `minPwm`. It gets the kick for `kickStart.duration` (default 3 s) every time it should
start, including when fan2go starts or reloads. Use `mode: off` for pumps and anything else that must never get a
burst. Details: [Fan controller](development/fan-controller.md#kick-start-from-standstill).

## Sensor failures

Curves don't read sensors; they use the values the sensor monitors recorded. A failed reading leaves the value
unchanged. Only the first failure in a row and the recovery are logged.

A sensor value is **stale** when its last good reading is older than `sensorStaleTimeout` (default: 10 ×
`tempSensorPollingRate`, at least 10 s), or when it was never read. A curve with a stale sensor can't be evaluated,
and neither can a `function` curve that uses such a curve.

While a fan's curve can't be evaluated, fan2go applies its `onSensorFailure` setting:

- `restore` (default): hand the fan back like on exit, usually to the BIOS. If that would leave the fan at a fixed
  manual PWM value (its original mode was manual, it is a file or cmd fan, `controlMode.onExit` is `none` or only sets
  a `speed`, or writing the mode fails), fan2go uses `max` instead.
- `max`: set the fan to its configured `maxPwm`, or 255.

With `restore`, the BIOS curve usually follows the CPU temperature only, so a case fan cooling the GPU may stay slow
while the GPU sensor is gone. A `neverStop` fan may stop if the BIOS stops it. If you want full speed whenever a sensor
fails, use `onSensorFailure: max`.

fan2go keeps trying every cycle. After `restore`, it takes control again once the curve has worked for twice
`sensorStaleTimeout` in a row (20 s by default with a `tempSensorPollingRate` of 1 s or less), so a flaky sensor
doesn't flip the fan back and forth. After `max`, the control algorithm starts from full speed and comes down
gradually. Entering and leaving the failure state is logged and notified once each.

At startup and after a reload, a controller whose curve can't be evaluated yet waits up to
`fanController.sensorWaitTimeout` (default `60s`, `0` turns it off) without touching the fan, e.g. for a hwmon device
that appears late during boot. fan2go keeps looking for missing hwmon devices and picks them up when they appear.

The config is rejected if a polling rate, `sensorStaleTimeout` or `fanController.adjustmentTickRate` isn't above 0, if
a rolling window size is below 1, or if `sensorStaleTimeout` isn't longer than `tempSensorPollingRate`. fan2go warns if
it is shorter than twice `tempSensorPollingRate`. More: [Sensors (design)](development/sensors.md),
[Fan controller](development/fan-controller.md).

## Fan Controllers

Each fan has a controller. The fan's curve gives the target, the control algorithm turns the target into the next PWM
value, and the controller writes it, within `minPwm`, `maxPwm` and `neverStop`.

### Cycle

One cycle is one run of the control loop, every `fanController.adjustmentTickRate` (default `200ms`). At the start of
a cycle, fan2go evaluates every curve once, including curves no fan uses, so the API shows their values too. Fans that
share a curve see the same value, and a `pid` curve advances once per cycle however many fans use it. Then each
controller:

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

If a write fails, fan2go tries again next cycle. If writes keep failing for 10 seconds, it hands the fan back like on
exit and notifies you. Typical causes: an unloaded driver, missing permissions, a device that is gone. Restart fan2go
or reload the config to control the fan again. While a fan runs at `maxPwm` because of a sensor failure, failed writes
are only logged.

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

All options are time-based, so they don't depend on the cycle rate. Values are curve units, before scaling to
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

With the defaults and a `200ms` cycle, the output covers about 63% of a change in 2.5 seconds, without overshoot.
Higher `i` is faster; `p` and `d` matter little. The values depend on the cycle rate: above about `800ms` the defaults
overshoot, so lower `i` if you raise `adjustmentTickRate`.

fan2go checks the values when it loads the config:

- Omitted values take their defaults (before 1.0.0 they were 0). Set a value to `0` to turn its term off.
- `i` must be above 0.
- Values that make the loop oscillate at the configured cycle rate are rejected. With the defaults, that is at about
  `2.64s` or slower, and `21ms` or faster.
- fan2go warns about more than 1% overshoot, and, if `adjustmentTickRate` is shorter than `1s`, about values that
  would be unstable at `1s` (slow `cmd` fans run the loop that slowly).

The `controlLoop` setting was removed in 1.0.0. fan2go refuses to start with it and prints the `controlAlgorithm`
block that replaces it. Its omitted values were 0, so write all three, with `i` above 0.

The first cycle after a start or reload applies the curve value directly, and the loop starts as if it had settled
there. After a pause longer than `2s` or 5 cycles, whichever is longer (e.g. a sensor failure), it doesn't try to
catch up all at once. More: [Control algorithms](development/control-algorithms.md).