# Curves

Each entry under `curves:` turns one or more temperatures into a speed for the fans that use it. A fan names its curve
with `curve:`. A `linear`, `staircase` or `pid` curve names its sensor with `sensor:`; a `function` curve combines
other curves.

## Which type?

| You want | Type |
|---|---|
| Off up to 40 °C, full speed at 75 °C, a straight line in between | [`linear`](#linear) with `min` and `max` |
| A line with bends, e.g. quiet up to 60 °C, then steep | [`linear`](#linear) with `steps` |
| A few fixed speeds instead of a ramp | [`staircase`](#staircase) |
| Hold a temperature, e.g. 60 °C | [`pid`](#pid) |
| Follow the hotter of CPU and GPU | [`function`](#function) with `type: maximum` |

## Linear

```yaml
curves:
  - id: cpu_curve
    linear:
      # the sensor whose temperature the curve follows
      sensor: cpu_package
      # at or below 40 °C: 0, the fan stops
      min: 40
      # at or above 75 °C: 255, full speed
      max: 75
```

`cpu_curve` is the curve and `cpu_package` its sensor. Between `min` and `max`, the curve value rises in a straight
line from 0 to 255. At or below `min`, it is 0, which stops the fan, unless the fan has `neverStop: true` (see
[Never stop and kick start](fans.md#never-stop-and-kick-start)). `max` must be greater than `min`.

The temperatures of a curve (`min`, `max`, the temperatures of `steps`) are whole °C. fan2go cuts the decimals off a
`min` or `max` (`40.5` is 40) and rejects decimals in the temperatures of `steps`.

For a line with bends, set `steps` instead: each step is a temperature and the curve value at that temperature.
fan2go draws straight lines between the steps. Below the lowest step, the curve has the value of the lowest step;
above the highest, the value of the highest.

```yaml
curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      steps:
        # temperature (°C): curve value
        - 40: 0%    # off
        - 41: 1%    # 41 °C: the lowest speed of the fan (minPwm); below 41 °C it stays off
        - 50: 20%   # between 41 and 50 °C, the speed rises from 1% to 20%
        - 80: 100%  # full speed; at 65 °C, the fan runs at 60%
```

The same curve with values from 0 to 255:

```yaml
curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      steps:
        - 40: 0
        - 41: 1
        - 50: 50
        - 80: 255
```

With `steps`, `min` and `max` are ignored (with a warning).

To keep the fan from speeding up and slowing down while the temperature hovers around a steep part of the curve, a
linear curve can ignore small temperature drops:

```yaml
curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      # (optional) default: 0 (off)
      hysteresis:
        down: 3
      min: 40
      max: 80
```

A rising temperature is followed at once. When the temperature falls, the curve keeps the value of the last
temperature it used until the temperature is more than 3 °C below it. From then on, it uses the temperature plus
3 °C, so the fan slows down 3 °C later than it sped up.

`hysteresis.down` works with `min` and `max` and with `steps`, and may have decimals. It is in °C: fan2go divides
the sensor value by 1000 first, so for `cmd` and `file` sensors, which report milli-units, it is in their unit
divided by 1000 too.

## Staircase

A staircase curve keeps the speed fixed within each temperature range. The fan doesn't ramp up and down with small
changes of the temperature.

```yaml
curves:
  - id: staircase_curve
    staircase:
      sensor: cpu_package
      # (optional) default: 0 (off)
      hysteresis:
        # Only step down once the temperature has dropped at least 6 °C below the temperature of the current
        # step (e.g. from the 80 °C step at 74 °C or lower).
        # A number >= 0, in the same unit as linear hysteresis.down.
        down: 6
      steps:
        # temperature (°C): curve value
        - 40: 1
        - 50: 50
        - 80: 255
```

From 40 °C to below 50 °C, the curve value is 1; from 50 °C to below 80 °C, 50; from 80 °C on, 255. Below the lowest
step (40 °C here), the curve value is 0 (unlike a linear curve with `steps`), which stops the fan unless it has
`neverStop: true`. The temperatures are whole °C.

## PID

A PID curve changes the speed until the temperature reaches a target. It takes some tuning:

```yaml
curves:
  - id: pid_curve
    pid:
      sensor: cpu_package
      # the target temperature (°C)
      setPoint: 60
      p: -0.05
      i: -0.005
      d: -0.005
```

The curve computes its error as `setPoint - temperature`, so a temperature above the `setPoint` gives a negative
error. To cool, the gains must therefore be negative, like in the example: then the curve value rises with the
temperature. fan2go warns if all non-zero gains are positive (the curve value then falls when it gets hotter), but
accepts it for heating use cases. The error is in °C, and the gains turn it into a curve value, which stays within
0..255.

The other curve types use the moving average of the sensor readings (see
[Monitoring](../how-it-works.md#monitoring)); a PID curve doesn't. It uses the last successful reading
of the sensor, which is normally at most one `tempSensorPollingRate` old, and only advances when a new reading has
arrived, using the time between two readings for its I and D terms. Evaluating the curve more often than the sensor
is polled therefore doesn't change its result. The curve is evaluated once per [cycle](../how-it-works.md#cycle),
even if several fans (or `function` curves) use it.

The control algorithm of the fan smooths the curve value too (by default with a time constant of 2 seconds), which
adds lag to the PID loop. Set `controlAlgorithm: direct` without options on fans with a PID curve: it turns the
smoothing off (see [Smoothing](fans.md#smoothing)).

See
[PID controller on Wikipedia](https://en.wikipedia.org/wiki/Proportional%E2%80%93integral%E2%80%93derivative_controller)
for what a PID controller is.

## Function

A function curve combines the values of other curves. This one uses the higher of the values of `cpu_curve` and
`gpu_curve`, so the fan follows whichever component needs more cooling:

```yaml
curves:
  - id: case_curve
    function:
      type: maximum
      # the ids of the curves to combine, at least 2
      curves:
        - cpu_curve
        - gpu_curve
```

`type` is one of:

- `maximum`: the highest value.
- `minimum`: the lowest value.
- `average`: the average of the values.
- `sum`: the sum of the values, at most 255.
- `difference`: the first value minus all others, at least 0.
- `delta`: the highest value minus the lowest.

To follow the hottest of several disks with a single curve, combine their temperatures with a
[function sensor](sensors.md#function) instead.

## Speed values

A curve value is a speed from `0` to `255`, or from `0%` to `100%`. `0%` is 0, `1%` is 1, and from there on the
percentages rise in a straight line to `100%`, which is 255; so `20%` is about 50. `1%` is 1 and not 2.55 because 1
is the lowest speed of the fan (see below).

fan2go maps curve values onto the speed range of each fan, from its `minPwm` to its `maxPwm` (see
[Speed range](fans.md#speed-range)):

| Curve value | Fan |
|---|---|
| below 1 (`0`, `0%`) | off, unless the fan has `neverStop: true`: then it runs at `minPwm` |
| `1`..`255` / `1%`..`100%` | from `minPwm` to `maxPwm`, in a straight line |

So `1%` is the lowest speed at which the fan keeps spinning, and `100%` is full speed (PWM 255), unless the fan has
a `maxPwm` or uses its saturation point (`maxPwmRule: saturation`). With `useUnscaledCurveValues: true`, a fan uses the
curve values as PWM values without this mapping (see [Unscaled curve values](fans.md#unscaled-curve-values)). How
fan2go turns the result into the value it writes to the device is in [PWM mapping](fans.md#pwm-mapping).
