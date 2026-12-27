# Fans

Each entry under `fans:` is one fan: where fan2go finds it, and the curve that sets its speed. This is a fan on a
mainboard chip:

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798
      rpmChannel: 1
    curve: cpu_curve
```

`cpu` is the fan, `nct6798` the chip it is connected to, `1` the fan header on that chip, and `cpu_curve` a
[curve](curves.md). `fan2go detect` lists the fans of your machine (see
[First steps](../getting-started/first-steps.md#find-your-fans-and-sensors)).

fan2go sets the speed of a fan with a PWM value, from 0 (off) to 255 (full speed).

The `id` is your choice. fan2go uses it in logs, for `--id` on the command line, in the API and the metrics, and as
the key of the saved results of the fan analysis: a new `id` makes fan2go analyze the fan again.

## Common problems

- The fan stops at low speed, or doesn't start again: [Speed range](#speed-range),
  [Never stop and kick start](#never-stop-and-kick-start).
- The fan is too loud at full speed: [Speed range](#speed-range) (`maxPwm`).
- The fan doesn't get faster in the upper part of the curve: [Speed range](#speed-range) (`maxPwmRule`).
- The fan speeds up and slows down all the time: [Smoothing](#smoothing).
- A GPU fan: [NVIDIA](#nvidia). AMD GPUs are hwmon fans (platform `amdgpu`).
- The BIOS or another program changes the speed: [Sanity checks](#sanity-checks).
- What happens to the fan when fan2go stops: [On exit](#on-exit).
- A sensor can't be read: [Sensor failure](#sensor-failure).

## Fan types

Each fan has exactly one of `hwmon`, `nvidia`, `file` or `cmd`.

### HwMon

Most fans are hwmon fans: the fans of mainboard chips, AMD GPUs and other devices with a Linux kernel driver. This is
the part of `fan2go detect` for one chip:

```shell
> Platform: nct6798-isa-0290
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon4/fan1  0     153  Manual  -
          2      2            2            hwmon4/fan2  1223  104  Manual  -
```

```yaml
fans:
  - id: cpu
    hwmon:
      # a regex for the platform shown by `fan2go detect`
      platform: nct6798
      # the RPM Channel column: the N of the fanN_input file of the fan
      rpmChannel: 1
      # (optional) the PWM Channel that controls the fan, default: rpmChannel
      pwmChannel: 1
    curve: cpu_curve
```

- `platform` is a regex for the name of the chip. It is case-insensitive and only has to match a part of the name, so
  `nct6798`, `it8620` or `amdgpu` is enough. See [Platform names](#platform-names).
- `rpmChannel` is the number of the fan header on the chip, which stays the same as long as you don't plug the fan
  into another header. Instead of `rpmChannel`, you can set `index` (the Index column), which counts the fans in the
  order the kernel lists them. It can change when the hardware changes, so prefer `rpmChannel`. A fan needs exactly
  one of the two.
- `pwmChannel` is the output that sets the speed. Linux doesn't know which output drives which fan: one output may
  drive several fans, and a fan may have no output. fan2go uses the output with the number of `rpmChannel`, unless you
  set `pwmChannel`.

Some hardware gives limited control over a fan: it may run at 30% or more whatever fan2go sets, even if the BIOS can
stop it.

#### Platform names

`platform` is matched against the platform name shown by `fan2go detect` and, if no fan (or sensor) matches that
way, against the chip name printed by `sensors` (lm-sensors). For most chips both names are identical. They differ
e.g. for PCI devices with an address of `0x1000` or higher: `fan2go detect` shows `nvme-pci-05a00` while `sensors`
prints `nvme-pci-5a00`. In that case `fan2go detect` shows both:

```shell
> Platform: nvme-pci-05a00 (sensors: nvme-pci-5a00)
```

Since `platform` only has to match a part of the name, `nvme-pci-5a00` doesn't match `nvme-pci-05a00`, but it does
match the `sensors` name, so both work.

#### Broken RPM signal

On some headers, the fan spins and follows its PWM value, but its `fanN_input` file always reads 0. fan2go then
thinks that the fan doesn't spin. Set `rpmSensor: false` to tell fan2go not to read the RPM of the fan:

```yaml
fans:
  - id: sys_fan2
    hwmon:
      platform: it8688
      rpmChannel: 3
      rpmSensor: false
    neverStop: true
    minPwm: 77
    curve: case_curve
