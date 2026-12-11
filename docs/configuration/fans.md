# Fans

Under `fans:` you need to define a list of fan devices that you want to control using fan2go. To detect fans on your
system run `fan2go detect`, which will print a list of devices exposed by the hwmon filesystem backend:

```shell
$ fan2go detect
=========== hwmon: ============

> Platform: nct6798-isa-0290
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon4/fan1  0     153  Manual  -
          2      2            2            hwmon4/fan2  1223  104  Manual  -
          3      3            3            hwmon4/fan3  677   107  Manual  -
 Sensors  Channel  Label                  Value
          1        SYSTIN (temp1_input)   41000
          2        CPUTIN (temp2_input)   64000

> Platform: amdgpu-pci-0031
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon8/fan1  561   43   Manual  -
 Sensors  Channel  Label                  Value
          1        edge (temp1_input)     58000
          2        junction (temp2_input) 61000
          3        mem (temp3_input)      56000

=========== nvidia: ===========

> Device: nvidia-10DE2489-0800
  Fans     Index  Label  PWM  RPM   Mode
           1      Fan 1  36   1300  Auto
           2      Fan 2  36   1298  Auto
  Sensors  Index  Label        Value
           1      Temperature  59000
```

The `hwmon` fan index is based on device enumeration and is not stable for a given fan if hardware configuration
changes.
The Linux kernel hwmon channel is a better identifier for configuration as it is largely based on the fan headers
in use.

Fan RPM, PWM, and temperature sensors are independent and Linux does not associate them automatically. A given PWM
may control more than one fan, and a fan may not be under the control of a PWM. By default, fan2go guesses and sets
the pwm channel number for a given fan to the fan's RPM sensor channel. You can override this in the config.

For `nvidia` devices, the fan index *is* stable.

Note that it can happen that the hardware only gives limited control over a fan and it, for example,
always runs with at least 30% speed - even if in automatic mode the hardware may make it stop entirely
if the temperature is low enough.

## HwMon

To use detected hwmon devices in your configuration, use the `hwmon` fan type:

```yaml
# A list of fans to control
fans:
  # A user defined ID. Used in logs, for the CLI (--id), in the API and metrics,
  # and as the key of the fan's saved analysis data (a new ID analyzes the fan again)
  - id: cpu
    # The type of fan configuration, one of: hwmon | nvidia | file | cmd
    hwmon:
      # A regex matching a controller platform displayed by `fan2go detect`, f.ex.:
      # "nouveau", "coretemp", "it8620", "corsaircpro-.*" etc.
      # The chip name printed by `sensors` (lm-sensors) works too, see "Platform names" below.
      platform: nct6798
      # The channel of this fan's RPM sensor as displayed by `fan2go detect`
      rpmChannel: 1
      # The pwm channel that controls this fan; fan2go defaults to same channel number as fan RPM
      pwmChannel: 1
    # Indicates whether this fan should never stop rotating, regardless of
    # how low the curve value is. An analysis of a fan with an RPM sensor stops
    # it anyway, see "Fans that must never stop" in How it works.
    # File and cmd fans with neverStop need minPwm or startPwm, which the pwmMap
    # must not map to raw PWM 0.
    neverStop: true
    # The curve ID that should be used to determine the
    # speed of this fan
    curve: cpu_curve
```

### Platform names

`platform` is matched against the platform name shown by `fan2go detect` and, if no fan (or sensor) matches that
way, against the chip name printed by `sensors` (lm-sensors). For most chips both names are identical. They differ
e.g. for PCI devices with an address of `0x1000` or higher: `fan2go detect` shows `nvme-pci-05a00` while `sensors`
prints `nvme-pci-5a00`. In that case `fan2go detect` shows both:

```shell
> Platform: nvme-pci-05a00 (sensors: nvme-pci-5a00)
```

Since `platform` is a regex that only has to match a part of the name, `nvme-pci-5a00` doesn't match
`nvme-pci-05a00`, but it does match the `sensors` name, so both work.

fan2go looks up the sysfs files of a hwmon fan or sensor itself. The keys it fills in at runtime, and that the REST
API shows (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `hwmonName` and `modalias` of fans, `tempInput`
of sensors), can't be set in the config file: fan2go refuses to start with an error that names the key (exit code
78). Older versions ignored them. Remove them from your config.

## NVIDIA

