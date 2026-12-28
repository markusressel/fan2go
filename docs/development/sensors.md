# Sensors and sensor polling

fan2go reads temperatures from sensors (hwmon chips, NVIDIA GPUs, files, external commands and disks). It does not
read them when a curve needs a value. Instead, one sensor monitor per sensor polls the sensor at a fixed rate,
smooths the values and records the last successful reading. Curves only use those recorded values, and a value that
is too old counts as stale.

The code lives in:

- `internal/sensors`: the `Sensor` interface, one type per backend, `ReadingTracker` and `FreshReading`.
- `internal/monitor.go`: the sensor monitor (`sensorMonitor.Run`, `updateSensor`).
- `internal/factory.go`: `initializeSensors` creates the sensors at startup and on reload.
- `internal/hwmon`: discovery of hwmon chips and resolution of hwmon sensor configs.
- `internal/hwmon/lmsensors`: loads libsensors at runtime and lists its chips; the sysfs fallback without libsensors.
- `internal/nvidia_base`: NVML initialization and device lookup for NVIDIA sensors (and fans).
- `internal/configuration/sensors.go`, `config.go` and `validation.go`: config types, defaults and validation.

What a curve does with a stale sensor and how a fan reacts to it is described in [curves](curves.md) and
[fan controller](fan-controller.md).

## Start here by symptom

