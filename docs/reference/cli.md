# Commands

Although fan2go is a fan controller daemon at heart, it also provides some handy cli commands to interact with the
devices that you have specified within your config.

## Overview

```shell
> fan2go help
fan2go is a simple daemon that controls the fans
on your computer based on temperature sensors.

Usage:
  fan2go [flags]
  fan2go [command]

Available Commands:
  completion  Generate the autocompletion script for the specified shell
  config      Configuration related commands
  curve       Curve related commands
  detect      Detect fans and sensors
  fan         Fan related commands
  help        Help about any command
  sensor      Print the current value of a sensor
  version     Print the version number of fan2go

Flags:
  -c, --config string           config file (default: the first fan2go.yaml found in ./, $HOME/ and /etc/fan2go/)
  -h, --help[=true|false]       help for fan2go
      --no-color[=true|false]   Disable all terminal output coloration
      --no-style[=true|false]   Disable all terminal output styling
  -v, --verbose[=true|false]    More verbose output

Use "fan2go [command] --help" for more information about a command.
```

## Fans interaction

```shell
> fan2go fan --id cpu speed 100

> fan2go fan --id cpu speed
100 (39 %)

> fan2go fan --id cpu rpm
546 RPM

> fan2go fan --id cpu mode
No control, 100% all the time (0)

> fan2go fan --id cpu mode auto
Automatic control by integrated hardware (2)
```

`fan speed <value>` and `fan mode <value>` refuse to run while the fan2go daemon runs with the same `dbPath`: the
daemon controls the fans and would overwrite the value on its next update. Stop the daemon first (e.g.
`sudo systemctl stop fan2go`), or change the config of the fan (its curve, `minPwm`/`maxPwm` or `controlMode`)
instead. Reading values works while the daemon runs: `fan speed` and `fan mode` without a value, `fan rpm` and
`fan curve`.

`fan speed` (without a value), `fan rpm` and `sensor` print the value with its unit, e.g. `128 (50 %)`, `1200 RPM`
and `46.0 °C`. `fan speed` reads and writes raw PWM values (0..255, the percentage is of 255): a value is written as it
is, without the `minPwm`..`maxPwm` scaling and the `pwmMap` of the fan. `fan mode <value>` takes `auto`, `pwm`,
`disabled` or the `pwm_enable` value `0` (disabled), `1` (pwm) or `2` (auto). The output of the CLI is meant for humans and can change in any release (see
[RELEASING.md](https://github.com/markusressel/fan2go/blob/master/RELEASING.md)); for programs, use the [REST API](api.md) or the event stream. If the fan can't provide the
value (`fan rpm` for a fan without an RPM sensor, `fan speed` for a fan whose PWM value can't be read back), the
command prints an error to stderr and exits with code 69 (see [Exit codes](#exit-codes)); a failed read exits with 1.

## Sensors

```shell
> fan2go sensor --id cpu_package
46.0 °C
```

`sensor` reads the sensor once and prints the value in degrees Celsius (the raw value in millidegrees divided by
1000), not the moving average the curves use.

## Print curves

`fan2go curve list` prints the configuration of all curves, or of the curve given with `--id`.

## Print fan curve data

For each newly configured fan **fan2go** measures its fan curve and stores it in a db for future reference. You can take
a look at this measurement using the following command:

```shell
> sudo fan2go fan --id cpu curve
cpu

  Min PWM             30
  Start PWM           30
  Max PWM             255
  Max PWM Rule        fullRange: the full range
  Measured Start PWM  -
  Measured Max PWM    -

No fan curve data yet...

> sudo fan2go fan --id in_front curve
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

The PWM values in the table and the x axis of the graph are target values (before the `pwmMap`, see the
[glossary](../development/daemon.md#glossary)), the y axis is RPM. With `--verbose`, the command also prints the saved RPM curve
as JSON.

## Exit codes

| Code | Meaning                                                                                                    |
|------|------------------------------------------------------------------------------------------------------------|
| 0    | fan2go stopped normally (e.g. after `SIGINT` or `SIGTERM`), or the command succeeded                       |
| 1    | Any other error, e.g. no configured fan could be found, or an invalid command line                         |
| 69   | Not supported: a command that prints a single value can't read it because the device doesn't provide it, e.g. `fan2go fan --id <id> rpm` for a fan without an RPM sensor |
| 78   | Config error: the config file can't be found, read, parsed or validated, its curves can't be set up (e.g. a curve dependency cycle), the `dbPath` directory isn't writable, or the daemon finds a database written by a newer fan2go version |

The codes are the same for the daemon and for the other commands, e.g. `fan2go config validate` exits with 78 for an
invalid config. fan2go isn't restarted by systemd after a config error, since a restart can't fix it. "No fan could be
found" is not a config error: the hardware may just not be available yet (e.g. a driver that is loaded late), so
systemd restarts fan2go after it.
