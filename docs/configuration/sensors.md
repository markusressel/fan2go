# Sensors

Each entry under `sensors:` is one temperature that curves can use. `fan2go detect` lists the sensors of your machine,
like the fans (see [First steps](../getting-started/first-steps.md#find-your-fans-and-sensors)).

```yaml
sensors:
  - id: cpu_package
    hwmon:
      platform: coretemp
      channel: 1
```

`cpu_package` is the sensor; a curve uses it with `sensor: cpu_package`. Each sensor has exactly one of the types
below.

## Which type?

- CPU, mainboard, AMD GPU: [`hwmon`](#hwmon), e.g. platform `coretemp` or `k10temp` for the CPU, `amdgpu` for an AMD
  GPU.
- NVIDIA GPU: [`nvidia`](#nvidia).
- SATA or NVMe drive: [`disk`](#disk), which finds the drive by its path in `/dev/disk/by-id/`, which doesn't
  change between boots.
- A value from somewhere else: [`file`](#file) reads a file, [`cmd`](#cmd) runs a program.
- Several sensors combined into one, e.g. the hottest of several disks: [`function`](#function).

## HwMon

```yaml
sensors:
  - id: cpu_package
    hwmon:
      # a regex for the platform shown by `fan2go detect`
      platform: coretemp
      # the Channel column of the sensor: the N of its tempN_input file
      channel: 1
```

`platform` is a regex for the name of the chip. It is case-insensitive and only has to match a part of the name, so
`coretemp`, `it8620` or `corsaircpro` is enough. The chip name printed by `sensors` (lm-sensors) works too, see
[Platform names](fans.md#platform-names).

`channel` is the number in the `Channel` column of `fan2go detect`. It is the N of the `tempN_input` file of the
sensor, so `channel: 1` reads `temp1_input`:

```shell
> Platform: coretemp-isa-0000
 Sensors  Channel  Label                       Value
          1        Package id 0 (temp1_input)  52000
          2        Core 0 (temp2_input)        49000
```

## NVIDIA

```yaml
sensors:
  - id: gpu_temp
    nvidia:
      # a regex for the device shown by `fan2go detect`, must not be empty
      device: nvidia-10DE2489-0800
```

An NVIDIA GPU has one temperature sensor. The `index` that `fan2go detect` shows is ignored and can be left out.

## Disk

Reads the temperature of a SATA or NVMe drive. The drive is found by its path in `/dev/disk/by-id/`, which stays the
same across reboots, unlike the platform name of its hwmon device.

```yaml
sensors:
  - id: ssd_temp
    disk:
      # the full path (recommended)
      device: /dev/disk/by-id/ata-Samsung_SSD_870_EVO_1TB_S1234567890
      # without /dev/disk/by-id/:
      # device: ata-Samsung_SSD_870_EVO_1TB_S1234567890
      # without /dev/:
      # device: sda

  - id: nvme_temp
    disk:
      device: /dev/disk/by-id/nvme-Samsung_SSD_980_1TB_S1234567890
```

fan2go reads a SATA drive through the `drivetemp` kernel module (in the kernel since 5.6), or else from the SMART
data of the drive. NVMe drives need the hwmon support of the NVMe driver (`CONFIG_NVME_HWMON`, since kernel 5.5).

## File

```yaml
sensors:
  - id: file_sensor
    file:
      # the file with the sensor value
      path: /run/fan2go/file_sensor
```

The file contains an integer in milli-units, e.g. millidegrees: `10000` is 10 °C. A leading `~/` in `path` is
expanded to the home directory of the user running fan2go. Under the [systemd unit](../guides/service.md#systemd),
fan2go has a private `/tmp`, and `/home` and `/root` are hidden, so `~/` doesn't work there; `/run/fan2go/` is
writable.

```shell
> cat /tmp/file_sensor
10000
```

## CMD

A cmd sensor runs a program and reads the value it prints. Read
[External commands](../guides/external-commands.md) first: the program runs as the user `fan2go`, which has to exist,
unless it sets `runAsRoot: true`. With a `cmd` sensor or fan, the
config file must be owned by root and not writable by others (or by a group other than root), else fan2go refuses to
start (exit code 78).

The program prints the value in milli-units, like the `file` sensor. It may be a decimal number.

```yaml
sensors:
  - id: cmd_sensor
    cmd:
      # the program to run, an absolute path (it isn't looked up in PATH)
      exec: /usr/local/bin/my-sensor
      # (optional) its arguments
      args: [ "--celsius" ]
      # (optional) how long it may run before it is killed and counts as failed, default: 2s
      timeout: 2s
      # (optional) run it as root instead of the user fan2go (cmdUser), default: false
      runAsRoot: false
```

fan2go checks the permissions of the file in `exec` and of the files `args` name, but not of files the program reads
on its own. Run a script directly (owned by root, with a `#!` line). Under the systemd unit, `/home` and `/root` are hidden: see
[External commands](../guides/external-commands.md) for this and for what the program must print.

## Function

Combines several sensors of any type into one. This is handy when many sensors share the same fans, e.g. the disks of a server:
instead of a curve for every disk, a single curve follows the hottest one.

```yaml
sensors:
  - id: disk1
    disk:
      device: /dev/disk/by-id/ata-WDC_WD40EFRX_XXXXXXX1
  - id: disk2
    disk:
      device: /dev/disk/by-id/ata-WDC_WD40EFRX_XXXXXXX2
  - id: disks
    function:
      type: maximum
      # the ids of the sensors to combine, at least 2
      sensors:
        - disk1
        - disk2

curves:
  - id: disks_curve
    linear:
      sensor: disks
      min: 35
      max: 50
```

`disks` is the temperature of whichever disk is hotter, and `disks_curve` uses it like any other sensor.

`type` is one of:

- `maximum`: the highest value.
- `minimum`: the lowest value.
- `average`: the average of the values.
- `sum`: the sum of the values.
- `difference`: the first sensor minus all others, which can be negative.
- `delta`: the highest value minus the lowest.

If one of the sensors can't be read for too long (`sensorStaleTimeout`, 10 seconds by default), the function sensor
fails too, instead of quietly leaving that sensor out. The fans that depend on it then do what their `onSensorFailure`
says. See [Sensor failures](../how-it-works.md#sensor-failures).

## Upgrading from 0.16

!!! note

    - **`index` of hwmon sensors** was removed in 1.0.0, because it counted the temperature inputs of the chip and
      could resolve to a different input (see [Sensors design](../development/sensors.md)). fan2go refuses to start
      with it. Use the number in the `Channel` column of `fan2go detect` instead: it is the N of `tempN_input` and can
      differ from the old index.
    - **`tempInput`** is filled in by fan2go and can't be set in the config file. fan2go refuses to start with it
      (exit code 78); older versions ignored it. Remove it.