To use detected NVIDIA GPUs in your configuration, use the `nvidia` fan type:

```yaml
fans:
  - id: gpufan1
    nvidia:
      # A regex matching a nvidia device as displayed by `fan2go detect`, must not be empty.
      # the following matches all nvidia devices in your system
      # (good enough if you only have one), otherwise you could
      # also use nvidia-10DE2489-0800 or similar
      device: nvidia
      # The fan's index as shown by `fan2go detect`
      index: 1
    curve: gpu_curve

  # same for the second fan
  - id: gpufan2
    nvidia:
      device: nvidia
      index: 2
    curve: gpu_curve
```

Note that the fan speed can only be controlled for GPUs of the "Maxwell" generation
(Geforce 9xx) and newer, and that reading the fan speed in RPM requires nvidia driver 565
or newer.

PWM values of nvidia fans (`minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed`, `pwmMap`,
`fan2go fan speed`) are in the range `0..255`, like for every other fan type. fan2go converts them to the percent
values of the driver (rounded up, so only `0` is 0 % and `255` is 100 %). Before 1.0.0, nvidia fans took percent
values (`maxPwm: 100` was full speed): multiply such values by 2.55 (e.g. `maxPwm: 100` becomes `255`, or remove it).
The same applies to curve values with `useUnscaledCurveValues: true`: a plain `50` is 20 % now, write `127` or `50%`.
Unscaled percent values (`50%`) used to be clamped (from `40%` on, the fan ran at full speed) and now give the speed
they name, so such fans run slower above 39 %. fan2go converts the saved analysis data of nvidia fans on the first
start.

## File

```yaml
fans:
  - id: file_fan
    file:
      # Path to a file to get/set the PWM target for this fan
      path: /tmp/file_fan
      # Path to a file to read the current RPM value of this fan
      rpmPath: /tmp/file_fan_rpm
```

```shell
> cat /tmp/file_fan
255
> cat /tmp/file_fan_rpm
3421
```

A leading `~/` in `path` and `rpmPath` is expanded to the home directory of the user running fan2go (`~user/` is not
expanded).

## CMD

Please also make sure to read the section about
[considerations for using the cmd sensor/fan](../guides/external-commands.md).

```yaml
fans:
  - id: cmd_fan
    cmd:
      # Command to apply a new PWM value (0..255)
      # Use "%pwm%" to specify where the target pwm value should be used within the arguments
      setPwm:
        exec: /usr/bin/some-program
        args: [ "--set", "%pwm%" ]
        # (optional) maximum time the command may run before it is killed and treated as failed,
        # default: 2s (available for setPwm, getPwm and getRpm).
        # A unit is required (see "Durations").
        timeout: 2s
      # (optional) Command to retrieve the current PWM value (0..255).
      # Without it, fan2go can't read the original PWM value, and sets the fan
      # to full speed when it exits (see controlMode.onExit to change that).
      getPwm:
        exec: /usr/bin/nvidia-settings
        args: [ "-a", "someargument" ]
      # (optional) Command to retrieve the current RPM value
      getRpm:
        exec: /usr/bin/nvidia-settings
        args: [ "-a", "someargument" ]
```

## Advanced Options

If the automatic fan curve analysis doesn't provide a good enough estimation
for how the fan behaves, you can use the following configuration options (per fan definition)
to correct it:

