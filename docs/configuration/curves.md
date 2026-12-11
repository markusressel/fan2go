# Curves

Under `curves:` you need to define a list of fan speed curves, which represent the speed of a fan based on one or more
temperature sensors.

## Speed values

Curve values range from `0` to `255` (equivalently `0%` to `100%`).
By default, fan2go scales these to the fan's detected (or configured) `minPwm`..`maxPwm` range.
Without a configured `maxPwm`, `100%` is full speed (PWM `255`), unless the fan uses its
saturation point (`maxPwmRule: saturation`).
Fans without a measured fan curve (file and cmd fans, and fans without an RPM sensor) use the configured `minPwm`
(else the configured `startPwm`, else 0) and the configured `maxPwm` (else full speed).

| Curve value | Fan |
|---|---|
| `0` / `0%` | fan off (unless `neverStop: true`, in which case the fan is held at `minPwm`; file and cmd fans with `neverStop` need a `minPwm` or `startPwm` that isn't written as raw PWM 0, see [Fans that must never stop](../how-it-works.md#fans-that-must-never-stop)) |
| `1`..`255` / `1%`..`100%` | linearly mapped to `minPwm`..`maxPwm` |

To use curve values as raw PWM values without scaling, set `useUnscaledCurveValues: true` in the fan config.
Values between `1` and `minPwm` are then raised to `minPwm`, only `0` stops the fan.

fan2go uses three kinds of values. Curve values (and `deadband`, `rampUp`, `rampDown`) are scaled as above.
`minPwm`, `startPwm`, `maxPwm`, `kickStart.pwm`, `controlMode.onExit.speed` and unscaled curve values are
target values: fan2go maps them through the `pwmMap` of the fan before it writes them, and so are `targetPwm` of
the API and the metric `fan2go_fan_target_pwm`. The values of the `pwmMap`, `setPwmToGetPwmMap`,
`fan2go fan speed <value>`, `pwm` of the API and the metric `fan2go_fan_pwm` are raw values, written to (or read
from) the device as they are.

## Linear

To create a linear speed curve, use a curve of type `linear`.

This curve type can be used with a min/max sensor value, where the min temp will result in a curve value of `0` and the
max temp will result in a curve value of `255`:

```yaml
curves:
  - id: cpu_curve
    # The type of the curve, one of: linear | staircase | pid | function
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Sensor input value (in degrees Celsius)
      # at which the curve is at minimum speed
      min: 40
      # Sensor input value at which the curve is at maximum speed
      max: 80
```

Without `steps`, `max` must be greater than `min`. If `steps` are set too, `min` and `max` are ignored (with a
warning).

You can also define the curve in multiple, linear sections using the `steps` parameter,
where the left side refers to the sensor input value and the right side refers to the curve value at that sensor input.

```yaml
curves:
  - id: cpu_curve
    # The type of the curve
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Steps to define a section-wise defined speed curve function.
      steps:
        # Sensor value (in degrees Celsius) -> Speed
        - 40: 0%   #   0% and speed value 0 are the same
        - 41: 1%   #   1% and speed value 1 are the same and mean "run at minimum speed" (MinPwm)
          # Note: between 41 and 50°C the fan speed will be interpolated between 1% and 20%
        - 50: 20%  #  20% is equivalent to speed value ≈ 50
          # Note: between 50 and 80°C the fan speed will be interpolated between 20% and 100%
          #       for example, at 65°C it'll run at 60% speed
        - 80: 100% # 100% is equivalent to speed value 255
```

!!! note

    With `useUnscaledCurveValues` on a fan, the curve values are **not scaled** to the `minPwm`..`maxPwm` range of the
    fan, but go straight through its `pwmMap` (the identity for most hwmon fans). Write the curve values in the PWM range
    the fan uses: for a fan with `minPwm` 30 and `maxPwm` 255, use values from 30 to 255.

Alternatively the speeds can be specified in [0..255] range:

```yaml
curves:
  - id: cpu_curve
    # The type of the curve
    linear:
      # The sensor ID to use as a temperature input
      sensor: cpu_package
      # Steps to define a section-wise defined speed curve function.
      steps:
        # Sensor value (in degrees Celsius) -> Speed (0-255)
        - 40: 0
        - 41: 1
        - 50: 50
        - 80: 255
```

To keep the fan from speeding up and slowing down while the temperature hovers around a steep part of the curve, a
linear curve can ignore small temperature drops (in degrees Celsius, both forms of the curve):

```yaml
curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      # (Optional) default: 0 (off)
      hysteresis:
        # The curve value only decreases once the temperature has dropped by more than 3°C,
        # and then follows the temperature 3°C later. A temperature above the last one used is followed at once.
        down: 3
      min: 40
      max: 80
```

`hysteresis.down` is in the unit of the sensor value divided by 1000, which is °C for temperature sensors (`cmd` and
`file` sensors report millidegrees).

## Staircase

To create a staircase speed curve, use a curve of type `staircase`.

It maintains static fan speeds at defined temperature ranges.
This prevents fans from constantly ramping up and down (oscillating) in response to minor,
rapid fluctuations in sensor temperature, offering a more consistent acoustic profile.

```yaml
curves:
  - id: staircase_curve
    staircase:
      sensor: cpu_package
      # (Optional) default: 0 (off)
      hysteresis:
        # Only step down once the temperature has dropped at least 6°C below the temperature of the current
        # step (e.g. from the 80°C step at 74°C or lower).
        # A float >= 0, in the same unit as linear hysteresis.down.
        down: 6
      steps:
        # Sensor value (in degrees Celsius) -> Speed (0-255)
        - 40: 1
        - 50: 50
        - 80: 255
```

## PID

If you want to get your hands dirty and use a PID based curve, you can use `pid`:

```yaml
curves:
  - id: pid_curve
    pid:
      sensor: cpu_package
      setPoint: 60
      p: -0.05
      i: -0.005
      d: -0.005
```

Unlike the other curve types, this one does not use the average of the sensor data
to calculate its value, which allows you to create a completely custom behaviour.
It uses the last successful (raw) reading of the sensor monitor, which is at most one
`tempSensorPollingRate` old, and only advances when a new reading has arrived, using the time
between two readings for its I and D terms. Evaluating the curve more often than the sensor is
polled therefore doesn't change its result. The curve is evaluated once per [cycle](../how-it-works.md#cycle), even if
several fans (or `function` curves) use it.
Keep in mind though that the control algorithm of the fan also smooths the curve value (the default one has a time
constant of 2 seconds), which adds lag to the PID loop. Use `controlAlgorithm: direct` for fans with a PID curve to
apply its value directly.

`setPoint` is the target temperature.

The curve computes its error as `setPoint - temperature`, so a temperature above the `setPoint` gives a negative
error. To cool, the gains must therefore be negative, like in the example above: then the curve value rises with the
temperature. fan2go warns if all non-zero gains are positive (the curve value then falls when it gets hotter), but
accepts it for heating use cases.

See: [PID controller on Wikipedia](https://en.wikipedia.org/wiki/Proportional%E2%80%93integral%E2%80%93derivative_controller)
for more information on what a PID controller is.

## Function

To create more complex curves you can combine existing curves using a curve of type `function`:

```yaml
curves:
  - id: case_avg_curve
    function:
      # Type of aggregation function to use, one of: minimum | maximum | average | delta | sum | difference
      type: average
      # A list of curve IDs to use
      curves:
        - cpu_curve
        - mainboard_curve
        - ssd_curve
```
