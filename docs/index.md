# fan2go

fan2go is a daemon that controls the fans of your computer. You tell it which temperature each fan should follow,
and it sets the fan speeds from curves you define. It runs on Linux, usually as a systemd service. It needs root,
because it writes the fan settings.

<figure markdown="span">
  ![fan2go-tui showing the RPM curves that fan2go measured for two fans, with the current PWM value and speed of each](images/tui.png)
  <figcaption>fan2go-tui, a terminal UI for fan2go. It is a separate program that talks to the daemon over its API.</figcaption>
</figure>

## What it can control

- Fans and temperature sensors of the mainboard, the CPU and AMD GPUs: everything the kernel exposes as hwmon
  devices, which is what `sensors` of lm-sensors shows.
- Fans and the temperature of NVIDIA GPUs, through NVML.
- Disk temperatures of SATA and NVMe drives.
- Anything else through a file or a command of your own, e.g. a fan controller on USB.

fan2go can only control a fan whose speed the kernel lets programs set. Many laptops don't: their embedded controller
runs the fans, and `fan2go detect` shows them without a PWM value (`N/A`) or not at all. ThinkPads need the kernel
module option `thinkpad_acpi fan_control=1` first. [Known hardware quirks](reference/hardware-quirks.md) lists devices
that need such options or behave differently.

## How it works

A configuration has three lists: **fans** to control, **sensors** to read, and **curves** that turn a temperature
into a fan speed.

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798   # the chip on the mainboard: part of its name in `fan2go detect`
      rpmChannel: 1
    neverStop: true       # never stop this fan
    curve: cpu_curve

sensors:
  - id: cpu_package
    hwmon:
      platform: coretemp
      channel: 1

curves:
  - id: cpu_curve
    linear:
      sensor: cpu_package
      min: 40             # at 40 °C and below, the fan runs at its lowest speed
      max: 80             # at 80 °C and above, it runs at full speed
```

`cpu` is a fan, `cpu_package` a sensor and `cpu_curve` a curve. [First steps](getting-started/first-steps.md) walks
you through writing this for your own machine, and [How fan2go works](how-it-works.md) explains what fan2go does with
it.

## Features

- Curves of several kinds: `linear`, `staircase`, `pid`, and `function`, which combines other curves (e.g. the
  maximum of the CPU and the GPU curve).
- Several sensors can be combined into one, e.g. the hottest of several disks.
- The first time it sees a fan that has an RPM sensor, it measures the lowest PWM value at which the fan still spins,
  and how its speed rises above that. Any curve value above 0 then makes the fan spin.
- When it stops, or a sensor fails, it hands each fan back to the state it found it in, usually the automatic control
  of the BIOS. A fan whose original state is unknown runs at full speed instead.
- It applies changes to the config file without a restart.
- Device paths that stay the same after a reboot.
- It takes the fans back after a resume from suspend, when the BIOS has reset them.
- Notifications on the desktop when something goes wrong.
- A Prometheus exporter, and an optional API with an event stream for tools like
  [fan2go-tui](https://github.com/markusressel/fan2go-tui).

## Where to start

- New here? [Install fan2go](getting-started/install.md), then follow [First steps](getting-started/first-steps.md).
- Looking for an option? [Configuration](configuration/index.md) lists them all, with their defaults.
- Something doesn't work? See the [FAQ](guides/faq.md).
- Want to know why fan2go does what it does? The [design documents](development/index.md) explain the decisions.