```

`rpmChannel: 3` still selects the header. fan2go just doesn't read `fan3_input`. The default is `true`.

With `rpmSensor: false`, fan2go handles the fan like a hwmon fan without an RPM sensor:

- The fan analysis doesn't measure an RPM curve. Set `minPwm` and `startPwm` yourself (see
  [Speed range](#speed-range)).
- fan2go doesn't check whether the fan stalls. A kick start works like for a fan without a working RPM sensor (see
  [Never stop and kick start](#never-stop-and-kick-start)).
- The fan has no RPM value. The [exit codes](../reference/cli.md#exit-codes) and the [metrics](../reference/metrics.md)
  show what this changes.

If fan2go analyzed the fan before, it keeps the saved RPM curve and the values it measured. To remove them, stop the
daemon and run `fan2go fan --id <id> reset`.

### NVIDIA

NVIDIA GPUs use the `nvidia` type. `fan2go detect` lists them in a section of their own:

```shell
> Device: nvidia-10DE2489-0800
  Fans     Index  Label  PWM  RPM   Mode
           1      Fan 1  36   1300  Auto
           2      Fan 2  36   1298  Auto
```

```yaml
fans:
  - id: gpufan1
    nvidia:
      # a regex for the device shown by `fan2go detect`, must not be empty.
      # "nvidia" matches every NVIDIA GPU, which is enough if you have one.
      device: nvidia
      # the Index column
      index: 1
    curve: gpu_curve

  - id: gpufan2
    nvidia:
      device: nvidia
      index: 2
    curve: gpu_curve
```

The index of an NVIDIA fan is stable. fan2go can only control the fans of GPUs of the "Maxwell" generation
(GeForce 9xx) and newer, and reading the RPM needs NVIDIA driver 565 or newer.

PWM values of NVIDIA fans (`minPwm`, `maxPwm`, the `pwmMap`, `fan2go fan speed`, ...) are in the range `0..255`, like
for every other fan. fan2go converts them to the percent values of the driver, rounded up, so only `0` is 0 % and only
`255` is 100 %.

### File

A file fan writes its PWM value (`0..255`) into a file, e.g. for a script that reads it:

```yaml
fans:
  - id: file_fan
    file:
      # the file fan2go writes the PWM value to, and reads it from
      path: /run/fan2go/file_fan
      # (optional) a file with the current RPM of the fan
      rpmPath: /run/fan2go/file_fan_rpm
    curve: cpu_curve
```

```shell
> cat /run/fan2go/file_fan
255
> cat /run/fan2go/file_fan_rpm
3421
```

A leading `~/` in `path` and `rpmPath` is expanded to the home directory of the user running fan2go (`~user/` is not
expanded). Under the [systemd unit](../guides/service.md#systemd), fan2go has a private `/tmp`, and `/home` and
`/root` are hidden, so `~/` doesn't work there; `/run/fan2go/` is writable.

fan2go doesn't analyze file fans: set their speed range yourself (see [Speed range](#speed-range)).

### CMD

A cmd fan runs programs to set and read its speed. Read [External commands](../guides/external-commands.md) first:
the programs run as the user `fan2go`, which has to exist, unless they set `runAsRoot: true`. With a `cmd` fan or sensor, the config file must be owned by root and not writable by
others (or by a group other than root), else fan2go refuses to start (exit code 78).

```yaml
fans:
  - id: cmd_fan
    cmd:
      # sets the PWM value (0..255), %pwm% is replaced with it
      setPwm:
        exec: /usr/bin/some-program
        args: [ "--set", "%pwm%" ]
        # (optional) how long the command may run before it is killed and counts as failed, default: 2s.
        # setPwm, getPwm and getRpm each have one.
        timeout: 2s
        # (optional) run the command as root instead of the user fan2go (cmdUser), default: false.
        # setPwm, getPwm and getRpm each have one.
        runAsRoot: false
      # (optional) prints the current PWM value (0..255)
      getPwm:
        exec: /usr/bin/some-program
        args: [ "--get" ]
      # (optional) prints the current RPM
      getRpm:
        exec: /usr/bin/some-program
        args: [ "--rpm" ]
    curve: cpu_curve
```

`exec` is an absolute path; it isn't looked up in `PATH`. fan2go checks the permissions of the file in `exec` and of
the files `args` name, but not of files the program reads on its own. Run a script directly (owned by root,
with a `#!` line).

