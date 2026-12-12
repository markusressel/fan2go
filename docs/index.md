# fan2go

fan2go is a daemon that controls the fans of your computer. You tell it which temperature each fan should follow,
and it sets the fan speeds from curves you define. It runs on Linux, as a systemd service.

![Two curves combined by their maximum give 55 %, which fan2go scales to the PWM range it measured for the fan](images/overview.svg)

## What it can control

- Fans and temperature sensors of the mainboard, the CPU and AMD GPUs: everything the kernel exposes as hwmon
  devices (what `sensors` of lm-sensors shows).
- Fans and the temperature of NVIDIA GPUs, through NVML.
- Disk temperatures of SATA and NVMe drives.
- Anything else through a file or a command of your own, e.g. a fan controller on USB.

## How it works

A configuration has three lists. **Fans** are the fans fan2go controls, **sensors** are the temperatures it reads, and
**curves** connect them: a curve turns a temperature into a fan speed.

```yaml
fans:
  - id: cpu
    hwmon:
      platform: nct6798   # the chip on the mainboard, as `fan2go detect` shows it
      rpmChannel: 1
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
      min: 40             # slowest at 40 °C
      max: 80             # full speed at 80 °C
```

`cpu` is a fan, `cpu_package` a sensor and `cpu_curve` a curve. The first time fan2go sees a fan, it measures how it
responds: the lowest speed at which it still spins, and its speed at each PWM value. From then on it reads the sensors
continuously and sets each fan to the speed of its curve. [How fan2go works](how-it-works.md) explains each step.

## Features

- Curves of several kinds: linear, steps, PID, and functions that combine other curves (e.g. the maximum of the CPU
  and the GPU curve).
- Device paths that stay the same after a reboot, and control that continues after a resume from suspend.
- Safe defaults: when a sensor fails or fan2go stops, it hands each fan back to the state it found it in, usually the
  automatic control of the BIOS. A fan whose original state is unknown runs at full speed instead.
- Notifications on the desktop when something goes wrong.
- A Prometheus exporter, and an optional API with an event stream for tools like
  [fan2go-tui](https://github.com/markusressel/fan2go-tui), a terminal UI.

## Where to start

- New here? [Install fan2go](getting-started/install.md), then follow [First steps](getting-started/first-steps.md).
- Looking for an option? [Configuration](configuration/index.md) lists them all, with their defaults.
- Something doesn't work? See the [FAQ](guides/faq.md).
- Want to know why fan2go does what it does? The [design documents](development/index.md) explain the decisions.
