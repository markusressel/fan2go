# External commands

A `cmd` fan or sensor runs a program of yours instead of reading sysfs: for example a script around `liquidctl`,
`nvidia-settings` or `ipmitool`. This page covers what the program must print, which user it runs as, which programs
fan2go agrees to run, and why a script that works in your shell can fail under the systemd unit. The keys are described in
[Fans](../configuration/fans.md#cmd) and [Sensors](../configuration/sensors.md#cmd).

## What the command must print

fan2go reads the standard output of the command. It removes leading and trailing newlines, and the rest must be a
single number: no unit, no spaces, no second line. Standard error is not part of the value; if the command fails, fan2go logs it. A command that exits with a code other
than 0, prints something else or runs longer than its `timeout` (default: 2s) counts as failed.

| Command | Gets | Must print |
|---|---|---|
| sensor `cmd` | the `args` as configured | the value in milli-units, e.g. `45500` for 45.5 °C |
| fan `setPwm` | `%pwm%` in `args`, replaced by the PWM value (0..255, after the `pwmMap` of the fan if it has one) | nothing, the output is ignored |
| fan `getPwm` | the `args` as configured | the current PWM value, 0..255 |
| fan `getRpm` | the `args` as configured | the current RPM, 0 or more |
| fan `setMode` | `%mode%` in `args`, replaced by `pwm` (manual control), `auto` or `disabled` | nothing, the output is ignored |
| fan `getMode` | the `args` as configured | the current mode: `pwm`, `auto` or `disabled` (or `1`, `2`, `0`) instead of a number |

Numbers with decimals are accepted; for `getPwm` and `getRpm` the decimal part is dropped. `NaN` and `Inf` count as a
failed reading.

If `fan2go detect` lists your device, use a hwmon fan or sensor instead of a command. The `nzxt-kraken2` driver of
Linux 5.13 and newer, for instance, exposes the liquid temperature of the Kraken X42, X52, X62 and X72.

A script that sets the fan speed of an NZXT Kraken with `liquidctl`, which takes a percentage. It needs a
model with a `fan` channel (Kraken X42, X52, X62, X72, Z53, Z63, Z73); the X53, X63 and X73 only have `pump`:

```sh
#!/bin/sh
# $1: the PWM value from fan2go (0..255)
exec liquidctl --match kraken set fan speed $(( $1 * 100 / 255 ))
```

Install it owned by root and not writable by anyone else (see [Which files fan2go runs](#which-files-fan2go-runs)):

```shell
sudo install -m 755 -o root -g root kraken-fan.sh /usr/local/bin/kraken-fan
```

and use it as `exec`, with `%pwm%` as its argument:

```yaml
fans:
  - id: kraken
    cmd:
      setPwm:
        exec: /usr/local/bin/kraken-fan
        args: [ "%pwm%" ]
        # liquidctl opens the USB device of the cooler, which only root may open: run it as root, or give the
        # fan2go user access to the device instead (see "Which user a command runs as")
        runAsRoot: true
    curve: liquid_curve
```

A sensor script works the same way: it prints the value in milli-units.

`liquidctl` also needs access to the USB device under the systemd unit, see
[Running under systemd](#running-under-systemd).

## Automatic control of the device

Some devices control their fans on their own until a program takes over, e.g. servers and many laptops. Tell fan2go how
to switch between the two with `setMode`, so that the device controls the fan again when fan2go stops or a sensor
fails. This script (untested) does it for older Dell PowerEdge servers with `ipmitool`:

```sh
#!/bin/sh
# $1: the mode from fan2go
case "$1" in
  pwm)  exec ipmitool raw 0x30 0x30 0x01 0x00 ;;
  auto) exec ipmitool raw 0x30 0x30 0x01 0x01 ;;
  *)    echo "unknown mode: $1" >&2; exit 1 ;;
esac
```

Use it as `setMode`, next to the script that sets the speed (`server-fan-speed` here):

```yaml
fans:
  - id: server
    cmd:
      setPwm:
        exec: /usr/local/bin/server-fan-speed
        args: [ "%pwm%" ]
        runAsRoot: true
      setMode:
        exec: /usr/local/bin/server-fan-mode
        args: [ "%mode%" ]
        runAsRoot: true
    curve: cpu_curve
```

- fan2go sets `pwm` before its first PWM value, and `auto` when it hands the fan back. If the device can report its
  mode, add `getMode`: fan2go then restores the mode the fan had before instead of always `auto`, and sets `pwm` again
  if another program changes the mode.
- `disabled` means that nothing controls the fan, which usually makes it run at full speed. Your script only needs it
  if the config sets it in [`controlMode`](../configuration/fans.md#on-exit), or if your `getMode` can print it.
- The command must exit with a code other than 0 if it can't set the mode. If `pwm` fails, fan2go doesn't control the
  fan. If `auto` fails, it sets the fan to full speed. Without `getMode`, it sets the PWM value the fan had before
  instead, if `getPwm` could read it.
- Under the systemd unit, `ipmitool` also needs access to its device, see
  [Running under systemd](#running-under-systemd).

Try it with the daemon stopped: `sudo fan2go fan --id server mode auto`.

!!! warning "Set the mode to `auto` once before you add `getMode`"

    If a script switched the device to manual control earlier, `getMode` reports `pwm` when fan2go starts, and fan2go
    restores that manual mode every time it stops. Run the command above once, then start fan2go.

## Which user a command runs as

The systemd unit runs fan2go as root, because writing PWM values to sysfs needs root. fan2go doesn't run your commands
as root: it starts them as the user `fan2go`, which has no more rights than any other user. A bug in a script, or a
script that someone else could change, then can't take over the system. A command that needs root asks for it with
`runAsRoot: true`:

```yaml
sensors:
  - id: ssd
    cmd:
      exec: /usr/local/bin/ssd-temp
      # smartctl needs root for the SMART commands
      runAsRoot: true
```

`runAsRoot` is a key of each command (`setPwm`, `getPwm`, `getRpm`, `setMode`, `getMode` of a fan, `cmd` of a sensor), so a fan can read its
RPM as `fan2go` and set its speed as root.

- The Arch Linux, deb and rpm packages create the user `fan2go` (with `systemd-sysusers`). For the binary or a build
  of your own, create it yourself:
  `sudo useradd --system --no-create-home --shell /usr/sbin/nologin fan2go`.
- If a command runs as `fan2go` and the user doesn't exist, the config is invalid and fan2go exits with code 78:
  `cmdUser: user fan2go doesn't exist. ...`
- The command gets the groups of the user and its `HOME`, `USER` and `LOGNAME`. The rest of the environment is the one
  of fan2go.
- The global key `cmdUser` sets another user. It can't be root or in the group root: use `runAsRoot` instead. Groups
  like `disk` or `docker` give a user rights close to root, don't add the user to them.
- If fan2go itself doesn't run as root, e.g. `fan2go sensor` started by a regular user, it can't switch users, and
  commands run as the user that started fan2go.

What a command can do as `fan2go`:

| Works as `fan2go` | Needs root (or access to the device, see below) |
|---|---|
| `nvidia-smi` (the `/dev/nvidia*` devices are usually readable by everyone) | writing to sysfs, e.g. a `pwm` file |
| reading hwmon and other sysfs files, e.g. `fan1_input` | EC tools such as `nbfc` and `ectool` |
| scripts that compute or combine values | `smartctl`, `hddtemp` (the `drivetemp` kernel module offers disk temperatures as hwmon sensors without root) |
| tools that talk to a local service over a socket | `liquidctl` and `ipmitool` on the local BMC (`/dev/hidraw*`, `/dev/ipmi0`) |
| | `nvidia-settings` (needs the X server, see [Running under systemd](#running-under-systemd)) |

If a tool only needs one device, give the `fan2go` group access to that device instead of `runAsRoot`, with a udev
rule, e.g. `/etc/udev/rules.d/70-fan2go.rules` for an NZXT cooler (USB vendor `1e71`) and the local BMC:

```
SUBSYSTEM=="hidraw", ATTRS{idVendor}=="1e71", MODE="0660", GROUP="fan2go"
KERNEL=="ipmi[0-9]*", MODE="0660", GROUP="fan2go"
```

Then run `sudo udevadm control --reload && sudo udevadm trigger`.

!!! note "Upgrading from 0.16"

    Before 1.0.0, all commands ran as root. A command that needs root fails as `fan2go`: fan2go logs the error of the
    command with `(it ran as user fan2go: set runAsRoot: true on the command if it needs root)`. Add
    `runAsRoot: true` to that command, or give `fan2go` access to the device. Without the packages, create the user
    first (see above), or fan2go exits with code 78. An own copy of the systemd unit needs the new
    `CapabilityBoundingSet=` and `SystemCallFilter=@setuid` lines of the current unit.

## Which files fan2go runs

So that no other user can change what fan2go runs, fan2go runs `exec` only if the file (after resolving symlinks):

- is owned by root (uid 0),
- is not writable by its group, unless the group is root, and
- is not writable by others.

Otherwise the command fails with an error like `cannot execute /usr/local/bin/kraken-fan: owner is not root`.

Every file that an argument in `args` names must pass the same check, because an interpreter runs a script given as
argument. That is an argument that is a path (a relative one is taken from the working directory of fan2go, `/` under
the systemd unit), the absolute path after the first `=` (`--file=/path`), or an absolute path attached to a short
option (`-r/path`). Directories and devices owned by root (like `/dev/null`) are not checked. Otherwise the command
fails with an error like `cannot execute /usr/bin/bash: argument /home/user/fan.sh: owner is not root`. This also
applies to data files, e.g. `sensors -c /home/user/sensors.conf`: install them owned by root, too.

`exec` is not looked up in `PATH`: give its absolute path, e.g. `/usr/bin/nvidia-settings`, not `nvidia-settings`.

!!! warning "fan2go can't see every file a command reads"

    fan2go doesn't check paths inside an argument (`bash -c "source /home/user/lib.sh"`), files that the program or
    script opens on its own, or the directories above a file. If one of those is writable by a user, that user can run
    anything as the user the command runs as: as root, if it sets `runAsRoot`. Make the script itself the `exec`: give it a
    shebang line (`#!/bin/sh`), install it owned by root with mode 755, as in the example above, and keep the files
    it reads just as protected.

If the config has a `cmd` fan or sensor, the config file decides what fan2go runs, and which commands run as root, so it
must pass the same check.
Otherwise fan2go exits with code 78. The daemon logs:

```
config file '/etc/fan2go/fan2go.yaml' has invalid permissions: owner is not root
```

`fan2go config validate` prints the same message after `Error: configuration validation failed: `.

## Side effects

Commands run often: a sensor command at every sensor reading, `getPwm` and `getRpm` while fan2go monitors the fan,
and `setPwm` whenever the PWM value changes. `getMode` runs about every 10 seconds, and more often after an
unexpected mode or a failed `setPwm`. `setMode` runs when fan2go takes control of the fan, hands it back, or finds
another mode.

- A command can wake up hardware. On a laptop with hybrid graphics, `nvidia-settings` can wake up the dedicated GPU,
  which uses much more power on battery.
- fan2go expects sensor values with little delay. Avoid long-running scripts and network calls with long timeouts.
- A command is killed and counts as failed after its `timeout` (default: 2s). fan2go warns if the `timeout` of a
  sensor command is not shorter than the [`sensorStaleTimeout`](../how-it-works.md#sensor-failures): the sensor value
  would become stale while the command is still running.
- Each command runs in its own process group. On timeout, the whole process group is killed, including processes the
  command started in the background.
- A command that starts a long-running background process (e.g. a daemon) and exits in time is not killed. If the
  background process keeps the command's output open, fan2go uses the output shortly after the command has exited
  and closes its end. Redirect the output of the background process (e.g. to `/dev/null`).

## Running under systemd

The commands of `cmd` fans and sensors run inside the sandbox of the [systemd unit](service.md#systemd), so
a script that works in a shell may fail under the unit. These restrictions may affect them:

- `PrivateTmp=true` gives fan2go its own, empty `/tmp`, and `ProtectHome=true` hides `/home`, `/root` and
  `/run/user`. Scripts that need the X server (e.g. `nvidia-settings`, which needs `/tmp/.X11-unix` and an
  `.Xauthority` file) or files in a home directory may fail.
- Device access is limited to the devices the unit allows (`DeviceAllow=`). Tools that talk to USB or HID devices,
  e.g. `liquidctl`, need access to them (e.g. `DeviceAllow=char-hidraw rw` and `DeviceAllow=char-usb_device rw`).
  `ipmitool` on the local BMC (in-band, `/dev/ipmi0`) needs `DeviceAllow=char-ipmidev rw`.
- For some Corsair devices, `liquidctl` stores state in `/run/liquidctl`, which the unit makes read-only. A drop-in
  with `RuntimeDirectory=liquidctl` creates it as writable for root, so for a command with `runAsRoot` (untested;
  systemd adds it to the `fan2go` directory of the unit).
- The network restriction of the unit (only localhost) applies to commands, too, e.g. to `ipmitool -I lanplus`.
- `NoNewPrivileges=true` and the limited capabilities (`CapabilityBoundingSet=`) keep commands from gaining
  privileges: `sudo`, `su` or `runuser` don't work in scripts. Use `runAsRoot` instead.
- The system call filter (`SystemCallFilter=`) and `MemoryDenyWriteExecute=true` may break some tools, e.g. runtimes
  with a JIT compiler or code that uses libffi closures.
- The file system is read-only except for the paths listed in [Systemd](service.md#systemd) and the private `/tmp`
  and `/var/tmp`.
- `MemoryMax=256M` and `TasksMax=512` include the commands.

Lift what your commands need with a drop-in (`sudo systemctl edit fan2go`), not by editing the unit file, which is
replaced on the next package upgrade. For example:

```ini
[Service]
# scripts in /root or /home
ProtectHome=false
# liquidctl
DeviceAllow=char-hidraw rw
DeviceAllow=char-usb_device rw
# liquidctl keeps state in /run/liquidctl for some Corsair devices (untested)
RuntimeDirectory=liquidctl
# ipmitool on the local BMC
DeviceAllow=char-ipmidev rw
```

Then restart fan2go with `sudo systemctl restart fan2go`.