Without `getPwm`, fan2go doesn't know the speed the fan had before it started, and sets the fan to full speed when it
stops (see [On exit](#on-exit) to change that). Like file fans, cmd fans aren't analyzed.

## Advanced options

All of these are optional. Most fans work without them: on its first start, fan2go measures each hwmon and NVIDIA fan
with an RPM sensor (the fan analysis, see [How it works](../how-it-works.md#initialization)). It finds the lowest PWM
value at which the fan starts, the speed it reaches at each PWM value, and the values the device accepts. The options
below correct the results, or change how fan2go drives the fan. The short examples are keys of a fan entry, next to
`curve`.

### Speed range

A curve gives values from 0 to 255 (or 0% to 100%). fan2go maps 1..255 onto the speed range of the fan, from `minPwm`
to `maxPwm`, and 0 stops the fan (see [Speed values](curves.md#speed-values)).

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798
      rpmChannel: 1
    curve: cpu_curve
    # the lowest PWM value that keeps the spinning fan running
    minPwm: 60
    # the lowest PWM value that starts the stopped fan
    startPwm: 90
    # the PWM value for the highest curve value (255, 100%)
    maxPwm: 200
```

- `minPwm`: the lowest PWM value at which the fan keeps spinning. Raise it if the fan stops at low curve values.
- `startPwm`: the lowest PWM value at which the stopped fan starts. With a value that is too small, the fan may not
  start. Without a configured `minPwm`, `startPwm` is also the `minPwm`, so the fan may then stop at low curve values.
- `maxPwm`: the PWM value for the highest curve value. Set it lower to make the fan quieter at full speed (every fan
  type). `fan2go fan --id <id> curve` shows the RPM the fan analysis measured at each PWM value, which helps to pick
  one. fan2go also uses a configured `maxPwm` when it needs full cooling: with `onSensorFailure: max`, or for a
  `neverStop` fan that stalls.
- `maxPwmRule`: where `maxPwm` comes from if you don't set it. `fullRange` (default) is 255. `saturation` is the
  saturation point of the fan: the lowest PWM value at which it reaches 98% of its top RPM. Many fans reach it well
  below 255, so higher values hardly make them faster. For a fan at full speed at PWM 150, the curve then spreads over
  0 to 150. Only hwmon and NVIDIA fans are analyzed; see [maxPwm](../how-it-works.md#maxpwm).

The three values are in `0..255`; `minPwm` and `startPwm` must not be greater than `maxPwm`. A `minPwm` above
`startPwm` only gives a warning. Like every value of this section, they are target values: fan2go maps them through
the `pwmMap` before it writes them (see [PWM mapping](#pwm-mapping)). fan2go warns about a `maxPwm` that looks like a
raw value, about one the `pwmMap` changes on a file or cmd fan, and about one that keeps the fan from spinning (0, or
mapped to 0).

Values you don't set come from the fan analysis:

| | hwmon and NVIDIA fans with an RPM curve | File and cmd fans, fans without an RPM sensor |
|---|---|---|
| `minPwm` | configured, else `startPwm` | configured, else the configured `startPwm`, else 0 |
| `startPwm` | configured, else measured | configured (file and cmd fans: else `minPwm`, at least 1) |
| `maxPwm` | configured, else 255 or the saturation point (`maxPwmRule`) | configured, else 255 |

If a measured `minPwm` or `startPwm` is above a configured `maxPwm` (e.g. `maxPwm: 100` and the fan only starts at
120), the configured value wins: fan2go lowers the measured values to it and logs a warning. Without a configured
`maxPwm`, fan2go raises `maxPwm` to `minPwm` and `startPwm` instead.

### Never stop and kick start

`neverStop: true` keeps the fan at `minPwm` or above, even at curve value 0. Use it for fans that must not stop and for
fans that don't start again reliably.

```yaml
fans:
  - id: pump
    hwmon:
      platform: nct6798
      rpmChannel: 2
    curve: cpu_curve
    neverStop: true
    kickStart:
      mode: off
```

- The fan analysis of a hwmon or NVIDIA fan with an RPM sensor stops the fan anyway. See
  [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop) for how to keep a pump running.
- File and cmd fans with `neverStop` need a `minPwm` or `startPwm` that the `pwmMap` doesn't map to raw PWM 0.

A stopped fan needs more power to start than to keep spinning. When fan2go starts a stopped fan, it watches the RPM
and gives the fan a higher PWM value for a moment (a kick) if it doesn't move. `kickStart` sets how, see
[Kick start from standstill](../how-it-works.md#kick-start-from-standstill):

- `mode: auto` (default): watch every start from standstill. A fan with a working RPM sensor is kicked at
  `kickStart.pwm`, at `startPwm` (if configured above `minPwm`), or at the value measured by the fan analysis, until it
  spins; fan2go raises the value if it doesn't. Without a measured or configured value, it is only kicked if the
  target doesn't start it. A fan without a working RPM sensor is only kicked if `kickStart.pwm` or a `startPwm` above
  `minPwm` is configured.
- `mode: fixed`: kick at `kickStart.pwm` (required) until the fan spins, or for `kickStart.duration` without an RPM
  sensor.
- `mode: off`: no kick, the fan gets its target at once. Use it for pumps and other devices that must never get a
  burst of a higher PWM value.

`kickStart.pwm` is the PWM value of the kick, `1..255` and at most `maxPwm` (if configured). It is required for
`fixed`; with `auto`, it is the first kick value.

`kickStart.duration` is how long a kick is held if fan2go can't read the RPM of the fan (no RPM sensor, or one that
hasn't been seen working). It is `1s` to `60s`, default `3s`; a shorter value is held for 1s. With a working RPM
sensor, a kick lasts until the fan spins.

### Smoothing

The curve value changes with every temperature reading. `controlAlgorithm` sets how the fan follows it. The default
smooths it a little, so the fan doesn't jump with every small change:

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798
      rpmChannel: 1
    curve: cpu_curve
    # the default
    controlAlgorithm:
      direct:
        timeConstant: 2s
        deadband: 1%
```

`direct` has these options, each 0 (off) unless set. A fan without `controlAlgorithm` uses `timeConstant: 2s` and
`deadband: 1%`. Options you leave out are off: `direct: {rampDown: 2%}` has no time constant and no deadband.

- `timeConstant`: the fan covers about 63% of a change within this time, and 99% within five times this time. A
  longer time is calmer but slower. A unit is required.
- `rampUp`, `rampDown`: the largest increase or decrease per second.
- `deadband`: changes smaller than this are ignored. Off (0), full speed (255), and starting or stopping the fan
  always go through.

`rampUp`, `rampDown` and `deadband` are in curve units (0..255) or percent of that range, where 1% is 2.55 (unlike a
curve value in `steps`, where 1% is 1): `rampDown: 2%` takes the fan from full speed to off in 50 seconds.
`controlAlgorithm: direct` without options turns smoothing off; use it for a fan with a [PID curve](curves.md#pid).
An empty `direct:` key is rejected. Starting values for laptops, desktops and water cooling are in
[Direct Control Algorithm](../how-it-works.md#direct-control-algorithm).

fan2go rejects negative values and a `deadband` of 100% (255) or more. It warns about a `timeConstant` below `100ms`
or above `1m`, a `rampUp` that takes more than a minute from off to full speed, and a `deadband` above 10%.

The other algorithm is `pid`, the default before 1.0.0. It also works as a filter on the curve value; it doesn't
measure the fan. Its options are `p`, `i` and `d` (defaults `0.05`, `0.4`, `0.01`); `controlAlgorithm: pid` uses the
defaults, and so does each gain you leave out. See [PID Control Algorithm](../how-it-works.md#pid-control-algorithm)
for the stability check of the gains.

```yaml
controlAlgorithm:
  pid:
    p: 0.05
    i: 0.4
    d: 0.01
```

### Sensor failure

`onSensorFailure` sets what fan2go does with the fan while its curve can't be evaluated, e.g. because a sensor can't
be read or its value is stale:

- `restore` (default): hand the fan back like on exit (see [On exit](#on-exit)), e.g. to the BIOS. If that would leave
  the fan at a fixed PWM value, fan2go uses `max`.
- `max`: set the fan to its configured `maxPwm`, or full speed (255). Use it if you want full cooling whenever a sensor
  fails.

```yaml
    onSensorFailure: max
```

See [Sensor failures](../how-it-works.md#sensor-failures) for when a value is stale and when fan2go takes the fan
back.

### On exit

`controlMode` sets the control mode fan2go uses while it controls the fan, and what it does with the fan when it stops.
Without it, fan2go takes manual control and, when it stops, hands the fan back: it sets the control mode and speed the
fan had before fan2go started, usually the automatic control of the BIOS.

```yaml
    controlMode:
      active: pwm
      onExit: restore
```

`active` is the mode fan2go sets when it takes control of the fan:

- `pwm` (default, also `manual`): manual control, fan2go sets the speed.
- `auto` (also `automatic`): the automatic control of the device or BIOS.
- `disabled`: the driver's "no control" mode, usually full speed.
- An integer: 0, 1 and 2 mean `disabled`, `pwm` and `auto`. On hwmon fans, fan2go writes 3 or more to the
  `pwmX_enable` file of the fan as it is, for a mode of a specific driver (e.g. 5). NVIDIA fans take only 0, 1 and 2.
  Negative integers are rejected.

`onExit.mode` takes the same values.

If the mode can't be set, fan2go doesn't control the fan; there is no fallback to another mode.

`onExit` is what fan2go does when it stops, when a fan controller stops because of an error, and with
`onSensorFailure: restore`:

- `restore` (default): restore the original control mode and PWM value. A control mode fan2go couldn't read when it
  started is not restored. If the original PWM value is unknown (e.g. a cmd fan without `getPwm`), the fan is set to
  full speed, unless it is handed back to automatic control.
- `none`: leave the fan at the last speed fan2go set, for hardware controllers that remember their PWM setting (see
  [issue #416](https://github.com/markusressel/fan2go/issues/416)).
- `mode` and `speed`, alone or together: set this control mode, and this speed (`0..255`). `speed` is a target value:
  fan2go maps it through the `pwmMap` (it doesn't scale it to `minPwm`..`maxPwm`, and `minPwm`, `startPwm` and
  `neverStop` don't apply). If fan2go stops before it knows the `pwmMap` of the fan (e.g. during the first analysis of
  a fan without a configured `pwmMap` or `setPwmToGetPwmMap`, or if the database couldn't be read), it writes full
  speed instead.

```yaml
    controlMode:
      onExit:
        mode: auto
        speed: 128
```

More `SIGINT`, `SIGTERM` or `SIGHUP` signals while fan2go stops are ignored until all fans are handed back; use
`SIGKILL` to force it.

If fan2go is killed or crashes, the original state stays in the database. On the next start, fan2go sets each
configured fan to it until its fan controller takes over, and hands back right away the fans it can't control
(removed from the config, or a start that fails). See
[Hand back the fans of an earlier run](../development/daemon.md#hand-back-the-fans-of-an-earlier-run).

### PWM mapping

Some devices don't take every value from 0 to 255: some take 0 to 100, others a few steps (off, low, medium, high).
The `pwmMap` of a fan translates the value fan2go wants, the target value, into the value it writes to the device, the
raw value. For most hwmon fans, both are the same.

- Target values: `minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, unscaled curve values,
  `targetPwm` of the API and the metric `fan2go_fan_target_pwm`.
- Raw values: the values of the `pwmMap` and the `setPwmToGetPwmMap`, `fan2go fan speed <value>`, `pwm` of the API and
  the metric `fan2go_fan_pwm`.

So `maxPwm` is a target value: with a `pwmMap` from 0..255 to a device range of 0..100, `maxPwm: 100` limits the fan to
the raw value the `pwmMap` writes for 100 (100 × 100 / 255 = 39), not to 100.

Without a `pwmMap`, fan2go measures it in the fan analysis. To set it:

```yaml
    # 1:1, skips the measurement
    pwmMap: identity
```

```yaml
    # interpolate linearly between these points (target: raw)
    pwmMap:
      linear:
        0: 0
        255: 100
```

```yaml
    # step between these points, for devices with a few speeds
    pwmMap:
      values:
        0: 0
        64: 128
        192: 255
```

`autodetect` (default) measures the map. Keys and values of `linear` and `values` are in `0..255`, and the values must
be strictly increasing.

`setPwmToGetPwmMap` is the readback of the device: when fan2go writes a PWM value and reads it back, some drivers
report another value. fan2go needs to know this to notice when another program changes the speed. It takes the same
forms as `pwmMap`: `autodetect` (default) writes every value from 0 to 255 in the fan analysis and records what the
device reports, `identity` assumes the device reports what was written (like `--assume-pwm-map-identity` of
`fan2go fan init`), and `linear` and `values` take points. For some devices fan2go knows the readback formula of the
driver and uses it instead of the measurement (see [Hardware quirks](#hardware-quirks)).

### Unscaled curve values

By default, curve values 1..255 are scaled to `minPwm`..`maxPwm`, and then mapped through the `pwmMap`. With
`useUnscaledCurveValues: true`, the curve values go to the `pwmMap` without scaling: write the curve in the PWM values
the fan uses.

```yaml
    useUnscaledCurveValues: true
```

Curve values between 1 and `minPwm` are raised to `minPwm`, and 0 stops the fan (with `neverStop`, 0 is raised to
`minPwm` too). Values at or above `minPwm` are used as they are: a configured `maxPwm` doesn't limit them.

### Hardware quirks

Some devices behave in ways fan2go knows about, e.g. a driver that reports a PWM value other than the one written. For
hwmon fans of such a device, fan2go applies the [known hardware quirks](../reference/hardware-quirks.md) of that device.
To turn them off for a fan:

```yaml
    quirks:
      enabled: false
```

### Slow drivers

`pwmSetDelay` sets the minimum wait after a PWM write of this fan before fan2go reads it back, instead of the global
`fanController.pwmSetDelay` (see [Global options](index.md#global-options) and
[Slow drivers and fans](../how-it-works.md#slow-drivers-and-fans)).

```yaml
    pwmSetDelay: 10ms
```

### Sanity checks

fan2go checks whether another program, e.g. the BIOS, changes the speed or the control mode of a fan while fan2go
controls it. Each check can be turned off per fan:

```yaml
    sanityCheck:
      pwmValueChangedByThirdParty:
        enabled: true
      fanModeChangedByThirdParty:
        enabled: true
        throttleDuration: 10s
      fanStalled:
        enabled: true
```

- `pwmValueChangedByThirdParty`: logs a warning if the PWM value of the fan is still not the one fan2go set about 2
  seconds later, or if fan2go had to set it again 3 times within 60 seconds. Right after a write, fan2go waits for
  the readback delay the fan analysis measured before it counts a different value. Such a change usually means that
  another program or the BIOS controls the fan at the same time as fan2go. fan2go sets its value again on the next
  update in any case, also with the check off; the check only reports it. The [FAQ](../guides/faq.md) has more causes.
- `fanModeChangedByThirdParty`: reads the control mode (automatic or manual) every `throttleDuration` (default `10s`),
  and right after a failed PWM write. If another program or the BIOS changed it, fan2go sets its mode again once a
  second read, about 1.5 seconds later, shows the change too. The restore is only logged at debug level.
- `fanStalled`: warns (and notifies) once when a fan without `neverStop` doesn't spin (RPM below 50), although
  fan2go set at least its `minPwm` for a few RPM readings. It only applies to fans whose tach (the RPM signal of the
  fan) has been seen working: at least 50 RPM in the fan analysis of a hwmon or NVIDIA fan, or since fan2go took
  control of the fan or reloaded its config. fan2go doesn't change the speed because of it.

All three are on by default.

### Simulated RPM

A fan without an RPM sensor has no RPM value in the [API](../reference/api.md#fans). `simulatedMaxRpm` is the RPM of
such a fan at PWM value 255, e.g. from its data sheet:

```yaml
  - id: sys_fan2
    simulatedMaxRpm: 1500
```

fan2go doesn't use this value. It only passes it to clients in the `config` of the fan, and a client can show an
estimated RPM from it (see the [API](../reference/api.md#fans)). The default is 0 (off). If the fan has an RPM sensor, fan2go logs a warning at start, and clients
show the measured RPM.

## All options

| Key | Default | Section |
|---|---|---|
| `id` | required | [Fans](#fans) |
| `curve` | required | [Curves](curves.md) |
| `hwmon.platform` | required | [HwMon](#hwmon) |
| `hwmon.rpmChannel`, `hwmon.index` | one of them required | [HwMon](#hwmon) |
| `hwmon.pwmChannel` | `rpmChannel` | [HwMon](#hwmon) |
| `hwmon.rpmSensor` | `true` | [Broken RPM signal](#broken-rpm-signal) |
| `nvidia.device`, `nvidia.index` | required | [NVIDIA](#nvidia) |
| `file.path` | required | [File](#file) |
| `file.rpmPath` | none | [File](#file) |
| `cmd.setPwm` (`exec`, `args`, `timeout`, `runAsRoot`) | required, `timeout: 2s`, `runAsRoot: false` | [CMD](#cmd) |
| `cmd.getPwm`, `cmd.getRpm` (`exec`, `args`, `timeout`, `runAsRoot`) | none, `timeout: 2s`, `runAsRoot: false` | [CMD](#cmd) |
| `minPwm` | `startPwm` (see the table) | [Speed range](#speed-range) |
| `startPwm` | measured | [Speed range](#speed-range) |
| `maxPwm` | 255 | [Speed range](#speed-range) |
| `maxPwmRule` | `fullRange` | [Speed range](#speed-range) |
| `neverStop` | `false` | [Never stop and kick start](#never-stop-and-kick-start) |
| `kickStart.mode` | `auto` | [Never stop and kick start](#never-stop-and-kick-start) |
| `kickStart.pwm` | none | [Never stop and kick start](#never-stop-and-kick-start) |
| `kickStart.duration` | `3s` | [Never stop and kick start](#never-stop-and-kick-start) |
| `controlAlgorithm.direct` (`timeConstant`, `rampUp`, `rampDown`, `deadband`) | `timeConstant: 2s`, `deadband: 1%` | [Smoothing](#smoothing) |
| `controlAlgorithm.pid` (`p`, `i`, `d`) | `0.05`, `0.4`, `0.01` | [Smoothing](#smoothing) |
| `onSensorFailure` | `restore` | [Sensor failure](#sensor-failure) |
| `controlMode.active` | `pwm` | [On exit](#on-exit) |
| `controlMode.onExit` (`restore`, `none`, or `mode` and `speed`) | `restore` | [On exit](#on-exit) |
| `pwmMap` | `autodetect` | [PWM mapping](#pwm-mapping) |
| `setPwmToGetPwmMap` | `autodetect` | [PWM mapping](#pwm-mapping) |
| `useUnscaledCurveValues` | `false` | [Unscaled curve values](#unscaled-curve-values) |
| `quirks.enabled` | `true` | [Hardware quirks](#hardware-quirks) |
| `pwmSetDelay` | `fanController.pwmSetDelay` | [Slow drivers](#slow-drivers) |
| `sanityCheck.pwmValueChangedByThirdParty.enabled` | `true` | [Sanity checks](#sanity-checks) |
| `sanityCheck.fanModeChangedByThirdParty.enabled`, `.throttleDuration` | `true`, `10s` | [Sanity checks](#sanity-checks) |
| `sanityCheck.fanStalled.enabled` | `true` | [Sanity checks](#sanity-checks) |
| `simulatedMaxRpm` | 0 (off) | [Simulated RPM](#simulated-rpm) |

Durations need a unit (see [Durations](index.md#durations)).

## Upgrading from 0.16

!!! note

    fan2go 1.0.0 refuses to start with most of the old forms and says what to write instead.

    - **NVIDIA fans** took percent values before 1.0.0 (`maxPwm: 100` was full speed). They take `0..255` now:
      multiply such values by 2.55 (`maxPwm: 100` becomes `255`, or remove it). This applies to `minPwm`,
      `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, `pwmMap` and `fan2go fan speed`, and to
      curve values with `useUnscaledCurveValues: true`: a plain `50` is 20 % now, write `127` or `50%`. Unscaled
      percent values (`50%`) used to be clamped (from `40%` on, the fan ran at full speed) and now give the speed
      they name, so such fans run slower above 39 %. fan2go converts the saved analysis data of NVIDIA fans on the
      first start.
    - **Keys fan2go fills in itself** (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `hwmonName` and
      `modalias` of hwmon fans, which the REST API shows) can't be set in the config file. Older versions ignored
      them; fan2go now refuses to start with an error that names the key (exit code 78). Remove them.
    - **A `pwmMap` with bare points** (e.g. `pwmMap: {0: 0, 255: 255}`) was removed. fan2go refuses to start with it
      and shows the `values` block that replaces it.
    - **`controlLoop`** was replaced by `controlAlgorithm`, and `maxPwmChangePerCycle` by `rampUp` and `rampDown`.
      The default changed from `pid` to `direct`: set `controlAlgorithm: pid` to keep the old behaviour. An omitted
      gain of `controlAlgorithm.pid` takes its default now (before 1.0.0: 0); set it to `0` to turn its term off.
    - **Fans analyzed by fan2go 0.16 or older** have no measured saturation point. With `maxPwmRule: saturation`,
      fan2go logs on every start whether to run `fan2go fan --id <id> init`.
