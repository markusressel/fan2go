# Commands

`fan2go` without a command runs the daemon. The other commands look at your hardware and your config, and let you
test a fan by hand.

| Command | What it does | Works while the daemon runs | Needs root |
|---|---|---|---|
| [`fan2go`](#the-daemon) | Runs the daemon, which controls the fans | - | yes |
| [`fan2go detect`](#detect) | Lists the fans and sensors of your hardware | yes | no |
| [`fan2go config validate`](#config-validate) | Checks the config file | yes | no |
| [`fan2go sensor --id <id>`](#sensor) | Reads a sensor once | yes | no |
| [`fan2go curve list`](#curve-list) | Prints the configured curves | yes | no |
| [`fan2go fan --id <id> rpm`](#read-and-set-the-speed) | Reads the RPM of a fan | yes | no |
| [`fan2go fan --id <id> speed [0..255]`](#read-and-set-the-speed) | Reads or writes the PWM value of a fan | reading only | to write |
| [`fan2go fan --id <id> mode [<mode>]`](#read-and-set-the-speed) | Reads or writes the control mode of a fan | reading only | to write |
| [`fan2go fan --id <id> curve`](#print-fan-curve-data) | Prints the PWM limits and the measured RPM curve of a fan | yes | yes |
| [`fan2go fan --id <id> init`](#re-run-the-fan-analysis) | Runs the fan analysis of a fan again | no | yes |
| [`fan2go fan --id <id> reset`](#reset-a-fan) | Deletes the saved data of a fan | no | yes |
| [`fan2go version`](#version) | Prints the version | yes | no |
| [`fan2go completion <shell>`](#completion) | Prints a shell completion script | yes | no |

"Needs root" is what the default setup needs: writing to a fan needs write access to its sysfs files, and the
database (`dbPath`, `/var/lib/fan2go/fan2go.db` by default) belongs to root.

The output on stdout is for humans and can change in any release (see
[RELEASING.md](https://github.com/markusressel/fan2go/blob/master/RELEASING.md)). Scripts should use the
[exit codes](#exit-codes), and the [REST API](api.md) for values.

The readings, RPM values and versions in the example outputs on this page are examples.

## Global flags

Every command takes these flags:

```shell
$ fan2go --help
...
Flags:
  -c, --config string           config file (default: the first fan2go.yaml found in ./, $HOME/ and /etc/fan2go/)
  -h, --help[=true|false]       help for fan2go
      --no-color[=true|false]   Disable all terminal output coloration
      --no-style[=true|false]   Disable all terminal output styling
  -v, --verbose[=true|false]    More verbose output
```

`fan2go <command> --help` describes a command and its flags.

## The daemon

```shell
sudo fan2go -c /etc/fan2go/fan2go.yaml
```

- `fan2go` without a command loads the config, analyzes new fans and then controls all configured fans.
- `-c` sets the config file. Without it, fan2go uses the first `fan2go.yaml` it finds (see
  [Configuration](../configuration/index.md)).
- Stop it with Ctrl+C or `SIGTERM`. It hands every fan back as configured by `controlMode.onExit`.
- Usually the systemd unit runs it, see [Running fan2go](../guides/service.md). That page also explains how to
  reload the config.

## detect

```shell
$ fan2go detect
=========== hwmon: ============

> Platform: nct6798-isa-0290
 Fans     Index  PWM Channel  RPM Channel  Label        RPM   PWM  Mode    Quirks
          1      1            1            hwmon4/fan1  0     153  Manual  -
          2      2            2            hwmon4/fan2  1223  104  Manual  -
 Sensors  Channel  Label                  Value
          1        SYSTIN (temp1_input)   41000
```

`detect` lists the fans and sensors of every hwmon device and NVIDIA GPU.
[First steps](../getting-started/first-steps.md#find-your-fans-and-sensors) shows how to use them in a config.

- `Platform` is the name to use as `platform` in the config. If the name in `sensors` differs, it follows in
  brackets, e.g. `nct6798-isa-0290 (sensors: ...)`. Both work.
- Fans: `Index`, `PWM Channel` and `RPM Channel` identify the fan on the device. `RPM` and `PWM` are the current
  readings, `Mode` is the control mode (`Auto`, `Manual`, `Disabled` or `Unknown`). `Quirks` is the id of the
  [known hardware quirks](hardware-quirks.md) entry of the device, `-` if it has none. A value that can't be read is
  `N/A`.
- Sensors: `Value` is the raw reading in millidegrees Celsius (`41000` is 41 °C).
- NVIDIA GPUs have their own section with the columns `Index`, `Label`, `PWM`, `RPM` and `Mode` for fans.

## config validate

```shell
$ fan2go -c /etc/fan2go/fan2go.yaml config validate
  INFO    Using configuration file at: /etc/fan2go/fan2go.yaml
 SUCCESS  Config looks good! :)
```

- `config validate` loads and checks the config file like the daemon does on start. It doesn't touch a fan.
- For hwmon fans of a device with a [known hardware quirks](hardware-quirks.md#tips-and-warnings-in-config-validate)
  entry, it also prints tips and warnings. They don't make the validation fail.
- An invalid config prints the error and exits with code 78:

```shell
$ fan2go config validate
  INFO    Using configuration file at: /etc/fan2go/fan2go.yaml
Error: configuration validation failed: curve x: sub-configuration for curve is missing, use one of: linear | staircase | pid | function
$ echo $?
78
```

## sensor

```shell
$ fan2go sensor --id cpu_package
46.0 °C
```

- `sensor` reads the sensor once and prints the value in degrees Celsius (the raw value in millidegrees divided by
  1000).
- It prints a single reading, not the moving average that the curves use.
- `--id` (`-i`) is the `id` of the sensor in the config, and it is required.

## curve list

```shell
$ fan2go curve list --id cpu_curve
  ID         Type    Sensor
  cpu_curve  Linear  cpu_package

 80.00 ┤                                                                                             ╭─────
 77.33 ┤                                                                                 ╭───────────╯
 74.67 ┤                                                                     ╭───────────╯
 72.00 ┤                                                         ╭───────────╯
 69.33 ┤                                             ╭───────────╯
 66.67 ┤                                 ╭───────────╯
 64.00 ┤                             ╭───╯
 61.33 ┤                         ╭───╯
 58.67 ┤                      ╭──╯
 56.00 ┤                  ╭───╯
 53.33 ┤              ╭───╯
 50.67 ┤           ╭──╯
 48.00 ┤       ╭───╯
 45.33 ┤    ╭──╯
 42.67 ┤╭───╯
 40.00 ┼╯
                                                 Temp / Curve Value
```

- `curve list` prints the configuration of all curves, or of the curve given with `--id`.
- It doesn't evaluate the curves and doesn't read a sensor.
- For a `linear` curve with `steps`, the graph shows the steps: the y axis is the temperature in °C, the x axis the
  curve value (0..255). The example is `cpu_curve` of the
  [example configuration](https://github.com/markusressel/fan2go/blob/master/fan2go.yaml).
- Other curves get a table of their settings, e.g. the `function` and its curves for a `function` curve.

## fan

All `fan` commands need the `id` of the fan in the config, with `--id` (`-i`). Without it, they print their usage
and `Error: required flag(s) "id" not set`, and exit with 1.

### Read and set the speed

To test a fan by hand, stop the daemon, switch the fan to manual control, set a PWM value and read the RPM:

```shell
$ sudo systemctl stop fan2go
$ sudo fan2go fan --id cpu mode pwm
Manual PWM control, gives fan2go control (1)
$ sudo fan2go fan --id cpu speed 100
$ fan2go fan --id cpu speed
100 (39 %)
$ fan2go fan --id cpu rpm
546 RPM
$ sudo fan2go fan --id cpu mode auto
Automatic control by integrated hardware (2)
$ sudo systemctl start fan2go
```

Some drivers ignore or reject a PWM value while the fan is in automatic mode, so
switch it to `pwm` first and back to `auto` when you are done.

- `fan speed` without a value prints the current PWM value and its percentage of 255, e.g. `128 (50 %)`.
- `fan speed <value>` writes a raw PWM value (0..255) as it is. It doesn't use the `minPwm`..`maxPwm` scaling and
  the `pwmMap` of the fan. It prints nothing.
- `fan mode` without a value prints the current control mode. `fan mode <value>` sets it and prints the new mode:
  `Manual PWM control, gives fan2go control (1)`, `Automatic control by integrated hardware (2)` or
  `No control, 100% all the time (0)`. The value is `auto`, `pwm`, `disabled`, or the `pwm_enable` value `0`
  (disabled), `1` (pwm) or `2` (auto).
- `fan rpm` reads the RPM once and prints it, e.g. `1200 RPM`.
- `fan speed <value>` and `fan mode <value>` refuse to run while the daemon runs with the same `dbPath`: the daemon
  controls the fans and would overwrite the value on its next update. Stop it first, or change the config of the fan
  (its curve, `minPwm`/`maxPwm` or `controlMode`) instead.
- Reading works while the daemon runs.
- If the fan can't provide the value, the command prints an error to stderr and exits with code 69. This happens for
  `fan rpm` on a fan without an RPM sensor, for `fan speed` on a fan whose PWM value can't be read back, and for
  `fan mode` on a fan whose mode can be set but not read, e.g. a cmd fan with `setMode` and without `getMode`. A
  failed read exits with 1.
- `fan mode auto` and `fan mode disabled` also exit with 69 on a fan without a control mode: a file fan, or a cmd fan
  without `setMode`.

### Print fan curve data

The fan analysis measures the RPM of each new fan at each PWM value and saves this RPM curve in the database.
`fan curve` prints it:

```shell
$ sudo fan2go fan --id cpu curve
cpu

  Min PWM             30
  Start PWM           30
  Max PWM             255
  Max PWM Rule        fullRange: the full range
  Measured Start PWM  -
  Measured Max PWM    -

No fan curve data yet...

$ sudo fan2go fan --id in_front curve
in_front

  Min PWM             0
  Start PWM           0
  Max PWM             194
  Max PWM Rule        saturation: the lowest PWM value with 98% of the peak RPM
  Measured Start PWM  0
  Measured Max PWM    194

 1994 ┤                                                                          ╭────────────────────────
 1900 ┤                                                                       ╭──╯
 1805 ┤                                                                  ╭────╯
 1711 ┤                                                             ╭────╯
 1616 ┤                                                        ╭────╯
 1522 ┤                                                    ╭───╯
 1427 ┤                                               ╭────╯
 1333 ┤                                          ╭────╯
 1238 ┤                                    ╭─────╯
 1144 ┤                               ╭────╯
 1049 ┤                         ╭─────╯
  955 ┤                   ╭─────╯
  860 ┤             ╭─────╯
  766 ┤       ╭─────╯
  671 ┤ ╭─────╯
  577 ┼─╯
                                               RPM / PWM (256 points)
```

- The table shows the `minPwm`, `startPwm` and `maxPwm` the fan runs with, the rule that gives its `maxPwm`, and
  the values the fan analysis measured (`-` if none).
- The PWM values in the table and on the x axis are target values (before the `pwmMap`, see the
  [glossary](../development/interfaces.md#glossary)). The y axis is RPM.
- With `--verbose`, the command also prints the saved RPM curve as JSON (target PWM value: RPM).
- It reads the database, so it needs root. Without root, it can't open the database and prints
  `No fan curve data yet...`. It works while the daemon runs.

### Re-run the fan analysis

```shell
$ sudo systemctl stop fan2go
$ sudo fan2go fan --id cpu init
$ sudo systemctl start fan2go
```

- `fan init` runs the fan analysis of one fan again: it measures the `setPwmToGetPwmMap` (unless a known
  hardware quirk formula gives it), the `pwmMap` and the RPM
  curve. The saved data is replaced only if the analysis succeeds. At the end, it prints the result like
  [`fan curve`](#print-fan-curve-data).
- The analysis stops the fan for a while, so watch the temperatures while it runs.
- Afterwards, it hands the fan back as configured by `controlMode.onExit`, also after an error or Ctrl+C.
- It refuses to run while the daemon uses the same database.
- `--assume-pwm-map-identity` skips the measurement of the `setPwmToGetPwmMap` and assumes that every PWM value reads
  back as written. It only applies to this run (see
  [Known hardware quirks](hardware-quirks.md#precedence-and-config)).
- `-e`, `--fan-response-delay` (default: `fanResponseDelay` of the config, which is `2s` if not set) is how long to wait
  before checking that the fan responded to a change. It needs a unit, e.g. `2s` or `500ms`.

See [Re-running the analysis](../how-it-works.md#re-running-the-analysis) for when to use it.

### Reset a fan

```shell
$ sudo systemctl stop fan2go
$ sudo fan2go fan --id cpu reset
$ sudo systemctl start fan2go
```

- `fan reset` deletes the saved analysis data of the fan. The daemon analyzes the fan again on its next start.
- When fan2go takes control of a fan, it saves the original state of the fan (its control mode and PWM value) in
  the database, and deletes it after it handed the fan back. If fan2go was killed, crashed or its restore failed,
  the saved state is still there. `fan reset` then hands the fan back to that state first, like on exit (with the
  `controlMode.onExit` saved with it). It deletes the saved state even if that fails.
- This also works for a fan that is no longer configured or whose device can't be found: use the id from the
  warning the daemon logs on start. The analysis data of a configured fan whose device can't be found is not
  deleted.
- It refuses to run while the daemon uses the same database.

## version

```shell
$ fan2go version
1.0.0
$ fan2go version --long
1.0.0-1a2b3c4
```

`version` prints the version of fan2go. `-l`, `--long` adds the commit, and `--verbose` adds the commit and the build
date.

## completion

```shell
fan2go completion bash | sudo tee /etc/bash_completion.d/fan2go
```

`completion` prints a completion script for `bash`, `fish`, `powershell` or `zsh`.
`fan2go completion <shell> --help` explains how to load it in that shell.

## Exit codes

| Code | Meaning |
|------|---------|
| 0    | fan2go stopped normally (e.g. after `SIGINT` or `SIGTERM`), or the command succeeded |
| 1    | Any other error, e.g. no configured fan could be found, or an invalid command line |
| 69   | Not supported: a command that prints a single value can't read it because the device doesn't provide it, e.g. `fan2go fan --id <id> rpm` for a fan without an RPM sensor. Also `fan mode auto` for a fan without a control mode |
| 78   | Config error: the config file can't be found, read, parsed or validated, its curves can't be set up (e.g. a curve dependency cycle), the `dbPath` directory isn't writable, or the daemon finds a database written by a newer fan2go version |

The codes are the same for the daemon and for the other commands, e.g. `fan2go config validate` exits with 78 for an
invalid config. The provided systemd unit doesn't restart fan2go after a config error, since a restart can't fix
it. "No fan could be found" is not a config error: the hardware may just not be available yet (e.g. a driver that is
loaded late), so systemd restarts fan2go after it.