```yaml
fans:
  - id: ...
    ...
    # (Optional) Override for the lowest PWM value at which the
    # fan is able to maintain rotation if it was spinning previously.
    minPwm: 30
    # (Optional) Override for the lowest PWM value at which the
    # fan will still be able to start rotating.
    # With kickStart.mode: auto (default), a stopped fan is kicked at this value if it is
    # above minPwm (instead of the value measured by the fan analysis). At or below minPwm,
    # it can't be a kick, and the kick uses the measured value.
    # Note: With a value that is too small, the fan may not start from standstill, and
    #       (without a configured minPwm) may stop at low curve values.
    startPwm: 30
    # (Optional) Override for the PWM value the highest curve value (255, 100%) is mapped to.
    # If not set, it is full speed (255), see maxPwmRule.
    # Fail-safe paths (onSensorFailure: max, a neverStop fan that stalls) use this
    # value if it is set, and full speed (255) otherwise.
    # Note: you can also use this to limit the max speed of a fan (every fan type).
    #       maxPwm is a value before the pwmMap (like minPwm and startPwm): with a pwmMap
    #       from 0..255 to a device range of 0..100, maxPwm: 100 limits the fan to the value
    #       the pwmMap writes for 100 (39), not to 100. fan2go warns about a maxPwm that
    #       looks like a raw value, about one the pwmMap changes on a file or cmd fan, and
    #       about one that keeps the fan from spinning (0, or mapped to 0).
    maxPwm: 255
    # (Optional) How fan2go determines maxPwm if it is not set (a configured maxPwm wins):
    #   fullRange (default): full speed (255), so 100% is full speed.
    #   saturation: the saturation point of the fan, the lowest PWM value at which it reaches
    #               98% of its peak RPM (higher values hardly make it faster), derived from the
    #               measured fan curve. A fan that is at full speed at PWM 150 then uses the
    #               whole curve range up to 150. The fan analysis measures the top of the curve
    #               again to make sure of it. If a fan was analyzed by fan2go 0.16 or older, or
    #               without this setting, fan2go logs whether to run `fan2go fan --id <id> init`.
    #               Only hwmon and nvidia fans are analyzed.
    maxPwmRule: fullRange
    # Note: minPwm, startPwm and maxPwm must be in [0..255], and minPwm and startPwm
    #       must not be greater than maxPwm. minPwm > startPwm only causes a warning.
    #       Values that aren't configured are derived from the measured fan curve. If a derived
    #       minPwm or startPwm is above maxPwm (e.g. maxPwm: 100 and the fan only starts at 120),
    #       fan2go logs a warning: a configured maxPwm wins, the derived values are lowered to it.
    #       Otherwise the derived maxPwm is raised to minPwm/startPwm.
    #       Without a configured minPwm, the (configured or derived) startPwm is also the minPwm,
    #       for every fan type. File and cmd fans aren't analyzed, and hwmon/nvidia fans without an
    #       RPM sensor have no fan curve: they use the configured values only. Their minPwm is the
    #       configured minPwm, else the configured startPwm, else 0, and their maxPwm the
    #       configured maxPwm, else full speed. File and cmd fans: startPwm defaults to minPwm
    #       (at least 1).
    # (Optional) How fan2go starts this fan from standstill, see "Kick start from standstill" in "How it works".
    kickStart:
      # auto (default): watch every start from standstill; kick fans with a working RPM sensor at
      #                 pwm, startPwm (if configured above minPwm) or the PWM value measured by the
      #                 fan analysis, until the fan spins. Raised if it doesn't. Without a measured
      #                 or configured value, only if the target doesn't start the fan. Fans without
      #                 a working RPM sensor are only kicked if pwm or startPwm (above minPwm) is
      #                 configured.
      # fixed:          kick at pwm (required) until the fan spins, or for duration without an RPM sensor
      # off:            no kick, the fan gets its target right away. Use this for pumps and other
      #                 devices that must never get a burst of a higher PWM value.
      mode: auto
      # (Optional) PWM value of the kick, 1..255 (at most maxPwm, if configured). Required for fixed;
      # with auto, the first kick value.
      # pwm: 120
      # (Optional) How long a kick is held if fan2go can't read the RPM of the fan (no RPM sensor, or
      # one that hasn't been seen working), at least 1s. With a working RPM sensor, a kick is held
      # until the fan spins, and this has no effect.
      # A unit is required (see "Durations"). Default: 3s
      # duration: 3s
    # (Optional) Override the global fanController.pwmSetDelay for this specific fan.
    # Useful when a fan requires more or less time to respond to PWM changes than the global default.
    # pwmSetDelay: 10ms
    # (Optional) What to do with this fan while its curve can't be evaluated, e.g. because a sensor
    # can't be read or its value is stale. See "Sensor failures" in "How it works".
    #   restore (default): hand the fan back like on exit (see controlMode.onExit), e.g. to the automatic
    #                      control of the BIOS; max if that would leave the fan at a fixed PWM value
    #   max:               set the fan to its configured maxPwm, or full speed (255) if none
    #                      is configured. Use this if you want full cooling whenever a sensor fails.
    onSensorFailure: restore
    # (Optional) Configure how fan2go maps the internal [0..255] PWM range to
    # hardware-specific PWM values. If omitted, fan2go auto-detects the mapping
    # during fan initialization.
    #
    # Modes:
    #
    # autodetect (default): auto-detect the PWM map during fan initialization.
    pwmMap: autodetect
    #
    # identity: assume a 1:1 mapping (0→0, 1→1, ..., 255→255).
    # Use this if your fan supports the full PWM range and you want to skip
    # the initialization measurement.
    # pwmMap: identity
    #
    # linear: linearly interpolate between user-specified control points.
    # Useful when you know the endpoints (or intermediate points) but want
    # smooth values in between.
    # Note: keys and values must be in [0..255], values must be strictly monotonically increasing.
    # pwmMap:
    #   linear:
    #     0: 0
    #     255: 255
    #
    # values: step-interpolate user-specified control points.
    # Use for fans that only support a limited set of discrete PWM values
    # (e.g. off / low / medium / high).
    # Note: keys and values must be in [0..255], values must be strictly monotonically increasing.
    # pwmMap:
    #   values:
    #     0: 0
    #     64: 128
    #     192: 255
    #
    # The points without linear or values (e.g. pwmMap: {0: 0, 255: 255}) were removed in 1.0.0.
    # fan2go refuses to start with them and shows the values block that replaces them.
    # (Optional) Configure how fan2go determines the mapping from a PWM value it sets
    # to the value the fan hardware reports back. Some fans do not echo the exact value
    # written due to hardware or driver quirks. If omitted, fan2go auto-detects this
    # during fan initialization.
    #
    # Modes:
    #
    # autodetect (default): sweep all PWM values and record what the fan reports back.
    setPwmToGetPwmMap: autodetect
    #
    # identity: assume the fan reports back exactly what was set (1:1 mapping).
    # Equivalent to the --assume-pwm-map-identity flag on `fan2go fan init`.
    # setPwmToGetPwmMap: identity
    #
    # linear: linearly interpolate between user-specified control points.
    # setPwmToGetPwmMap:
    #   linear:
    #     0: 0
    #     255: 255
    #
    # values: step-interpolate user-specified control points.
    # setPwmToGetPwmMap:
    #   values:
    #     0: 0
    #     128: 128
    #     255: 255
    #
    # For some devices fan2go knows the readback formula of the driver (see "Known hardware quirks"),
    # and uses it instead of the sweep when setPwmToGetPwmMap is omitted or autodetect.
    # (Optional) Known hardware quirks of the device that fan2go applies to this fan (hwmon fans only),
    # see "Known hardware quirks". Set enabled: false to not apply them.
    # quirks:
    #   enabled: false
    # (Optional) Configure the control mode fan2go uses while running and on exit.
    # Both fields are optional; omitting controlMode entirely preserves existing behavior.
    #
    # active: the control mode to set when fan2go takes control of this fan.
    #   Accepts: "pwm" (default), "disabled", "auto", or an integer. If the mode can't be set,
    #   fan2go doesn't control the fan (there is no fallback to another mode).
    #   On hwmon fans, integers >= 3 are written to pwmX_enable as is (e.g. a driver specific mode like 5);
    #   0, 1 and 2 mean disabled, pwm and auto. Negative integers, and integers >= 3 on nvidia fans,
    #   are rejected when the config is validated. The same applies to onExit.mode.
    # onExit: what to do when fan2go exits.
    #   This also applies when a fan controller stops because of an error, and to onSensorFailure: restore.
    #   Further SIGINT/SIGTERM/SIGHUP
    #   signals during shutdown are ignored until all fans are handled; use SIGKILL to force an exit.
    #   The original state is also saved in the database (dbPath) while fan2go controls the fan. If fan2go
    #   is killed (SIGKILL, OOM, crash), the fan is handed back like on exit (to that saved state): by the
    #   fan's controller when it stops the next time, or right at the next start if that start fails (e.g.
    #   an invalid config) or the fan was removed from the config.
    #   If the start fails because of a config error, the database at the dbPath of that config is
    #   only used if the config file is owned by root and not writable by group or others; otherwise
    #   (and if the file is missing or can't be parsed) the database at the default dbPath
    #   (/var/lib/fan2go/fan2go.db) is checked.
    #   cmd and file fans are only handed back from the saved config if the database file and its
    #   directory are owned by root or the user fan2go runs as, and not writable by group or others.
    #   String shorthand:
    #     onExit: restore   # restore original control mode and PWM value (default).
    #                       # A control mode fan2go could not read when it started is not restored.
    #                       # If the original PWM value is unknown (e.g. a cmd fan without getPwm),
    #                       # the fan is set to full speed (255, through the pwmMap) instead, unless
    #                       # it is handed back to automatic control. Set speed (below) to choose
    #                       # another speed.
    #                       # After fan2go was killed, the next start sets a configured fan to its
    #                       # saved original state until its controller takes over (never lower than
    #                       # it runs already). If its original PWM is unknown, onExit: none leaves
    #                       # the fan as it is and onExit.speed is used, instead of full speed.
    #                       # If the original control mode is unknown, but fan2go can set it, the
    #                       # fan is switched to automatic control instead. Only if that fails, it
    #                       # is set back to its original PWM value (if known) in manual mode.
    #     onExit: none      # leave fan at last speed set by fan2go (useful for hardware controllers
    #                       # that remember PWM settings — see issue #416)
    #   Map form (set explicit values on exit):
    #     onExit:
    #       mode: auto      # set a specific control mode on exit
    #       speed: 128      # set a fixed speed on exit (0..255). It is mapped through the
    #                       # pwmMap of the fan (not scaled to minPwm..maxPwm) before it is written,
    #                       # like minPwm or an unscaled curve value; minPwm, startPwm and neverStop
    #                       # are not applied.
    #                       # If fan2go stops before the pwmMap of the fan is known (e.g. during the
    #                       # first analysis of a fan without a configured pwmMap or setPwmToGetPwmMap,
    #                       # or if the database couldn't be read), it writes full speed instead.
    #     # mode and speed can be combined or used independently.
    controlMode:
      active: pwm
      onExit: restore
    # By default (useUnscaledCurveValues: false) speed values from the curve are scaled
    # from 1..255 (or 1%..100%) to MinPwm..MaxPwm  and speed values < 1(%) are set to 0,
    # before they're mapped with pwmMap (the value looked up in pwmMap is then used to
    # actually set the speed in the fan's controlling device).
    # If useUnscaledCurveValues is set to true, the values from the curve for a specific temperature
    # are directly mapped with PwmMap, *without* scaling them first.
    # Note: Values between 1 and MinPwm are replaced with MinPwm, 0 stops the fan (if neverStop is
    #   also set to true, 0 is replaced with MinPwm too). All values >= MinPwm are used as is,
    #   a configured MaxPwm doesn't limit them.
    useUnscaledCurveValues: true
    # (Optional) Configuration options for sanity checks
    sanityCheck:
      # (Optional) Control the behavior of the "pwmValueChangedByThirdParty" sanity check
      # fan2go writes its PWM value again on the next update if the fan reports another one (right after a write
      # of fan2go, higher values wait until the driver's measured readback delay has passed), whether this
      # check is enabled or not. The check only reports it: it logs a warning if the value is still wrong about
      # 2 seconds later, or if fan2go had to restore it 3 times within 60 seconds. That usually means that an
      # external program (or the BIOS) is trying to control the fan at the same time as fan2go.
      pwmValueChangedByThirdParty:
        # (Optional) Whether to enable this check or not
        enabled: true
      # (Optional) Control the behavior of the "fanModeChangedByThirdParty" sanity check
      # This check reads the fan mode (automatic/manual) every throttleDuration, and right after a failed PWM write.
      # If an external program or the BIOS changed it, fan2go sets the expected mode again, once a second read
      # (after about 1.5 seconds) shows the change too. The restore is only logged at debug level.
      fanModeChangedByThirdParty:
        # (Optional) Whether to enable this check or not
        enabled: true
        # (Optional) Throttle duration for the execution of this check.
        throttleDuration: 10s
      # (Optional) Control the behavior of the "fanStalled" sanity check
      # This check warns (and notifies) once when a fan without neverStop doesn't spin (avg. RPM < 50),
      # although fan2go has set a PWM value of at least its minPwm for a few RPM polling periods.
      # It only applies to fans with an RPM sensor whose tach has been seen working (RPM >= 50 in the
      # measured fan curve data of a hwmon or nvidia fan, or since fan2go started controlling the fan or
      # reloaded its config).
      # fan2go doesn't change the PWM value because of it.
      # Default: true
      fanStalled:
        # (Optional) Whether to enable this check or not
        enabled: true
```