- **A sensor is stale, and its fans went to their fail-safe speed (`onSensorFailure: max`) or back to the BIOS**: the sensor had no successful reading
  for `sensorStaleTimeout`. See [Sensor failures](../how-it-works.md#sensor-failures) for what the fans do, and
  [Staleness](#staleness-sensorstaletimeout-with-a-derived-default) and
  [A read failure is never a value](#a-read-failure-is-never-a-value) here.
- **A fan doesn't go back under fan2go's control right after its sensor recovers**: with `onSensorFailure: restore`,
  fan2go waits until the curve has been evaluable for 2 x `sensorStaleTimeout` (see
  [Staleness](#staleness-sensorstaletimeout-with-a-derived-default)).
- **An hwmon sensor isn't found at startup, or reads the wrong input**: see
  [hwmon sensors](#hwmon-sensors-are-resolved-by-platform-regex-plus-channel).
- **A cmd sensor always fails**: see [cmd sensors](#cmd-sensors-root-owned-executables-an-unprivileged-user-timeouts-and-process-groups).
- **The value of a sensor lags behind the temperature**: see
  [the moving average](#exponential-moving-average-with-a-window-size-parameter).

## How it works

```
startup / reload (initializeSensors)
  hwmon: resolve platform + channel -> sysfs temp input path
  NewSensor(config)                 -> one Sensor object per config entry
  GetValue() once                   -> seeds MovingAvg and the last reading (only on success)

per sensor, one goroutine (sensorMonitor.Run), every tempSensorPollingRate:
  GetValue()
    ok    -> MovingAvg = value (first successful reading)
             or EMA(MovingAvg, value, tempRollingWindowSize)
             RecordReading({value, now})        (resets the failure counter)
    error, NaN or ±Inf
          -> RecordFailure()                    (MovingAvg and last reading unchanged)

curve evaluation (CurveEvaluator, every fanController.adjustmentTickRate):
  FreshReading(sensor, now, sensorStaleTimeout)
    fresh -> linear/staircase use MovingAvg, pid uses the raw last reading
    stale -> error wrapping sensors.ErrSensorStale -> fan applies onSensorFailure
```

Main types:

- `sensors.Sensor`: `GetValue()` reads the hardware. `GetMovingAvg()`/`SetMovingAvg()` hold the smoothed value.
  `RecordReading`, `RecordFailure`, `GetLastReading` and `GetConsecutiveFailures` track the reading state.
- `sensors.ReadingTracker`: embedded in every sensor type. It stores the last successful `Reading`
  (raw value and timestamp) and the number of consecutive failures, guarded by its own mutex.
- `sensors.FreshReading`: returns the last reading if it is not older than the timeout, otherwise an error that
  wraps `sensors.ErrSensorStale`.

All values are in milli-units (millidegrees Celsius for temperatures). Backends that report whole degrees
(NVIDIA, SMART) multiply by 1000.

## Sensor types

Each entry under `sensors:` has an `id` and exactly one of `hwmon`, `nvidia`, `file`, `cmd`, `disk` or `function`.
`sensors.NewSensor` picks the type from the sub-config.

| Type | Reads | Value |
|---|---|---|
| `hwmon` | the sysfs `tempN_input` file found through libsensors | integer from the file |
| `nvidia` | NVML `GetTemperature(TEMPERATURE_GPU)` | degrees x 1000 |
| `file` | any file (a leading `~/` is expanded to the home of the user running fan2go) | integer from the file |
| `cmd` | stdout of an executable | float, parsed with `util.ParseFiniteFloat` (rejects `NaN` and `Inf`) |
| `disk` | sysfs hwmon of the block device, fallback ATA SMART | millidegrees |
| `function` | the last readings of other sensors | their sum, difference, average, delta, minimum or maximum |

There is also a `VirtualSensor` type in `internal/sensors/virtual.go`. It can't be configured. It was added for
`fan2go curve list`, but the code that uses it is commented out, and the type no longer implements the `Sensor`
interface.

## Design decisions

### Polling and smoothing

#### Sensors are polled by a monitor, curves never read hardware

**Decision**: Every sensor gets its own monitor goroutine (`startSensorMonitors` in `internal/daemon.go`). The
monitor reads the sensor once right away, then every `tempSensorPollingRate`. Curves, the REST API and the
Prometheus exporter only read the recorded values. They never call `GetValue()`. Together with the seeding read in
`initializeSensors`, each sensor is read twice in quick succession at startup and on reload.

**Why**: Reading a sensor can be slow or block: a cmd sensor may run for up to its timeout, a SMART ioctl talks to
the disk, NVML calls go to the driver. Before [#551](https://github.com/markusressel/fan2go/issues/551), the PID curve read its sensor synchronously, and one failed read
stopped the fan controller. Before [#550](https://github.com/markusressel/fan2go/issues/550), each Prometheus scrape read every sensor, so anyone who could reach the port
could trigger cmd scripts and SMART ioctls. With a single reader per sensor, the cost of a sensor is fixed by the
polling rate and doesn't grow with the number of curves, fans or scrapes.

**Who benefits**: Users with cmd or disk sensors (no extra script runs or ioctls per curve or scrape). Everyone,
because one slow sensor only delays its own monitor, not the curve evaluation or other sensors.

**Alternatives considered**: Reading sensors on demand in the curve. Rejected in [#551](https://github.com/markusressel/fan2go/issues/551): it couples the control
loop to the latency and errors of each backend. An event-driven sensor, curve and fan pipeline is listed as a
possible follow-up in [#551](https://github.com/markusressel/fan2go/issues/551), but isn't implemented.

**Trade-offs**: A curve sees a value that is up to one polling period old. One goroutine per sensor. Each sensor
is polled even if no curve uses it (the config validation only warns about unused sensors).

#### Exponential moving average with a "window size" parameter

**Decision**: After each successful read, the monitor updates the moving average with
`util.UpdateExponentialMovingAvg(old, tempRollingWindowSize, value)`, i.e. `old + (value - old) / n`. If the result is
less than 0.5 away from the new value, the new value is used exactly. The first successful reading replaces the
average instead of being averaged with it.

**Why**: Raw temperature readings jitter, and fans that follow them directly change speed audibly. An EMA needs only
the previous value, not a buffer. The snap to the exact value ([#547](https://github.com/markusressel/fan2go/issues/547)) lets a constant input reach its value: before,
a temperature that stayed exactly at a staircase step never reached that step. Replacing the average on the first
reading ([#551](https://github.com/markusressel/fan2go/issues/551)) avoids starting from 0.

**Who benefits**: Users who want quiet, smooth fan changes. Linear and staircase curves use the average.

**Alternatives considered**: A real sliding window over the last n readings. The name `tempRollingWindowSize`
suggests that, but the code uses an EMA. [Monitoring](../how-it-works.md#monitoring) explains that older readings still count with decreasing
weight. The reason for an EMA isn't documented; likely simplicity and no buffer per sensor.

**Trade-offs**:

- After a step change, the average covers about 2/3 of the change after n readings, and about 95% after 3n. With
  the defaults (200 ms, n = 10), that is about 2 s and 6 s.
- The PID curve uses the raw last reading, not the average, so it isn't smoothed by this setting (see
  [curves](curves.md)).
- After a recovery, the average continues from the value before the outage. It is not reset like on the first
  reading. With the defaults, it catches up within a few seconds.

### Failures and staleness

#### A read failure is never a value

**Decision**: `GetValue()` returns an error for every failed read. The monitor then calls `RecordFailure()`, and
leaves both the moving average and the last successful reading unchanged.

**Why**: Before [#551](https://github.com/markusressel/fan2go/issues/551), a failed file sensor read was reported as 0 °C. The average decayed towards 0, and fans slowed
down or stopped while the real temperature was unknown. A sensor that couldn't be read at startup was seeded with 0
too. Now, `FileSensor.GetValue` returns the error (with the comment "a failed read must never look like a valid
reading"). `initializeSensors` only seeds the average and the last reading if the first read succeeds.

A value that is NaN or infinite is a failed read too:

- `strconv.ParseFloat` accepts `nan`, `inf` and `-inf`, so a cmd sensor (and the RPM and PWM readback of a cmd fan)
  parses its output with `util.ParseFiniteFloat`, which rejects them.
- A cmd fan also rejects an RPM value outside `[0..math.MaxInt32]` and a PWM value outside `[0..255]`, because
  converting a huge value to `int` gives an arbitrary result.
- As a safety net, the sensor monitor (`updateSensor`) records any non-finite value of any sensor type as a failed
  reading (wrapping `util.ErrNotFinite`), and starts the moving average over from the current value if it ever
  became non-finite.
- The seeding read in `initializeSensors` has no such check: no current backend returns a non-finite value without an
  error.

Before, a single NaN stayed in the moving average forever (`x + (NaN - x)/n` is NaN), but the reading still counted
as fresh, so the sensor never became stale and `onSensorFailure` never applied. The curves returned NaN, which the
default `direct` control algorithm froze at its last output, and which became PWM 0 with `useUnscaledCurveValues`
(see [curves.md](curves.md) and [fan-controller.md](fan-controller.md) for the other layers of the defence). A NaN
average also made the REST API fail to encode the sensor.

**Who benefits**: Safety. A broken sensor can no longer look like a cold component.

**Trade-offs**: The last good value stays visible as the moving average (e.g. in the API and in
`fan2go_sensor_value`) while the sensor is failing. Consumers must check staleness to know if it is current: the
API shows `stale`, `lastReadingTime`, `consecutiveFailures` and `readFailures`, and the metrics
`fan2go_sensor_stale`, `fan2go_sensor_last_reading_timestamp_seconds` and `fan2go_sensor_read_failures_total`
(see "Reading status is exported"). A sensor that was never read successfully has no `fan2go_sensor_value` sample
(its average is meaningless), and its `value` and `lastReadingTime` are `null` in the REST API and the event stream.

#### Staleness: sensorStaleTimeout with a derived default

**Decision**: A sensor value is stale if the last successful reading is older than `sensorStaleTimeout`, or if
there was no successful reading yet (`sensors.FreshReading`).

- If `sensorStaleTimeout` isn't set, the effective value is `max(10s, 10 x tempSensorPollingRate)`
  (`Configuration.GetSensorStaleTimeout`).
- An explicit value must be longer than `tempSensorPollingRate` (`validateSensorStaleTimeout`): a shorter one makes
  every sensor stale between two readings, so the fans would run at their `onSensorFailure` setting most of the time.
- Below 2 x `tempSensorPollingRate`, validation warns, because a single late or failed reading makes the sensor stale.
- The daemon logs the effective value when it starts the sensor monitors.

**Why**: Before [#551](https://github.com/markusressel/fan2go/issues/551), linear and staircase curves kept using the last average forever when a sensor disappeared
(driver unloaded, GPU powered off, disk removed). The only sign was a warning on every poll. A timeout turns "no new
data" into an explicit error that the curves and the fan controller can act on.

The default scales with the polling rate, so a slow polling rate doesn't make sensors stale between two regular
reads. The 10 s floor tolerates about 50 failed polls in a row at the default rate of 200 ms. A cmd sensor that
times out on every run (default timeout 2 s) is stale after about 4-5 runs. The exact factors (10 periods, 10 s) aren't explained in the PR; they look like a
conservative choice for the default polling rate.

**Who benefits**: Safety: fans don't run on a frozen value. Users with flaky or slow sensors can raise the timeout.

**Alternatives considered**: A per-sensor timeout is listed as a follow-up in [#551](https://github.com/markusressel/fan2go/issues/551), but isn't implemented.

**Trade-offs**:

- One global timeout for all sensors. A slow cmd sensor and a fast hwmon sensor share it.
- The timestamp of a reading is taken after `GetValue()` returns. For a slow command, the value is older than its
  timestamp.
- Hysteresis only on the way back with `onSensorFailure: restore`: a fan that was handed back is taken over again
  only after its curve has been evaluable for 2 x `sensorStaleTimeout` (`sensorFailureRecoveryHold` in
  `recoverFromCurveFailure`), so a sensor that only succeeds now and then doesn't switch the control mode back and
  forth. With `onSensorFailure: max`, the fan follows its curve again on the first evaluable cycle.

#### Failures are logged once, not on every poll

**Decision**: `recordSensorFailure` logs only the first failure of a series ("further errors are not logged until
it recovers"). `updateSensor` logs the recovery with the number of failed readings. The sensor monitor sends no
desktop notifications. Notifications come from the fan controller when a curve can't be evaluated, and from
`initializeSensors` when a sensor is skipped or the hwmon device of a sensor isn't found at startup or reload.

**Why**: At the default rate of 200 ms, one broken sensor produced 5 warnings per second ([#551](https://github.com/markusressel/fan2go/issues/551)).

**Who benefits**: People running fan2go headless under systemd: the journal stays readable.

**Trade-offs**: Some backends still log on every failed read themselves. `util.SafeCmdExecution` warns on each
timeout and failed command. `CmdSensor.GetValue` returns an unparsable or non-finite output as an error, which the
monitor logs once.

#### Reading status is exported

**Decision**: `ReadingTracker` counts the consecutive and the total failed readings next to the last successful
one. `GetReadingStatus` returns all of it as one snapshot (`ReadingStatus`), and `ReadingStatus.IsStale` applies the
same rule as `FreshReading`. The REST API adds `lastReadingTime` (`null` until the first successful reading),
`consecutiveFailures`, `readFailures` and `stale` to every sensor. The Prometheus collector exports
`fan2go_sensor_stale`, `fan2go_sensor_last_reading_timestamp_seconds` (omitted until the first successful reading)
and `fan2go_sensor_read_failures_total`, and omits `fan2go_sensor_value` until the first successful reading.

**Why**: Headless users couldn't see or alert on a stale sensor; the only signals were one log line and the
notification of the fan controller. A never-read sensor exported 0, which looks like a cold component.

**Who benefits**: Users who monitor fan2go with Prometheus, and UI clients of the REST API.

**Trade-offs**: `stale` and `fan2go_sensor_stale` are computed when the API is read or the metrics are scraped
(wall clock, global `sensorStaleTimeout`). The counters start at 0 on every reload, because the sensors are
recreated.

#### Panics in a sensor backend are failed readings

**Decision**: `safeUpdateSensor` recovers a panic in `updateSensor`, logs it with a stack trace, and records it as a
failed reading. The monitor keeps running. A panic elsewhere in the monitor stops only that monitor, and `Run`
returns it as an error.

**Why**: The sensor backends include cgo (NVML) and a raw ioctl. Before [#548](https://github.com/markusressel/fan2go/issues/548), a panic in a monitor goroutine killed
the whole daemon without restoring the fans.

**Who benefits**: Safety: the other fans stay controlled, and the affected fans go through the normal
sensor failure handling once the value is stale.

### Backends

#### hwmon sensors are resolved by platform regex plus channel

**Decision**: An hwmon sensor is configured with a `platform` regex and a `channel` (>= 1). `hwmon.GetChips`
discovers chips and their `tempN` features through libsensors, or in sysfs if libsensors is missing (see
[libsensors](#libsensors-is-loaded-at-runtime-with-a-sysfs-fallback)).
`hwmon.FindSensorForConfig` (called by `initializeSensors` and the missing hwmon watcher; `fan2go sensor` uses the
wrapper `UpdateSensorConfigFromHwMonControllers`) then picks the first matching sensor
and stores its index, channel and sysfs input path in the config. The daemon copies the label, min and max of the
matched sensor into the runtime `HwmonSensor` (shown in the REST API; `-1` if the chip doesn't report min or max).
`GetValue()` reads the input file directly.

- `channel` is the `N` of `tempN_input`. It comes from the kernel and doesn't change when other inputs appear or
  disappear ([#452](https://github.com/markusressel/fan2go/issues/452), issue [#286](https://github.com/markusressel/fan2go/issues/286)).
- `index` is the 1-based position among the temperature inputs of the chip, in libsensors order. fan2go still sets
  it when it resolves the sensor (shown by the REST API). The config key `index` was the older option, deprecated
  in favour of `channel` and removed in 1.0.0: validation rejects it (`removedHwmonSensorIndexError`) and points to
  the `Channel` column of `fan2go detect`, whose rows are in the order the index counted. It doesn't name the
  channel itself, because the index depends on the hardware and on `/etc/sensors3.conf`, which validation doesn't
  read. A hard error instead of dropping the key keeps a
  config from silently resolving to another input or to none (see
  [Removed config forms are config errors](daemon.md#removed-config-forms-are-config-errors-100)).
- `platform` is a case-insensitive regex that only has to match part of the name. It is matched against fan2go's
  platform names first (`computeIdentifier`, shown by `fan2go detect`). Only if no sensor matches that way, it is
  matched against the libsensors chip names (`computeLmSensorsName`, as printed by `sensors`) ([#550](https://github.com/markusressel/fan2go/issues/550), issue [#535](https://github.com/markusressel/fan2go/issues/535)).

**Why**: The `hwmonN` directory numbers change between boots, so a fixed sysfs path isn't stable. A platform name
plus a channel identifies the input independently of that numbering. The fan2go names and the libsensors names
differ for PCI and ISA addresses >= 0x1000 (`nvme-pci-05a00` vs. `nvme-pci-5a00`), so a name copied from `sensors`
didn't match before [#550](https://github.com/markusressel/fan2go/issues/550). Matching the fan2go names first keeps existing configs resolving to the same sensor.
The libsensors name is formatted in Go, because the libsensors function for it could crash on an error ([#550](https://github.com/markusressel/fan2go/issues/550)).

**Who benefits**: Users who copy names from `sensors`, users with NVMe drives or other PCI chips at high addresses,
and users whose chips expose several temperature inputs.

**Trade-offs**:

- Resolution happens at startup and on reload. A sensor whose chip isn't found then is watched: when the chip appears
  (e.g. a module loaded after fan2go started, or amdgpu still initializing during boot), the sensor is resolved in
  place, without a reload (see [Wait for missing hwmon devices](daemon.md#wait-for-missing-hwmon-devices)). If the sysfs path disappears, reads
  fail and the sensor becomes stale; it isn't resolved again (e.g. to a new `hwmonN`) until the next reload.
- If the regex matches several chips, the first chip (in libsensors order) that has the channel wins.
  A broad regex like `nvme` can pick a different drive when the chip order changes. Issue [#435](https://github.com/markusressel/fan2go/issues/435) shows that chip
  numbering, e.g. `drivetemp-0-*` vs. `drivetemp-13-*`, can change between boots. The `disk` sensor type exists
  for that case.
- A sensor that can't be resolved is created without an input, with a warning and a "Sensor Not Found"
  notification. Its reads fail with `ErrHwmonDeviceNotFound`, so it is stale until its chip appears. The fans whose
  curves use it wait up to `fanController.sensorWaitTimeout` without being touched, then apply `onSensorFailure`.
- libsensors is used only for discovery. fan2go reads the raw sysfs value, so `compute` statements from the
  libsensors config don't apply to it.

#### libsensors is loaded at runtime, with a sysfs fallback

**Decision**: fan2go doesn't link libsensors. `internal/hwmon/lmsensors` loads it with `dlopen()` the first time chips
are detected, trying `libsensors.so.5`, `libsensors.so.4` and `libsensors.so` in this order, and resolves the few
functions it uses with `dlsym()`. The C types are declared in fan2go, so the build needs no libsensors headers. CI
checks that the release binaries have no `NEEDED` entry for libsensors. libsensors is initialized with
`/etc/sensors3.conf` only, like before (gosensors did the same): `/etc/sensors.conf` and `/etc/sensors.d` are not
read. If `/etc/sensors3.conf` doesn't exist, libsensors runs with an empty configuration (previously fan2go exited).

If libsensors can't be loaded, or can't be initialized (e.g. `/etc/sensors3.conf` can't be read or has a syntax
error), or fan2go was built without cgo, fan2go logs one warning with the reason and enumerates `/sys/class/hwmon`
itself (`lmsensors.SysfsChips`). The fallback mirrors libsensors 3.6.2: the same chip prefixes, bus types and
addresses (so the same platform names), the same features in the same order, and the same value scaling. A test compares both on the machine that runs the tests, if libsensors is installed.

**Why**: Debian, Ubuntu and Arch Linux ship libsensors as `libsensors.so.5`, Fedora, RHEL and openSUSE ship the
same library as `libsensors.so.4`. A binary linked against one soname doesn't start on the other distributions.
Loading at runtime lets one binary run everywhere, and fan2go keeps working where libsensors is missing (minimal
systems, containers). libsensors itself only adds the configuration file on top of sysfs for what fan2go needs.

**Who benefits**: Users of the plain binaries on any distribution, packagers (no hard dependency), and users without
lm-sensors.

**Trade-offs**:

- Without libsensors, `ignore` and `compute` statements of `/etc/sensors3.conf` don't apply. An `ignore` changes
  the `index` of the following inputs of a chip (shown by the REST API), so it can
  differ with and without libsensors. `channel` is not affected. `compute` only changes min, max and the value shown by
  `fan2go detect`.
- `ignore` statements in `/etc/sensors.d` were never applied, and still aren't.
- The libsensors version decides the details, and the fallback follows 3.6.2. libsensors 3.6.0 (Debian 12,
  Ubuntu 22.04/24.04, Fedora) doesn't list `pwmN` as features (3.6.1+ shows them as fans with only a mode), and uses
  a different address for some platform devices (e.g. `asus-ec-sensors-isa-0000` instead of `-000a`), so platform
  names and fan lists can differ between distributions and between libsensors and the fallback. Leap 15.6 has 3.5.0.
- The libsensors ABI is declared in fan2go. It is stable since lm-sensors 3.0 (2007), and a missing symbol makes
  loading fail, which falls back to sysfs.

#### NVIDIA sensors through NVML, optional at build time

**Decision**: `nvidia.device` is a case-insensitive regex matched against identifiers like
`nvidia-10DE2489-0800` (vendor and device ID plus a PCI address computed like libsensors does, see
`nvidia_base.GetDeviceID`). `CreateNvidiaSensor` looks up the device and reads the temperature once. If either
fails, it returns an error and the sensor is skipped. `nvidia.index` is accepted but unused, because NVML exposes
only one GPU temperature (`TEMPERATURE_GPU`). Builds with the `disable_nvml` tag ([#396](https://github.com/markusressel/fan2go/issues/396)) contain a stub, and config
validation rejects `nvidia` sensors there. Validation also rejects an empty `nvidia.device`, which would match the
first GPU ([#550](https://github.com/markusressel/fan2go/issues/550)).

**Why**: NVIDIA's proprietary driver doesn't expose GPU temperatures through hwmon. NVML is the official interface.
The build tag lets packagers build fan2go without the NVML dependency.

**Who benefits**: Users with NVIDIA GPUs on the proprietary driver. Packagers and users without NVIDIA hardware.

**Trade-offs**: NVML is initialized once per process (`nvidia_base`). If that fails, e.g. because the driver isn't
loaded yet, it isn't retried on reload. Only a restart finds the GPU then.

#### cmd sensors: root-owned executables, an unprivileged user, timeouts and process groups

**Decision**: A cmd sensor runs `exec` with `args` through `util.SafeCmdExecution` on every poll.

- It parses stdout as a finite float in milli-units (`NaN` and `Inf` make the read fail). Only newlines are stripped
  from the output, so trailing spaces or a `\r` make the read fail.
- Before each run, the executable must pass `util.CheckFilePermissionsForExecution`: owned by root, not writable by
  others, and not writable by its group unless that group is root. So must every file an argument names, because an
  interpreter runs a script given as argument (`bash /path/script.sh`): a path (relative ones from fan2go's working
  directory), the absolute path after `=`, or one attached to a short option (`-r/path`). Any file but a directory or
  a root-owned device counts, so a FIFO in place of a script fails. Paths inside an argument, files the command opens
  on its own and the directories above a file are not checked (`util.checkFileArgs`). The config file itself must pass the same check
  if it contains a cmd sensor or fan.
- If fan2go runs as root, the command runs as the `cmdUser` (default `fan2go`, created by the packages with
  `systemd-sysusers`) with its groups and `HOME`, `USER` and `LOGNAME` (`SysProcAttr.Credential`), unless it sets
  `runAsRoot`. `configuration.CmdRunAs` never returns root for an empty `cmdUser`, e.g. when fan2go hands back fans
  with saved commands without a loaded config. The validation rejects a `cmdUser` that doesn't exist, is root or is in the group root. `util.LookupCmdUser` caches
  the users it found, so a slow user database (LDAP) doesn't delay every command. The
  unit allows `CAP_SETUID`, `CAP_SETGID` and the `@setuid` system calls for this, and `CAP_KILL` to kill a command of
  another user at its timeout.
- Each run has a timeout (`cmd.timeout`, default 2 s, configurable since [#542](https://github.com/markusressel/fan2go/issues/542)).
- The command runs in its own process group. On timeout, the whole group is killed, and fan2go waits at most 500 ms
  more for the output ([#548](https://github.com/markusressel/fan2go/issues/548)).

**Why**: fan2go runs as root, so a command that a regular user can modify would be a privilege escalation. The check was added together with the cmd sensor in [#96](https://github.com/markusressel/fan2go/issues/96).
The checks can't see everything a command reads (an interpreter's modules, files a script sources), so since 1.0.0
commands run without root unless they ask for it: most of them (`nvidia-smi`, reading sysfs) don't need it.
Before [#548](https://github.com/markusressel/fan2go/issues/548), a command that started a background process holding its stdout open blocked the call until that
process exited, which also blocked the restore on shutdown. A failed start (e.g. a missing exec bit) panicked.

**Who benefits**: Users who integrate sensors fan2go doesn't support natively (IPMI, network sensors, custom
scripts). Safety: a hanging script can't block fan2go beyond its timeout.

**Trade-offs**:

- Only `exec` and the files that the arguments name are checked. Paths inside an argument, files the command opens itself
  and parent directories aren't.
- At the default polling rate, the command runs 5 times per second. Long-running commands cause skipped polls.
  If a command needs longer than `sensorStaleTimeout` between successful runs, its sensor becomes stale.
  Validation warns if `cmd.timeout` (incl. the default) is not shorter than the effective `sensorStaleTimeout`.
- Side effects of frequent runs (e.g. `nvidia-settings` waking a dGPU) are documented in [External commands](../guides/external-commands.md#side-effects).

#### disk sensors: stable device paths, sysfs first, SMART fallback

**Decision**: `disk.device` accepts an absolute path (`/dev/sda`, `/dev/disk/by-id/...`), a name under `/dev`
(`sda`, `disk/by-id/...`) or a bare by-id name (`ata-...`, `nvme-...`). `DiskSensor.GetValue` resolves the
symlinks to the block device. Then it tries:

1. sysfs hwmon: `/sys/class/block/<dev>/device/hwmon/hwmon*/temp*_input` (SATA with `drivetemp`), and for NVMe also
   `/sys/class/nvme/<controller>/hwmon*/temp*_input`. `temp1_input` is preferred.
2. ATA SMART: an `HDIO_DRIVE_CMD` ioctl with SMART READ DATA. The temperature is the first raw byte of attribute 194
   (temperature) or 190 (airflow temperature), whichever comes first in the attribute table.

The device is resolved on every read. The `temp*_input` file found in sysfs is remembered for the resolved device
name: while the device resolves to the same name, the next reads go to it directly, without globbing sysfs. If such
a read fails, `GetValue` looks the file up again in the same call.

**Why**: Issue [#435](https://github.com/markusressel/fan2go/issues/435): with an HBA, the `drivetemp` hwmon chips were numbered differently on each boot, so fan2go
failed to start. `/dev/disk/by-id` names are stable, and resolving them again after a failed read follows the
device even if its `sdX` name changes, and a removed disk isn't read anymore. Globbing sysfs on every read cost
about three times as much CPU as the read itself (pprof of a daemon with three disk sensors), so the found file is
remembered. Resolving stays on every read: the kernel reuses free `sdX` names and hwmon numbers, so a remembered
file alone could read a replacement disk in a hot-swap bay. The SMART fallback ([#453](https://github.com/markusressel/fan2go/issues/453)) covers SATA disks without `drivetemp`. The SMART buffer layout was
wrong until [#550](https://github.com/markusressel/fan2go/issues/550): the sector count was in the wrong byte, so every SMART read failed. The fix follows the kernel and
smartmontools sources. The PR states that it wasn't tested on hardware.

**Who benefits**: Users with many disks, HBAs or hot-swap bays who drive case fans by disk temperature.

**Trade-offs**:

- When sysfs fails, the error of the SMART fallback is returned and the sysfs error is lost.
- The SMART fallback needs read access to the block device (fan2go runs as root). It runs on every poll, i.e. 5
  times per second by default.
- If a drive reports both 190 and 194, the one that comes first in the attribute table wins. On drives that sort
  the table by ID, that is 190.
- It isn't documented whether SMART reads or `drivetemp` reads wake a sleeping disk.
- Without sysfs hwmon (SMART fallback), the device is still resolved and sysfs globbed on every read.

#### function sensors are polled and combine the last readings of other sensors

**Decision**: A function sensor has a sensor monitor like every other sensor. `FunctionSensor.GetValue` looks up its
sensors in the registry (which `RegisterSensor` binds to it, like `RegisterCurve` for a function curve) and combines
their last readings, checked with `FreshReading` like a curve does. If one of them is missing or stale, the read
fails. The raw readings are combined, not the moving averages, so the value is smoothed once, by the monitor of the
function sensor. Unlike a function curve, the result isn't clamped to 0..255: it is a temperature, and a
`difference` can be negative. If a read fails because one of its sensors is stale, the monitor marks the function
sensor as stale right away (`ReadingTracker.RecordStale`), until its next successful read. `initializeSensors` reads
function sensors after the sensors they combine, so they have a first reading too. Validation rejects references to
itself, to unknown ids and cycles, like for function curves.

**Why**: Many sensors that drive the same fans, e.g. 15 disks in the front bays of a server, otherwise need one curve
per sensor and a function curve over them ([#484](https://github.com/markusressel/fan2go/pull/484)). Combining the
temperatures first needs one curve. Polling it like the other sensors means the moving average, the staleness check,
the metrics and the API work for it. Without the stale mark, the last reading of a function sensor would count as
fresh for another `sensorStaleTimeout` after one of its sensors went stale, and each further level of function sensors
would add one more: fans would react to a broken sensor after 20 s or 30 s instead of 10 s, and never to one that can
only be read now and then.

**Who benefits**: Users with many disks or other sensors that should drive the same fans.

**Alternatives considered**: A function sensor without a monitor, whose last reading, moving average and failures
are computed from its sensors on every access. It would be stale exactly when one of its sensors is, but the
monitors, the startup read and `fan2go sensor` would have to skip it, and its failure counts would have to be made
up from those of its sensors. Giving the reading the time of the oldest reading it combines, instead of the stale mark:
a PID curve only steps when its sensor has a newer reading, so while one sensor fails, it would hold its value for up to
`sensorStaleTimeout`, even if another sensor gets hotter.

**Trade-offs**:

- The monitors run independently, so the value can lag the readings it combines by up to one `tempSensorPollingRate`
  per level of function sensors, and so does the stale mark.

### Lifecycle

#### Sensors are recreated on reload

**Decision**: On a config reload with a valid config, the daemon first stops the old sensor monitors
(`runOrchestratorCycle`), then
`InitializeObjects` creates new sensor objects, resolves hwmon sensors again, and seeds them with one read. Reading
state and averages of the old sensors are dropped.

**Why**: The reload ([#498](https://github.com/markusressel/fan2go/issues/498) added reloading on config file changes) rebuilds all objects from the new config instead
of patching them, so changed sensor definitions, polling rates and window sizes take effect without special cases.
The reason isn't documented beyond that; rebuilding is likely the simplest way to keep the objects consistent with
the config.

**Trade-offs**: A sensor whose seeding read fails after a reload has no reading and is stale until the monitor reads
it. The fan controller waits 2 s plus one `tempSensorPollingRate`, and then up to `fanController.sensorWaitTimeout`
(60 s; `0` turns the wait off) for a valid curve result, before it touches a fan (see
[fan controller](fan-controller.md)), so a sensor that
the monitor can read within that time doesn't trigger `onSensorFailure`. If its curve still fails after that, its fans
go through the failure handling.

## Configuration

Global keys:

| Key | Default | Validation | Meaning |
|---|---|---|---|
| `tempSensorPollingRate` | `200ms` | > 0 | Interval of each sensor monitor. |
| `tempRollingWindowSize` | `10` | >= 1 | `n` of the EMA: each reading moves the average by 1/n towards it. |
| `sensorStaleTimeout` | unset: `max(10s, 10 x tempSensorPollingRate)` | > `tempSensorPollingRate` if set, warning below 2 x `tempSensorPollingRate` | Age after which the last successful reading is stale. |

All durations need a unit, e.g. `200ms` or `10s` (see [Durations](../configuration/index.md#durations) and
[Durations need a unit](daemon.md#durations-need-a-unit)).

Per sensor (`sensors[]`):

| Key | Notes |
|---|---|
| `id` | Unique. Referenced by `linear`, `staircase` and `pid` curves, and by function sensors. |
| `hwmon.platform` | Regex, see [hwmon sensors](#hwmon-sensors-are-resolved-by-platform-regex-plus-channel). |
| `hwmon.channel` | Required, >= 1. The `index` of older versions was removed in 1.0.0: validation rejects it and points to `fan2go detect`. |
| `nvidia.device` | Regex, not empty. Only in builds with NVML. |
| `nvidia.index` | Accepted, unused. |
| `file.path` | Integer in milli-units. A leading `~/` is expanded. |
| `cmd.exec`, `cmd.args` | The executable and every file an argument names must be root-owned and not writable by others. |
| `cmd.runAsRoot` | Default `false`: the command runs as `cmdUser`. |
| `cmd.timeout` | Default `2s` (`DefaultCmdTimeout`), `0` means default, negative is rejected. A unit is required. Warning if not shorter than `sensorStaleTimeout`. |
| `disk.device` | Required. Path or by-id name. |
| `function.type` | One of `sum`, `difference`, `average`, `delta`, `minimum`, `maximum`. |
| `function.sensors` | At least 2 ids of other sensors. No reference to itself, no cycles. |

Per fan, `onSensorFailure` (`restore` by default, or `max`) decides what happens to a fan while its curve can't be
evaluated, e.g. because its sensor is stale. It is a fan option, not a sensor option. See
[fan controller](fan-controller.md).

The CLI command `fan2go sensor --id <id>` resolves one sensor like the daemon ([#545](https://github.com/markusressel/fan2go/issues/545)), reads it once with
`GetValue()` and prints the value in °C (the millidegrees divided by 1000, e.g. `46.0 °C`). It doesn't use the monitor, the average or the staleness check.
For a function sensor, it reads each of its sensors once first.

## Known limitations and open questions

- **One stale timeout for all sensors.** Only `onSensorFailure: restore` has a hold before fan2go takes the fan
  over again (2 x `sensorStaleTimeout`); `max` has none.
- **No re-resolution at runtime for NVIDIA GPUs.** NVIDIA GPUs that appear after startup need a restart (NVML). hwmon
  sensors whose chip appears later are resolved in place. A sensor whose hwmon path disappears while fan2go runs is
  not resolved again.
- **cmd sensors:** only the executable and the files its arguments name are permission-checked, not files the command
  opens itself. Timeouts and
  failures are logged on every poll by `SafeCmdExecution`, despite the log-once policy of the monitor.
- **File and cmd parsing differ:** a file sensor needs an integer, a cmd sensor accepts a float.
- **Disk sensors** poll SMART at the full polling rate if `drivetemp` isn't loaded. Whether that wakes sleeping disks
  is untested. Attribute 194 isn't preferred over 190: the first of the two in the table wins.
- **cmd output parsing:** only newlines are stripped, so output with trailing spaces or `\r\n` fails on every read.
- **`VirtualSensor`** is dead code and doesn't implement `Sensor`.
- **The polling rate applies to all sensors.** A slow cmd or disk sensor can't be polled less often than a fast
  hwmon sensor.
