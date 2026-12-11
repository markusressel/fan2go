# FAQ

## Why are my SATA HDD drives not detected?

**TL;DR**: `modprobe drivetemp`

While _lm-sensors_ doesn't provide temperature sensors of SATA drives by default, you can use the kernel module
`drivetemp` to enable this. See [here](https://wiki.archlinux.org/title/Lm_sensors#S.M.A.R.T._drive_temperature)

## WARNING: PWM of `<fan>` was changed by third party!

If you see this log message while running fan2go, fan2go detected a change of the PWM value for the given fan
that was not caused by fan2go itself. This usually means that fan2go is not the only program controlling the fan
and something else (like f.ex. the mainboard or another fan control software) is also running and changing the speed
of the fan, competing with fan2go. Since fan2go cannot figure out what other software is, you have to investigate
this yourself.

fan2go writes its own value again on the next update whenever the fan reports another one, whether this check is
enabled or not (right after a write of fan2go, a higher value waits until the measured readback delay of the driver,
at most 2 seconds, has passed). It only warns once the change is confirmed: the PWM value still doesn't match about 2 seconds later,
it changed again after fan2go restored it, or fan2go had to restore it 3 times within 60 seconds. A single wrong
reading (e.g. when the BIOS and the kernel driver access the same chip at the same time) is restored too, but not
reported, and neither is a reported value that is still on its way from the previous value of fan2go to the new
one. Every restore is counted in the `fan2go_controller_pwm_restores_total` metric: if a fan
runs slower or faster than expected now and then without a warning, check it.

While the PWM value keeps being changed, only the first change, every 25th change in a row and the recovery are
logged. Every confirmed change is counted in the `fan2go_controller_unexpected_pwm_values_total` metric
(see [Statistics](../reference/metrics.md)).

Another common reason this message can occur is when the driver of the fan in question does not actually support
setting the PWM directly and uses some kind of virtual PWM instead. This has been a problem mostly on AMD graphics
cards but is probably not limited to them. See #64 for more detail.

If you are sure that this warning is not justified, you can disable this check on a per-fan basis.
See the `sanityCheck` section in the [fan configuration](../configuration/fans.md#advanced-options) for more details.

## Why doesn't my fan get faster in the upper part of the curve?

Many fans reach their top speed well below PWM 255. By default, curve value `100%` is full speed (PWM 255), like
in fan2go 0.16, so such a fan runs at the same speed in the upper part of the curve. To use the whole
curve range for speed changes, set `maxPwmRule: saturation` for the fan (and run `fan2go fan --id <id> init` if fan2go
asks for it), or set `maxPwm` to the PWM value at which the fan reaches its top speed. `fan2go fan --id <id> curve`
shows the saturation point that fan2go measured ("Measured Max PWM"; marked "unverified" until an analysis with
`maxPwmRule: saturation` has verified it).

## My components are overheating during initialization, what can I do about this?

**TL;DR**: Analyze the fans while the system is idle, one fan at a time.

The initialization phase measures the RPM curve of each fan with an RPM sensor (hwmon and nvidia fans). It takes a few
minutes per fan and stops the fan several times, which can lead to overheating of components that are under load.
Normally it runs only once per fan: the result is saved and used on every later start (see
[Initialization](../how-it-works.md#initialization)).

Configuring `minPwm`, `startPwm` or `maxPwm` does not skip it: fan2go analyzes a hwmon or nvidia fan without saved data
whether these options are set or not. To reduce the risk:

- Set `runFanInitializationInParallel: false`, so only one fan at a time is analyzed. The other fans stay as they
  are (e.g. under the control of the BIOS) until it is their turn.
- Run the first start, or `fan2go fan --id <id> init` for one fan at a time with the daemon stopped, while the system is
  idle, and watch the temperatures.
- For a fan that must keep spinning during the analysis, see [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop).
