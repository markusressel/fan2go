# The fan2go daemon: lifecycle and cross-cutting design

This document describes how the fan2go daemon starts, runs, reloads its configuration and shuts down, and the design
decisions that apply to all subsystems: failure handling, concurrency, time, config validation, the Prometheus
exporter, the REST API, notifications, build variants and versioning. The daemon is the default command of the CLI
(`fan2go` without a subcommand, `cmd/root.go`). Its lifecycle lives in `internal/daemon.go`, object creation in
`internal/factory.go`, the sensor monitor in `internal/monitor.go` and the webservers in `internal/webservers.go`.

Details of the individual subsystems are in their own documents:

- [Sensors](sensors.md): sensor backends, moving averages, staleness.
- [Curves](curves.md): curve types and the central curve evaluator.
- [Control algorithms](control-algorithms.md): `pid` and `direct`.
- [Fan controller](fan-controller.md): the per-fan control loop, sensor failure handling, restore on exit.
- [Fan analysis](fan-analysis.md): fan initialization, `pwmMap`/`setPwmToGetPwmMap` detection, RPM curve
  measurement, persistence and `fan2go fan init`.

## How it works

### Startup sequence

1. **Read the config file** (`configuration.DetectAndReadConfigFile`). The path comes from `-c`, otherwise viper
   uses the first `fan2go.yaml` (or `fan2go` with another extension viper reads, e.g. `.yml`) in `./`, `$HOME/` and
   `/etc/fan2go/`, in this order (`ConfigSearchPaths`). The systemd unit passes `-c /etc/fan2go/fan2go.yaml`. A missing file or a YAML syntax error exits with code 78.
2. **Load and validate** (`configuration.LoadConfig`, `configuration.ValidateConfig`). Errors are logged once, sent as
   a desktop notification and make the process exit with code 78 (`loggedError` in `cmd/root.go`, see "Exit codes").
   Before it exits, fan2go hands back the fans an earlier run didn't hand back (`HandBackFansOfEarlierRun`, see
   "Hand back the fans of an earlier run" below), because systemd doesn't restart it after a config error. It uses
   the `dbPath` of the config file only if viper could read the file and the file passes the permission check of a
   config with `cmd` fans (`util.CheckFilePermissionsForExecution`: owned by root, not writable by group, unless the
   group is root, or others: the error is a mistake, not a config another user changed). Otherwise it uses the
   default `dbPath` (`/var/lib/fan2go/fan2go.db`): a config that others can change must not decide which database,
   and so which saved commands, fan2go uses (`handBackDbPath` in `cmd/root.go`).
3. **Check the process owner** (`checkProcessOwner`). Running as non-root only logs a hint. Then create the database
   directory and take the process lock of the database (`persistence.AcquireProcessLock`, `<dbPath>.lock`). If
   another fan2go process holds it (`fan2go fan init`, `fan reset` or a second daemon), the daemon exits with code 1
   and names its PID. If the directory or the lock file can't be created because of missing permissions or a
   read-only file system (e.g. a `dbPath` outside the directories of the systemd unit), it exits with code 78
   and names the directory (`databaseAccessError`). The daemon doesn't run without the lock and the database: the
   lock keeps other fan2go processes away from the fans, and the database holds the original fan states needed for
   the hand-back. It then checks the format version of the database (`persistence.CheckFormatVersion`): a database
   written by a newer fan2go makes it exit with code 78 before it touches a fan or the database (see
   [the database format version](fan-analysis.md#database-format-version-refuse-a-newer-one)). Right after that, it subscribes to the signals (`subscribeSignals`), before any fan is touched.
   From here on, `SIGINT`/`SIGTERM` never kill the process with their default action. Whenever the daemon returns
   from here on (it fails, its startup panics, or it stops), it hands back all fans an earlier run didn't hand back,
   whose saved state is still there, before it releases the lock (`handBackSavedFanStates`, see "Hand back the fans
   of an earlier run"). A panic in `RunDaemon` itself is returned as an error, exit code 1.
4. **Create the objects** (`InitializeObjects`):
   - `hwmon.GetChips()` scans the hwmon chips once.
   - Sensors: hwmon sensors are resolved against the scanned chips. An hwmon sensor whose device isn't found is
     created anyway, without an input, with a warning and a notification ("Sensor Not Found"). It has no reading,
     so it is stale, and it is recorded in the registry (`Registry.AddMissingHwmonSensor`), see "Wait for missing
     hwmon devices". Any other sensor that can't be created is skipped with a warning and a notification. Every created sensor gets a first reading to seed its moving average;
     if that fails, the sensor stays stale until the sensor monitor reads it.
   - Curves: an error here aborts the startup with exit code 78, like curve evaluator errors in step 5.
   - Fans: like sensors, a fan that can't be resolved or created is skipped with a warning and a notification. An
     hwmon fan whose device isn't found is recorded too (`Registry.AddMissingHwmonFan`).
   - NVIDIA devices are resolved the same way, through NVML (only in builds with NVML support).
5. **Create the fan controllers and the curve evaluator** (`initializeFanControllers`). The evaluator gets all curves.
   Each fan gets a `controller.DefaultFanController` that subscribes to the evaluator's cycles. The fan controllers
   are added to the registry (for the REST API), and only then the Prometheus collectors of all new objects replace
   the previous ones (`statistics.ReplaceAll`). A curve evaluator error (e.g. a curve dependency cycle) exits with
   code 78, a collector registration error with code 1.
6. **Hand back the fans of an earlier run** (`handBackSavedFanStates` with `adoptedByControllerOf`, see below). Steps 4
   to 6 are `startDaemon`.
7. **Start the actors** (`RunDaemon`, an `oklog/run` group): the orchestrator, the signal handler, the config file
   watcher and, if enabled, the profiling webserver.
8. If no fan is left after step 4, the orchestrator returns an error and fan2go exits with code 1 ("no valid fan
   configurations, exiting"). This is not a config error: the fans may have been skipped because their hardware isn't
   available yet, so systemd restarts fan2go.

### Hand back the fans of an earlier run

A saved original state (see [fan-controller.md](fan-controller.md)) means that an earlier run didn't hand the fan back
completely: it was killed (`SIGKILL`, OOM kill, the stop timeout of systemd), crashed, or its restore failed. The fan
may still be in manual mode at the last PWM of that run. `handBackSavedFanStates` hands such fans back before any fan
controller runs, whether or not the fan is still configured:

- When the daemon starts normally (step 6), a fan whose controller uses the saved state (a created fan with the same
  id, whose device is the one the state was saved for, `controller.SavedStateMismatch`) is not handed back like on
  exit. It is only set to its saved original state (`controller.WriteSavedOriginalFanState`: a plain restore of the
  saved control mode and PWM; an unknown PWM is written as full speed), and the saved state is kept, saved again with
  the current fan config (so a later hand back uses the current `onExit`). The current `onExit` only counts where the
  saved state doesn't say what to write: with `onExit: none`, a fan whose original PWM is unknown and that the restore
  wouldn't hand back to automatic control is not touched (like on exit) instead of being set to full speed; a known
  original state is still written, since the killed run may have left the fan at a low PWM (e.g. 0 during an analysis,
  which can take minutes with `runFanInitializationInParallel: false`). With `onExit.speed`, an unknown original PWM
  is written as that speed (through the `pwmMap`, like on exit before the `pwmMap` was computed) instead of full
  speed. A fan whose original state is manual control at a known PWM (or at
  the `onExit.speed` that replaces an unknown one) is not touched if it is in manual control at that PWM or above
  already (e.g. the killed run left it fast under load): it is never lowered while it waits for its controller. An
  automatic or other original control mode is always written, and so is the original state if the current state
  can't be read. So the fan doesn't stay at the last PWM of the earlier run (which may be low or 0) during the sensor warmup and
  the analysis, and its controller still uses the true original state: it restores the fan to it when it stops (see
  [fan-controller.md](fan-controller.md)), also with an `onExit` other than `restore`. All other fans are handed back:
  fans that are not configured anymore, renamed fans, fans whose device in the config changed, and configured fans
  that couldn't be created.
- When the start fails (step 2), and whenever `RunDaemon` returns after step 3, all fans with a saved state are
  handed back. After the fan controllers ran, only the fans whose restore was incomplete are left, and those whose
  controller never ran (e.g. the daemon was stopped right after the start), or that a controller moved out of the
  way. The configured fans are those of the config the daemon was started with and of the current config.
- The fan is found with the part of the fan config that was saved with the state (`FanOriginalState.Fan`: the device,
  `controlMode.onExit`, the configured `pwmMap` and `quirks.enabled`), not with the current config. An hwmon fan is
  resolved again from platform, index and channels, but only among the hwmon devices with the saved identity: the
  `name` and `device/modalias` of the hwmon device and the resolved path of its `device` link
  (`hwmon.DevicePath`). So a platform regex that matches several chips doesn't resolve to another chip that appeared
  meanwhile. After the resolution, the identity is checked again; a device that doesn't match is not touched. One
  hwmon scan, only if needed.
- The saved config of a `cmd` fan decides which commands run, the one of a `file` fan which file is written (as
  root). They are only used if the database passed its permission check (`persistence.CheckDatabaseTrust`): the
  database file is a regular file, not a symlink, and it and its directory are owned by root or the user fan2go runs
  as, and not writable by group (unless the group is root) or others. The loaders of the saved states
  (`LoadFanOriginalState(s)`) check the file they read (`fstat` of the opened file, so it can't be swapped between
  the check and the read) and mark each state (`FanOriginalState.Trusted`). `createFanFromSavedConfig`, which every
  hand back from a saved state uses to create the fan, only creates `hwmon` and `nvidia` fans from an untrusted
  state; any other fan is skipped with a warning, and its saved state is kept (a controller of the fan still uses it:
  it uses the fan of the config, not the saved config). Otherwise a user who can write the database or its directory
  could make fan2go run any command, or overwrite any file, as root. The default database (created by the daemon as
  root with mode `0600` in `/var/lib/fan2go`) passes, and so does a database of a daemon that runs as a normal user
  in a directory of that user.
- `hwmon` and `nvidia` fans are handed back from an untrusted database too: they are only resolved among the devices
  of the machine, so the database can't make fan2go touch anything but a fan. It can still decide how such a fan is
  handed back (e.g. manual control at PWM 0), and the measured `pwmMap` and RPM data that the controllers use. So
  the daemon logs a warning at startup if the database fails the check (`warnAboutUntrustedDatabase`).
- In a directory that fails the check, the database is opened without following a symlink (`O_NOFOLLOW`): with
  `O_CREATE`, a dangling symlink another user put there would create its target as root. The lock file
  (`<dbPath>.lock`, which is truncated) is always opened with `O_NOFOLLOW` and must be a regular file.
- It is handed back like on exit (`controller.HandBackSavedFanState`, `restoreControlMode` with the saved `onExit`).
  `onExit.speed` and the full speed fallback go through the `pwmMap` like on a stop before the `pwmMap` was computed
  (`ResolveRestorePwmMap`, see "`onExit.speed` is a target value" in [fan-controller.md](fan-controller.md)): the
  configured `pwmMap` saved with the state, else the saved maps of the fan id (loaded with the short database
  timeout of 5 s), else full speed (raw 255). A complete restore deletes the saved state.
- If the device can't be found (e.g. its driver isn't loaded yet) and the fan is configured (or the config is
  unknown, step 2), the state is kept: the next start tries again, and a controller of the fan uses it. The warning
  repeats on every start; if the device is gone for good, `fan2go fan --id <id> reset` deletes the state. If the fan is
  neither configured nor found, the state is logged (with the saved control mode and PWM, so the user can check that
  fan) and deleted.
- States saved by older versions don't contain the fan config. They are left to the controller of a configured fan
  with the same id (which saves them again with the fan config); those of other fans are logged and deleted, like
  before. A state whose saved fan config can't be read (e.g. saved by a newer version) is logged and kept: the fan
  may still be in the state the earlier run left behind. If no controller uses it, the warning repeats on every start.
  To clear it, start the version of fan2go that saved it once (it hands the fan back), or configure a fan with the id
  of the state for that device and start fan2go once (its controller uses the state, and deletes it when it hands
  the fan back on exit), or delete it with `fan2go fan --id <id> reset`.
- A state whose hand back is incomplete (e.g. the command of a removed `cmd` fan fails, or the file of a removed
  `file` fan is gone: `cmd` and `file` fans are always "found") is kept, and the warning repeats on every start.
  `fan2go fan --id <id> reset` (also for an id that is not configured anymore) hands the fan back once more like
  here (`internal.ResetSavedFanState`) and then deletes the state, also if that didn't work. The warnings point to
  that command. It creates the fan with `createFanFromSavedConfig` too, so from an untrusted database it doesn't run
  the command of a `cmd` fan or write the file of a `file` fan; it still deletes the state (the user asked to clear
  it). The daemon itself never drops a state because the database is untrusted.
- Errors and panics (e.g. bbolt panics on a corrupt database page) are logged; they don't change the exit code.

In `cmd/root.go` (step 2), it takes the process lock itself, and does nothing if another process holds it or the
database doesn't exist (it doesn't create one). It doesn't run on reload: the stopped controllers delete the entries
of their fans when they hand them back, and keep them for the new controllers if the restore was incomplete.

Each fan controller first creates the database directory (`Persistence.Init`). Then it waits before it touches its
fan: `startupSensorWarmup` (2 s) plus one `tempSensorPollingRate`, so the sensor monitors have fresh readings. Then
it waits up to `fanController.sensorWaitTimeout` for a valid result of its curve (`waitForCurve`). It then
runs the fan initialization if needed, loads the saved curve and PWM mappings (which can still run the 0..255
`setPwmToGetPwmMap` sweep if that map is missing, see [fan-analysis.md](fan-analysis.md)), takes manual control, and
waits `startupUpdateDelay` (1 s) before its first speed update. A database read error stops that fan's controller,
not the daemon. Both delays are fields of the controller with fixed defaults; they are injectable for tests
(`NewFanController`), not configurable by users.

### Goroutines at runtime

```
RunDaemon (run.Group)
├── orchestrator ── per config generation ("cycle"):
│     ├── sensor monitor (1 per sensor)      reads the sensor every tempSensorPollingRate
│     ├── curve evaluator (1)                evaluates all curves every fanController.adjustmentTickRate,
│     │                                      then notifies the subscribed fan controllers
│     ├── fan controller (1 per fan)
│     │     ├── RPM monitor                  every rpmPollingRate (fans with an RPM sensor)
│     │     └── update loop                  one update per evaluator cycle, the only writer to the fan
│     ├── REST API / statistics servers     if enabled
│     ├── push API hub (1)                   with the REST API: samples the registry on each evaluator cycle,
│     │                                      only while a client is connected to GET /stream
│     └── missing hwmon watcher             only if an hwmon sensor or fan wasn't found: rescans, resolves sensors in
│                                            place, requests a reload for fans
├── signal handler                           SIGINT/SIGTERM: shut down, SIGHUP: reload
├── config file watcher                      content change: reload (watches the config directory)
└── profiling webserver                      if enabled (pprof)
```

Data flows one way: sensor monitors write readings and moving averages into the sensors, the evaluator reads them and
stores one result per curve, and each fan controller reads its curve's result after every cycle. The API and the
statistics read the same stored values. Shared objects live in the `registry.Registry` (concurrent maps of fans,
sensors, curves and, for the REST API, the fan controllers).

### Config reload

`SIGHUP` or a change of the config file content triggers a reload (`runOrchestrator`, `waitForReload`):

1. While the current cycle keeps running, `loadNewConfiguration` re-reads, parses and validates the file. If that
   fails, the error is logged and notified ("Reload failed: ... Keeping current configuration."), and nothing else
   happens: no fan is touched. viper replaces its in-memory config only after a successful parse, and
   `configuration.CurrentConfig` is not changed.
2. If a fan controller is analyzing its fan (`FanController.IsInitializing`: the fan initialization or the
   `setPwmToGetPwmMap` sweep runs because there is no usable saved data), the reload is deferred ("Config reload
   deferred until the analysis of fan(s) ... has finished.") and checked again every second. Another reload request
   meanwhile reads the file again: a valid file replaces the deferred config, an invalid one drops it. A shutdown is
   never deferred, and wins over a reload request that arrives at the same time. A shutdown while step 4 runs
   doesn't start the new cycle.
3. The current cycle is cancelled. The orchestrator waits until all fan controllers, sensor monitors and webservers
   have stopped, then stops the curve evaluator. Every fan controller restores its fan on the way out (`onExit`).
   The push API's hub stops with the cycle, which ends all event streams (see
   [Push API](#push-api-an-event-stream-encoded-once-per-cycle)).
4. `applyConfiguration` makes the validated config the current one and creates new objects from scratch (hwmon
   scan, registry, curves, fans, controllers, evaluator, collectors).
5. On success, the new cycle starts. A warning is logged for each key that only applies on startup (`dbPath`,
   `profiling.*`), if this reload changed it and it differs from the value fan2go was started with. If the objects
   can't be created, the error is logged and notified, the old config stays current, and the previous objects are
   started again. `Run` resets the runtime state at its start (`resetRuntimeState`), so a restarted fan controller
   controls the fan like a new one, log-once flags included. It keeps the fan state from before fan2go took over
   the fan, whether the fan still has to be handed back, what it knows about the saved original state in the
   database (see [fan-controller.md](fan-controller.md)), its cumulative statistics counters, and what the kick
   start learned (a fan a kick can't start isn't kicked again). If its last restore was incomplete, that counts as
   a write: `Run` then restores the fan also on early errors.

Fan controllers don't survive a reload. Every fan is handed back to its pre-fan2go state and taken over again by a
new controller after the startup delays.

The config file watcher (`runFileWatcher`) watches the directory of the config file, not the file itself, so it also
sees atomic saves (a temporary file renamed over the config, as vim, most GUI editors, `sed -i` and Ansible do).
Events of other files in the directory are ignored. If the config file is a symlink, the directory of its target is
watched too (re-resolved after each change), and any change in the directory of the symlink is considered. After the
last change, the watcher waits 500 ms (`configWatchDebounce`), then hashes the file and requests a reload only if
the content changed. An inotify queue overflow also makes it check the file. If the watcher can't be set up (e.g. the
inotify limits are reached), stops, or the config directory itself is removed or renamed (inotify drops the watch
then), it warns and notifies once ("Automatic config reload is disabled"), and the daemon keeps running; `SIGHUP`
still reloads. The watcher is not set up again until fan2go restarts.

### Wait for missing hwmon devices

Some drivers register their hwmon device only seconds after fan2go started during boot (e.g. amdgpu, while the GPU
initializes). Each cycle runs `watchMissingHwmonDevices` (`internal/hwmon_watcher.go`) if its registry recorded an
hwmon sensor or fan whose device wasn't found:

1. It logs "Waiting for the hwmon device of sensor gpu to appear ..." and rescans the hwmon chips
   (`getHwmonChips`) after 2 s (`missingHwmonFirstCheckDelay`). The interval doubles after each scan that found none
   of the missing devices, up to 1 min (`missingHwmonMaxCheckInterval`).
2. A scan resolves copies of the recorded configs, like `InitializeObjects` does.
   - A sensor whose device appeared is resolved in place (`HwmonSensor.Resolve`: input, label, index, channel, min,
     max), and logged ("Sensor gpu: its hwmon device appeared, reading ... from now on"). Its sensor monitor reads
     it on its next poll, so the curves that use it can be evaluated again. No reload, no fan is touched.
   - A fan whose device appeared needs a fan controller, which only a new cycle creates. The watcher logs "The hwmon
     device of fan ... appeared, reloading the configuration to control it", requests a reload on the reload channel
     (like `SIGHUP`; nothing if a reload is already requested) and returns. The reload re-reads the config file and
     creates all objects again (see "Config reload"); devices that are still missing are watched by the new cycle.
3. It returns when nothing is missing anymore.

Only sensors and fans whose hwmon device wasn't matched are watched. A fan whose device is found but that can't be
created (e.g. an unreadable file) isn't recorded, so it doesn't trigger a reload on every scan. A device that already
appeared between the startup scan and the first rescan is found by the first rescan.

If the objects of a reload can't be created, the previous objects start again, with the old registry that still
lists the missing fans. The watcher of that cycle only watches the sensors and logs that it doesn't wait for the
fans. Otherwise it would find the device again after 2 s and request the same reload, which would fail the same way
and release all fans every time. Such a failure doesn't depend on the hwmon devices (a fan that can't be created is
skipped), so a retry fails the same way. The next reload that succeeds (after a change of the config file or a
`SIGHUP`) creates the fan controller, and its cycle watches the fans again.

The fan controllers of fans whose curve uses a missing sensor don't apply `onSensorFailure` right away at startup:
they wait up to `fanController.sensorWaitTimeout` (60 s) for their curve without touching the fan (state
`waitingForSensors`, see "Wait for the curve before taking control" in [fan-controller.md](fan-controller.md)).

### Shutdown

`SIGINT` or `SIGTERM` makes the signal handler return, which cancels the shared context. Every fan controller stops
its update loop and RPM monitor and restores its fan (`restoreControlModeOnce`, see
[fan-controller.md](fan-controller.md)). The orchestrator waits for all of them, and the profiling webserver shuts
down. After `g.Run()` returns, `RunDaemon` hands back the fans whose saved state is still there
(`handBackSavedFanStatesOnExit`, e.g. an incomplete restore) and then releases the process lock. `main` shuts NVML down (`nvidia_base.CleanupAtExit`) and exits with code 0.

## Design decisions

### Fail early on config errors, but skip missing hardware

**Decision:** The config is checked in two stages. `ValidateConfig` checks everything that can be checked without
hardware: references between sensors, curves and fans, curve dependency cycles, value ranges, durations, the file
permissions of the config if it contains `cmd` fans or sensors, and the `nvidia.device` regex. Any error stops the
daemon before it touches a fan, with exit code 78. Hardware lookups happen afterwards; a fan or sensor whose hardware
can't be found is skipped with a warning and a desktop notification, and the rest keeps running. The same validation
is available as `fan2go config validate`.

**Why:** An invalid value used to crash the daemon after it had taken manual control (a `time.NewTicker` panic on a
zero polling rate, NaN moving averages); #540 closed those gaps. Exiting with code 0 on config errors hid the failure
from systemd; #550 changed that to code 1, and a dedicated code (78) then stopped the systemd restart loop (see "Exit
codes"). Missing hardware is different: a single wrong `platform` or a removed fan
made the whole daemon refuse to start, leaving every fan uncontrolled (#70, #415).

**Who benefits:** Users editing their config get the error at load time, from the CLI or in `systemctl status`, not
after the fans spun up. Users with changing hardware (removed fan, unplugged disk) keep control of the remaining fans.

**Alternatives considered:** Ignoring invalid values with defaults was not done: a wrong default for a fan control
setting is a safety problem. Failing on missing hardware was the old behaviour and was rejected (#70).

**Trade-offs:** Until a missing sensor has a reading, a curve that uses it can't be evaluated, so its fans wait up to
`fanController.sensorWaitTimeout` and then apply their `onSensorFailure` action (by default, the fans are handed back
to the BIOS). hwmon sensors that appear late during boot are resolved in place; hwmon fans that appear late are picked
up by a reload, which releases all fans briefly (see "Wait for missing hwmon devices"). NVIDIA devices that appear late
(#510) stay skipped until the next reload or restart.
Unknown config keys only produce a warning (`WarnUnknownKeys`), so typos in optional keys load silently with defaults
apart from that warning. Top-level keys starting with `x-` or `.` get no warning: they hold YAML anchors. Viper splits
keys on `.`, so a `.templates` section shows up as an unused top-level key with an empty name.
The hwmon keys that fan2go fills in when it resolves a fan or sensor (`hwMon.sysfsPath`, `rpmInputPath`, `pwmPath`,
`pwmEnablePath`, `hwmonName`, `modalias` of fans, `hwMon.tempInput` of sensors) are fields of the config structs, so
the REST API shows them, but they are not config keys: a config file that sets one fails validation with an error
that names it (`runtimeOnlyKeysError`). Up to 0.16 they were decoded and then overwritten when the fan or sensor was
resolved, so a value had no effect, and `fan2go config validate` accepted e.g. `pwmPath: /etc/shadow`. A non-empty
field of a loaded config can only come from the file: fan2go never validates a resolved config, and the saved state
in the database has its own types (`internal/persistence`).

### Removed config forms are config errors (1.0.0)

**Decision:** The deprecated config forms are removed in 1.0.0. A config that still uses one fails validation (exit
code 78) with an error that names the exact replacement:

| Removed | Replacement |
|---|---|
| `controllerAdjustmentTickRate` | `fanController.adjustmentTickRate`, with the same value |
| fan `controlLoop` | `controlAlgorithm.pid` with the same gains (see [control-algorithms.md](control-algorithms.md)) |
| fan `pwmMap` as a bare map (e.g. `pwmMap: {0: 0, 255: 255}`) | the same points under `pwmMap.values` (step interpolation, as before) |
| sensor `hwMon.index` | `hwMon.channel`, from the `Channel` column of `fan2go detect` (the index counted its rows; validation doesn't read the hardware, so it can't name the channel) |
| `controlAlgorithm.direct.maxPwmChangePerCycle` | `rampUp` and `rampDown` with the same limit per second at the configured `fanController.adjustmentTickRate` (see [control-algorithms.md](control-algorithms.md)) |

The removed keys are still decoded (`Configuration.RemovedControllerAdjustmentTickRate`,
`FanConfig.RemovedControlLoop`, `DirectControlAlgorithmConfig.RemovedMaxPwmChangePerCycle`), only to be rejected;
the bare `pwmMap` is rejected by its decode hook (`removedBarePwmMapError`). A removed key whose field is shown by the REST API keeps its
JSON name there, so the REST output doesn't change; its value is always the zero value.

**Why:** every key that ships in 1.0.0 has to keep working until 2.0.0. Unknown keys only cause a warning, so
dropping a key silently would change the behaviour of an existing config, e.g. a different cycle rate. A hard error
with the replacement makes the change visible at the first start and tells the user what to write.

**Trade-offs:** a daemon with a config that still uses a removed form doesn't start until the config is changed.
Until then, it hands back the fans of an earlier run (see "Startup sequence") and doesn't control any fan, and systemd
doesn't restart it (see "Exit codes").

### Exit codes: 78 for config errors, returned errors instead of `os.Exit`

**Decision:** fan2go exits with one of four codes, defined in `cmd/exitcodes.go`:

| Code | Meaning |
|---|---|
| 0 | Stopped normally (`SIGINT`/`SIGTERM`), or the command succeeded |
| 1 | Any other error: no fan left after skipping missing hardware, the statistics collectors can't be registered, a panic of the orchestrator or another actor, another process holds the lock, an invalid command line, errors of other commands. A failing file watcher only warns |
| 69 | Not supported (`EX_UNAVAILABLE` from `sysexits.h`): a command that prints a single value can't read it because the device doesn't provide it (`global.ErrNotSupported`), e.g. `fan rpm` for a fan without an RPM sensor. Only the CLI commands use it, never the daemon |
| 78 | Config error (`EX_CONFIG` from `sysexits.h`): the config file can't be found, read, decoded or validated, the daemon can't create its curves or the curve evaluator from it, the directory of `dbPath` isn't writable (permission denied, read-only file system), or the daemon finds a database of a newer fan2go (format version) |

Errors caused by the config are marked as `configuration.ConfigError` (`InitConfig`, `ReadInConfig`, `LoadConfig`,
`ValidateConfig`, and the curve and curve evaluator creation in `RunDaemon`; sensors and fans that can't be created
are skipped there). A database directory or lock file that can't be created because of permissions or a read-only
file system is one too (`databaseAccessError`): a restart can't fix it, the `dbPath`, the permissions or the unit have
to be changed. So is a database with a newer format version in the daemon (see [the database format
version](fan-analysis.md#database-format-version-refuse-a-newer-one)): a restart can't fix it either. Other database
errors (e.g. a full disk), and a newer database in the other commands (e.g. `fan init`), exit with 1. An error registering the Prometheus collectors
(`statistics.ReplaceAll` in `initializeFanControllers`) is not caused by the config and exits with 1. The other commands create single objects for display (e.g.
`fan2go fan curve`); an error there exits with 1. Every command returns its errors to cobra (`RunE`); `cmd.Execute` prints
errors that weren't logged yet and maps them to the exit code (`exitCode`); `main` shuts NVML down and calls `os.Exit`.
No other code calls `os.Exit` or a panicking log function. The codes are the same for all commands, e.g.
`fan2go config validate` exits with 78 for an invalid config.

The commands that print a single value print it for humans, with its unit and a newline: `fan speed` without a value
`128 (50 %)`, `fan rpm` `1200 RPM`, `sensor` `46.0 °C`. A value the device doesn't provide is an error wrapping
`global.ErrNotSupported`: `Execute` prints it to stderr and exits with 69. Up to 0.16.0, these cases printed `N/A` to
stdout with exit code 0, the values had no unit (except `RPM: <value>`) and no trailing newline.

**Why (single values):** The CLI is written for humans, so its output can change in any release and isn't part of the
public interface; a bare number without a unit served neither humans nor scripts well. Scripts get a stable,
structured format as an explicit option later ([#417](https://github.com/markusressel/fan2go/issues/417)), which is an additive change. What scripts can rely on today
are the exit codes: 69 means "the device doesn't provide this value" (permanent), 1 a failed read (may work next
time). `N/A` on stdout with exit code 0 looked like a value.

**Why:** Object creation errors went through pterm's `Fatal` printer, which panics: exit code 2 with a Go stack trace
for a config mistake. `os.Exit` in `RunDaemon` skipped the NVML shutdown deferred in `main`. With one code for all
errors, systemd restarted fan2go every 10 s forever on an invalid config, with a desktop notification each time; a
dedicated code lets the unit stop that (`RestartPreventExitStatus=78`).

**Who benefits:** Users running fan2go as a service: an invalid config shows up once as a failed unit instead of a
notification every 10 s. Scripts and packagers can tell config errors from other failures.

**Alternatives considered:** A start limit (`StartLimitBurst`) would also stop the loop on config errors, but also
after real crashes, and only after several notifications. Code 78 for "no fan found" was rejected: the hardware may
appear later (#510), so a restart can help.

**Trade-offs:** After fixing the config, the user has to restart the unit; it isn't retried and the file watcher isn't
running. Exit code 1 for config errors (#550) was never released, so 78 is the first change since 0.16.0 (exit code 0
for config errors of the daemon, 1 for the other commands).

### The actor model: one orchestrator, independent workers

**Decision:** Each subsystem runs in its own goroutine and is stopped through a `context.Context`. The top level is an
`oklog/run` group: when one actor returns, all are interrupted. The orchestrator owns one "cycle" per config
generation and stops it as a whole. The curve evaluator has its own context, which is cancelled only after the fan
controllers have stopped.

**Why:** Reload and shutdown need a single, ordered stop path. Fan controllers are driven by evaluator cycles; stopping
the evaluator last means controllers never wait on a stopped evaluator while they shut down (they don't need it for the
restore either). The structure came with the SIGHUP reload (#497) and the file watcher (#498).

**Who benefits:** Maintainers: every worker has the same lifecycle (start with ctx, stop on cancel, wait on a
`WaitGroup`). Users: a reload and a shutdown restore the fans in the same way.

**Trade-offs:** Any top-level actor that returns stops the whole daemon. Optional actors must therefore not return on
their own errors: the file watcher warns and then waits for the shutdown instead.

### Reload rebuilds everything

**Decision:** A reload reads, parses and validates the new config while the old objects keep running. A config that
fails this keeps the old objects running untouched. A valid config stops all fan controllers (which restore their
fans), then every object is created again. If the objects can't be created, the old objects are restarted with a
reset runtime state, and `configuration.CurrentConfig` keeps the old value.

**Why:** Rebuilding avoids reconciling old and new state (fan IDs, curve graphs, PID state, collectors). An earlier
version kept the controllers and swapped their curves (#497); the code on master rebuilds them. Validation on reload
was added in #540: before, an invalid config was applied on SIGHUP and could crash the daemon. Validating before
the old cycle stops means that a typo in a saved config doesn't hand every fan back to the BIOS for a few seconds.
The objects are still created after the old cycle stopped: object creation swaps the global
`configuration.CurrentConfig`, which the running workers read without a lock.

**Who benefits:** Users who tune curves or PID values (#424) and see the effect without `systemctl restart`.

**Trade-offs:** During a reload each fan is briefly back in its original mode (usually automatic) for the startup
delays, about 3 s plus `tempSensorPollingRate`, and longer if a new fan needs its initialization. A reload doesn't
cancel a running fan initialization (it would start over, since the RPM curve is saved only after a complete run):
it is deferred until no fan is analyzed anymore, which can take a few minutes on the first start. Every reload resets
settings that the controller learned at runtime (e.g. the minPwm offset of a stalling fan), also when the old
controllers are restarted after a failed object creation. The profiling webserver and the persistence are created
once in `RunDaemon`, so `profiling` and `dbPath` changes need a restart; a reload logs a warning for them.

**Alternatives considered:** Keeping the controllers of unchanged fans running (a diff-based reload) would avoid the
handback and the deferral, but needs per-object reconciliation. Letting a second `SIGHUP` force a deferred reload was
not done: the analysis ends on its own, and the extra path adds little.

### Signals: restore before exit, ignore repeated signals

**Decision:** `RunDaemon` subscribes to `SIGINT`, `SIGTERM` and `SIGHUP` (`subscribeSignals`) right after it took the
process lock, before the startup touches a fan, so a signal that arrives during the startup or while the fan
controllers start is queued for the signal handler. The subscription is never
stopped and the channel never closed. After the first `SIGINT`/`SIGTERM`, further signals are logged ("waiting for the fan settings to be restored
(send SIGKILL to force exit)") and ignored until the process exits. A `SIGHUP` while a reload is pending is dropped
(the reload channel has a buffer of one).

**Why:** Closing the channel made a second signal panic with `send on closed channel`, and `signal.Stop` would let the
default action of a second `SIGTERM` kill the process. Both skipped the restore and left fans in manual mode at the
last PWM value (#548).

**Who benefits:** Users who press Ctrl-C twice, and systemd setups where a stop and a reload overlap.

**Trade-offs:** Only `SIGKILL` forces an immediate exit. A shutdown that hangs (e.g. a stuck `cmd` fan script) waits
for the command timeouts; with systemd, `TimeoutStopSec` ends it eventually. After `SIGKILL` or an OOM kill, the
fans are only handed back by the next start (see "Hand back the fans of an earlier run").

### Panic recovery: a failing part must not take down the other fans

**Decision:** Panics are recovered where they can happen during normal operation:

- Fan controller (`Run`, RPM monitor, update loop): the panic is logged with a stack trace and returned as an error.
  The fan is restored if fan2go may have written to it. The other fans keep running.
- Sensor monitor: a panic while reading a sensor counts as a failed reading; the monitor keeps running.
- Curve evaluator: a panic in one curve is stored as that curve's error, so its fans apply `onSensorFailure`. A panic
  of the evaluator itself restarts it after 1 s (`startCurveEvaluator`).
- REST API: echo's `Recover` middleware. Statistics: `net/http` recovers handler panics.
- Orchestrator (`runOrchestrator`, including `waitForReload` and `applyConfiguration`): the panic is logged and
  returned as an error once the fan controllers of the current cycle have stopped and handed back their fans (the
  deferred cleanup of `runOrchestratorCycle` runs on the way out). fan2go then exits with code 1, and systemd restarts
  it. The other actors of `RunDaemon` (signal handler, config file watcher, profiling webserver) are wrapped the same
  way (`recoverActorPanic`): their panic stops the run group, which stops the orchestrator.
- Push API hub and missing hwmon watcher: they are optional, so a panic is logged and stops only that goroutine. The
  streams end; a missing device is found on the next reload.

**Why:** A panic in any goroutine used to end the process without restoring the fans (#548).

**Who benefits:** Everyone with more than one fan, and users of `cmd` fans and sensors, whose scripts are outside
fan2go's control.

**Trade-offs:** A fan whose controller stopped after a panic or error stays restored (uncontrolled by fan2go) until
the next reload or restart. The user gets a "Fan Controller: <id>" notification. A panic of the orchestrator or of
another actor ends the daemon (after the fans are handed back) instead of keeping it running without them. Panics
in other goroutines (e.g. a sensor monitor outside of a sensor read, a webserver outside of a handler) still end the
process; the next start hands back the fans (see "Hand back the fans of an earlier run").

### systemd: hardened unit, restart on any exit

**Decision:** `fan2go.service` starts after the units that load the hwmon modules (`lm-sensors.service` on
Debian/Ubuntu, `lm_sensors.service` on Arch, Fedora and openSUSE, `systemd-modules-load.service`), runs as root with
`Restart=always`, `RestartSec=10` and `RestartPreventExitStatus=78`
(no restart after a config error, see "Exit codes"), passes the config with `-c`
and `--no-style`, and restricts the process: `ProtectSystem=strict` with write access to `/sys/class/hwmon`,
`/sys/class/thermal`, `/sys/devices` and the state directory `/var/lib/fan2go`, device access for hwmon, thermal,
i2c, misc and NVIDIA devices and read-only access to SCSI and extended block devices (`block-sd`, `block-blkext`, for
SMART reads of `disk` sensors), network limited to localhost, a system call filter, `MemoryMax=256M`, `TasksMax=512`.

**Why:** fan2go needs root for sysfs writes, but nothing else of root's power. `Restart=always` brings fan control
back after a crash. A config error can't be fixed by a restart, so it ends the restarts; `systemctl status` shows the
failed unit and the error.

**Who benefits:** Packagers and users running fan2go headless.

**Trade-offs:** After a config error, the user has to restart the unit once the config is fixed. Other errors (e.g. no
fan found) are still retried every 10 s forever. The unit's `IPAddressAllow=localhost` blocks remote Prometheus
scrapes and API clients even when `statistics.host` or `api.host` is `0.0.0.0`; users need a drop-in override with
`IPAddressAllow=`. A `dbPath` outside the unit's directories (`/var/lib/fan2go`, `/etc/fan2go`, `/var/log/fan2go`,
`/run/fan2go`) is read-only under `ProtectSystem=strict` and needs `ReadWritePaths=` (and the directory must exist);
without it, fan2go doesn't start (exit code 78). Both are documented in [Running fan2go](../guides/service.md#systemd).

NVIDIA access needed manual overrides in the past (#472, #510). The unit allows the NVIDIA device groups
(`char-nvidia`, `char-nvidiactl`, `char-nvidia-frontend`, `char-nvidia-uvm`, `char-nvidia-caps`), which cover every
GPU and device nodes created after the start, plus the device paths of the first four GPUs. systemd resolves both when
the unit starts: if the NVIDIA driver is loaded only after that, fan2go can't open the GPU until it is restarted. The
unit is ordered after `nvidia-persistenced.service`, which loads the driver; this only helps if that unit is enabled.

`TasksMax=` counts fan2go's threads and the processes of `cmd` fans and sensors. The Go runtime aborts the process
when it can't create a thread, so the limit (512) is far above what fan2go needs: about one thread per CPU core under
load, plus one thread and one process per running command. A limit of 50 can be reached on machines with many cores.

### Concurrency: leaf locks, one writer per fan, `-race` in CI

**Decision:** Shared state is protected at the object that owns it:

- Each fan has a `sync.RWMutex` around its mutable fields. It is a leaf lock: no I/O and no other fan method runs
  under it (#544).
- Each curve stores its result under its own lock; only the curve evaluator evaluates curves (#553).
- The fan controller's statistics are guarded by a mutex; `GetStatistics` returns a copy.
- The REST API serializes fans, sensors and curves through `MarshalJSON` methods that take a snapshot under the lock.
- Per fan, the update loop is the only goroutine that writes to the fan.
- `configuration.CurrentConfig` is a plain global. Workers read it without a lock. It is only replaced during a reload,
  while all workers of the cycle are stopped.

`make test` runs `go test -race -tags disable_nvml ./...`, and CI runs `make test`, so every pull request is checked
for data races.

**Why:** The RPM monitor, the update loop, the statistics and the API used to access the same fans without
synchronization (#544). Shared curves were evaluated by every fan that used them, concurrently (#553).

**Who benefits:** Maintainers: the race detector catches regressions. Users: no torn values in the API or metrics.

**Trade-offs:** The `CurrentConfig` invariant ("only written while everything is stopped") is a convention, not
enforced by the type system. NVML code is excluded from the race-checked test run (`disable_nvml`).

### Time is injected

**Decision:** Code that waits or measures time uses `util.Clock` (`Now`, `After`, `NewTicker`). Production uses
`util.RealClock`; tests use `util.FakeClock`, which only moves on `Advance`. The fan controller, the sensor monitor,
the curve evaluator and the fan analysis take a clock; the control loops get the controller's time (`now`) on every
`Cycle`. All waits in the controller are context-aware (`sleepWithContext`), so a shutdown during a startup delay
or a PWM sweep returns right away (#542).
User-facing delays are config keys: `fanResponseDelay`, `fanController.pwmSetDelay`
(global and per fan), the `analysis.*` delays and the `timeout` of `cmd` fans and sensors.

**Why:** Time-based behaviour (warm-up, stall detection, staleness, PWM write failure timeouts) was tested with real
sleeps or not at all. Hard-coded timeouts didn't fit slow `cmd` scripts.

**Who benefits:** Maintainers: deterministic, fast tests. Users with slow fans or scripts: tunable delays.

**Trade-offs:** The startup delays (2 s warm-up, 1 s update delay) and the PWM write failure timeout (10 s) are
constants. Not every component takes a clock yet (e.g. the evaluator restart delay). The notification worker can't
use `util.Clock` (`util` imports `ui`); its wait is a replaceable function (`workerWait`) instead.

### Statistics: local only, no hardware reads on scrape

**Decision:** The Prometheus exporter (`statistics.enabled`) listens on `127.0.0.1:9000` by default and serves
`/metrics`. A scrape only reads values fan2go maintains anyway:

| Metric | Meaning |
|---|---|
| `fan2go_sensor_value{id}` | Moving average of the sensor, as used by the curves, in millidegrees Celsius; missing until the first successful reading |
| `fan2go_sensor_stale{id}` | 1 while the curves reject the sensor value (no reading yet, or older than `sensorStaleTimeout`) |
| `fan2go_sensor_last_reading_timestamp_seconds{id}` | Unix time of the last successful reading; missing until there is one |
| `fan2go_sensor_read_failures_total{id}` | Failed readings since the sensor was created (start or reload) |
| `fan2go_curve_value{id}` | Value of the curve's last evaluation, 0-255; missing while it failed and before the first one |
| `fan2go_curve_failing{id}` | 1 if the curve's last evaluation failed, 0 if it succeeded; missing before the first one |
| `fan2go_fan_pwm{id}` | Raw PWM value (0-255, after the `pwmMap`) the fan reported when it was read last (API `pwm`); missing if the fan can't report it |
| `fan2go_fan_target_pwm{id}` | Target PWM value (0-255, before the `pwmMap`) the controller last chose (API `targetPwm`); missing while it doesn't control the fan |
| `fan2go_fan_rpm{id}` | RPM (revolutions per minute) the fan reported when it was read last (API `rpm`); missing without RPM sensor |
| `fan2go_fan_rpm_moving_avg{id}` | RPM moving average (`rpmRollingWindowSize`, API `rpmMovingAvg`); missing without RPM sensor |
| `fan2go_controller_unexpected_pwm_values_total{id}` | Third party changes of the fan's PWM: mismatches confirmed by a second read, and series of 3 restores within 60 s that no read confirmed |
| `fan2go_controller_pwm_read_glitches_total{id}` | Unexpected PWM readings that a second read didn't confirm, without a write of fan2go in between (read glitches; fan2go restores every unexpected value at once, so most glitches are counted in the next metric) |
| `fan2go_controller_pwm_restores_total{id}` | Writes that restored the target after the fan reported another PWM value (lower or higher) that wasn't confirmed as a third party change (yet): read glitches, or a third party; at most one per readback window |
| `fan2go_controller_control_mode_read_glitches_total{id}` | Unexpected control mode readings that a second read didn't confirm, without a restore of fan2go in between |
| `fan2go_controller_min_pwm_increases_total{id}` | Automatic minPwm increases because a `neverStop` fan stalled |
| `fan2go_controller_min_pwm_offset{id}` | Current offset (in target PWM steps) added to the fan's minPwm because of stalls |
| `fan2go_controller_stalls_total{id}` | Stalls of the fan, with and without `neverStop`, once per stall until the fan spins again (see [fan-controller.md](fan-controller.md#neverstop-stall-detection)) |
| `fan2go_controller_kick_starts_total{id}` | Kicks that should start the fan from standstill (each attempt counts) |
| `fan2go_controller_failed_kick_starts_total{id}` | Kicks after which the RPM sensor didn't show the fan spinning |
| `fan2go_controller_kick_start_pwm{id}` | PWM value of the last kick *before* the `pwmMap` (like `fan2go_fan_target_pwm`), 0 if there was none in this run |
| `fan2go_controller_state{id,state}` | 1 for the controller's current state, 0 for the others (see [fan-controller.md](fan-controller.md#controller-state)) |
| `fan2go_stream_clients` | Clients connected to the event stream of the REST API (`/stream/`) |
| `fan2go_stream_events_total{type}` | Events handed to the stream clients, by `type` (`snapshot`, `history`, `values`, `fan`, `warnings`) |
| `fan2go_stream_values_dropped_total` | `values` events a stream client never got, because a newer one replaced them before the client was ready (slow clients) |
| `fan2go_stream_disconnects_total{reason}` | Streams that ended, by `reason`: `client` (the client left), `writeTimeout` (it stopped reading) or `closed` (config reload or shutdown) |
| `fan2go_stream_rejected_total` | Streams refused with `503` because `api.maxStreamClients` clients were connected already |
| `fan2go_stream_encode_errors_total` | Times data of the stream couldn't be encoded as JSON. Should stay 0; the errors are logged, at most every 5 minutes per item |

Counters end in `_total`, names are snake_case, and no gauge has a name that sounds like a counter
(`TestCollectors_MetricNamesFollowConventions` checks these rules). Label values are camelCase, like the enum values
of the config and the API. A metric has the name and the meaning of the field of the API it exports (see the
[glossary](#glossary)): `fan2go_fan_pwm` is the raw value read back (`pwm`), `fan2go_fan_target_pwm` the target before
the `pwmMap` (`targetPwm`), and `fan2go_controller_kick_start_pwm` is a target as well (see
[fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)). fan2go 1.0.0 renamed the metrics of 0.16 that
broke these rules, without aliases (`..._count` counters, camelCase names, `fan2go_curve_error`, and
`fan2go_fan_pwm`/`fan2go_fan_rpm`, which had other meanings than the API fields of the same name): aliases would have
kept the inconsistency visible in every dashboard for the whole 1.x series.

The `fan2go_stream_*` metrics count since the process started, not since the last config reload: the event stream
ends on every reload, so per-reload counters would hide how often clients reconnect.

The default Go and process collectors of `client_golang` are exported as well. The fan2go collectors are created
for the objects of a config after all of them exist, and then replace the previous collectors in one step
(`statistics.ReplaceAll`). A reload that fails before that keeps the collectors of the old objects, which are
restarted.

A sensor keeps exporting its last value while it is stale: it is a real past measurement, and `fan2go_sensor_stale`
says it is old. A failed curve exports no value: its last good value no longer controls the fans (they are at max
or handed back), so a dashboard would look normal while it isn't. The controller state is one enum-style metric
(the usual Prometheus pattern for a state set), so `fan2go_controller_state{state=~"stopped.+"} == 1` alerts on
every controller that stopped because of an error.

**Why:** The exporter used to listen on all interfaces and read every sensor and fan on every scrape: anyone who
could reach the port could run `cmd` scripts, SMART ioctls and NVML calls (#550).

**Who benefits:** Everyone with the exporter enabled: scrapes have no side effects. Users on shared networks.

**Alternatives considered:** Binding to all interfaces by default was rejected for the reason above.

**Trade-offs:** This is a breaking change for remote scrapes: set `statistics.host: 0.0.0.0` (and override the systemd
network restrictions). Values lag slightly behind the hardware. Missing samples (`fan2go_sensor_value` before the
first reading, `fan2go_curve_value` while the curve fails) need `absent()` or the matching status metric in alerts.
There are no metrics for failed fan RPM reads or PWM writes yet.

### REST API: read-only, local, off by default

**Decision:** The REST API (`api.enabled`, default `127.0.0.1:9001`) serves `GET /alive`, `/fan`, `/fan/<id>`,
`/sensor`, `/sensor/<id>`, `/curve`, `/curve/<id>`, `/controller`, `/controller/<fan id>`, `/warnings` and the event
stream `/stream` (see [Push API](#push-api-an-event-stream-encoded-once-per-cycle)). It has no write endpoints:
other methods on these paths get `405 Method Not Allowed`. There is no authentication.

Every error, the API's own (an unknown id: `404`, an invalid stream parameter: `400`, the stream while the hub is
closed or `api.maxStreamClients` clients are connected: `503`) and echo's (unknown path: `404`, `405`, a handler error: `500`), is an RFC 9457 problem detail
(`echo.ProblemDetailsHTTPErrorHandler`: `type`, `title`, `status`, `detail`, as `application/problem+json`). It is a
standard shape that echo already implements, with no error codes of its own: clients match on the status. The detail
of a `500` is logged, not sent. Before 1.0.0, the API's errors were `{"name", "message"}` and echo's
`{"message"}`.

Besides their `value` (moving average), sensors show their reading status (`lastReadingTime`, `consecutiveFailures`, `readFailures`,
`stale`), curves the result of their last evaluation (`error`, `evaluatedAt`), and `/controller` the state of each
fan controller (`id`, `state`, `since`, `error`, see [fan-controller.md](fan-controller.md#controller-state)).

Fans, sensors and curves also have a `warnings` list (always present, `[]` if empty) of `{"code", "message"}`
entries: problems fan2go detected about the item that are otherwise only logged. `code` is a stable camelCase
identifier for clients, `message` the human-readable text. `/warnings` lists all of them with the `kind` (`fan`,
`sensor`, `curve` today) and `id` of their item, so a client can show a count without fetching every item. `kind` and
`code` are open sets: new releases can add values, and `id` can be empty for a warning that isn't about a single item. The only warning
so far is the fan warning `flatRpmCurve` (see [fan-analysis.md](fan-analysis.md#how-the-result-is-used)).

The warnings are held in a `warnings.Store` of the registry, keyed by (kind, id, code). It is state, not history:
setting a warning again replaces its message, and the code that detects a condition also clears it when the condition
is gone (a fan controller clears the `flatRpmCurve` warning of its fan when `Run` starts and sets it again only if the
curve data is flat). A config reload creates a new registry, so warnings of removed items disappear. The API adds the
`warnings` field to the JSON of each item (`internal/api/warnings.go`), the items themselves don't know about it. The
store is meant to also hold config-level warnings later (as a new kind).

**Why:** It lets UI clients show the daemon's state. Without authentication, binding to localhost is the safe default.

**Formats:** All object keys are camelCase; `TestRestApi_JsonKeysAreCamelCase` fails for a Go field name without a
json tag. The hwmon paths of fans and sensors (`sysfsPath`, `rpmInputPath`, `pwmPath`, `pwmEnablePath`, `tempInput`)
had their Go names in 0.16; clients written in Go that decode them into untagged fields (like fan2go-tui) still get
them, since `encoding/json` matches keys case-insensitively. Every duration (`time.Duration`, `UnitDuration`,
`SecondsOrDuration`) is integer nanoseconds, as in 0.16 (`TestRestApi_DurationsAreNanoseconds`). Points in time are
RFC 3339 strings.

**Fans:** every fan type has the same fields: those of `apiv1.Fan` (the push API, built by `live.FanData`, so both
always agree), plus `quirks` (the known hardware quirks entry, `null` if none) and `warnings`, with the same `null`
rule as the push API (see [Push API](#push-api-an-event-stream-encoded-once-per-cycle)). Before 1.0.0, the fans
serialized themselves: file and cmd fans had no limits and no `label`, but a `movingAvg` that nothing wrote, and
nvidia fans had internal flags under their Go names.

**Trade-offs:** The JSON shape of sensors and curves is their internal structure, so internal refactorings can
change it; golden-file tests pin the output (#544). Only the endpoints and the fields documented in [API](../reference/api.md) are
covered by semantic versioning (see [Versioning](#versioning-and-upgrade-notes)); the embedded `config`
objects follow the config keys. Durations are nanoseconds rather than strings like `"2s"`, so the
0.16 fields keep their format and all durations have one unit. `fanResponseDelay` was an integer number of seconds in
0.16 and serializes as nanoseconds now, but no endpoint returns the global config.

**Encoding:** The list endpoints (`/fan`, `/sensor`, `/curve`) read the items without copying them (their
`MarshalJSON` takes a snapshot under their lock) and indent each item right into the response
(`allItemsJson`, `internal/api/warnings.go`). Before the push API, they deep-copied all items with `reprint`,
marshalled them, and had echo's `JSONPretty` parse and indent the result again; with a client polling `/fan` every
500 ms, that was the daemon's biggest allocator. The output is byte-identical (golden files, and `TestAllItemsJson_SameBytesAsJsonPretty`).
The registry's item maps are read with `IterCb`, not `ConcurrentMap.Items`, which starts a goroutine per shard.

### Push API: an event stream, encoded once per cycle

**Decision:** `GET /stream` on the REST API port is a server-sent events stream (`text/event-stream`) of the state of
all items. The first event of every connection is a `snapshot` (all fans, sensors, curves, controller states and
warnings, with their config), then a `history` event (the values of the last minutes, see below), followed by `values` events (the values that change during control), `fan` events (a
fan's config, RPM curve or PWM limits changed) and `warnings` events (all current warnings, after a change). The wire
types and a Go client are the public package `pkg/api/v1` (`apiv1`); [API](../reference/api.md) documents the protocol.

A `live.Hub` (`internal/live`) per orchestrator cycle samples that cycle's registry:

- It ticks on the curve evaluator's cycle signal (`CurveEvaluator.Subscribe`), so a `values` event shows the curve
  results the fan controllers act on in the same cycle. Without an evaluator it uses its own ticker at
  `fanController.adjustmentTickRate`.
- It only works while a client is connected. Without one, it doesn't receive the cycle signals (the evaluator drops
  them, as for any slow subscriber), so the stream costs nothing until it is used.
- Per cycle, it reads the values through the items' accessors (each takes the item's lock, no I/O, no copies of the
  items): the last PWM and RPM readings and the RPM moving average of the fans (`fans.LastReadingsOf`), the target
  PWM value of their controllers (`GetTargetPwm`), the moving average and reading status of the sensors, the stored
  curve results and the controller states. It records them in
  the history (every cycle), and if a client's interval has passed, it encodes one `apiv1.Values` once, as a complete
  event, and hands the same bytes to every client whose interval has passed.
- Each client has an interval (`?interval=`, a Go duration), rounded up to whole cycles; `0` (the default) means every
  cycle. A client holds at most one pending `values` event: a newer one replaces it (drop oldest). The hub never
  blocks on a client, and the evaluator never blocks on the hub.
- About once per second (rounded up to whole cycles), the hub compares the static data of each fan (label, config
  JSON, `minPwm`/`startPwm`/`maxPwm`, RPM curve data) with what it sent last, and the version of the warnings store
  (`warnings.Store.Version`, incremented on every change). A change is sent as a `fan` or `warnings` event. These are
  queued apart from the `values` event, so they are never dropped: a newer `fan` event of the same fan or a newer
  `warnings` event replaces the pending one, since each carries the full state.
- A new client gets its snapshot and its history under the hub's lock, between two cycles. The first client's
  snapshot is the base of the change detection; the hub forgets it when the last client leaves.

**History:** right after the snapshot, a new client gets a `history` event (`apiv1.History`) with the values of the
cycles the hub recorded in the last 15 minutes (`live.Options.HistoryRetention`), one entry per cycle, oldest first: the times and,
per item, a series each of the fans' PWM, target PWM, RPM and RPM moving average, the sensor values and the curve values. It has
no `id:`. `?history=` (a Go duration) limits it to the cycles after snapshot time minus that duration, `0` asks for
none; there is no event if nothing (within the limit) was recorded.

- The hub records while it is active, i.e. while at least one client is connected, every cycle (also if no client is
  due for a `values` event), from the same reads that build the `values` event: no extra reads of the items and no
  encoding per cycle. Recording a cycle doesn't allocate.
- The values are kept in columns, in rings of a fixed capacity (the cycles of 15 minutes at the tick rate, 4500 at
  200 ms) that all share the position: a ring of times (unix nanoseconds), and per fan rings of PWM, target PWM and
  RPM (`int32`) and RPM moving average, per sensor and per curve a ring of values (`float64`). With 4 fans, 6 sensors
  and 5 curves, that is 176 bytes per cycle, 790 KB for a full buffer. The rings are allocated when the first client
  connects, not before.
- The items are fixed per hub: they are taken from the first recorded cycle. The values of an item missing from a
  cycle (can't happen within a config) are `null` in the event, and so is a value that is NaN or infinite (JSON has
  no such numbers): a gap, which a graph shows as such, instead of a repeated or made-up value. The rings mark gaps
  with `math.MinInt32` and NaN, so recording doesn't need a second array.
- The event is limited to 8 MiB (`maxHistoryEventSize`), half the event size the client of `pkg/api/v1` accepts: the
  capacity of the rings is at most the entries that fit, with the longest encoding of every value. This only
  shortens the history with about 100 items or more at 200 ms, or with very short tick rates.
- At most `api.maxStreamClients` clients (default 10) can be connected at the same time; `Subscribe` refuses more
  before it builds their snapshot, and the stream answers them with `503` (counted in
  `fan2go_stream_rejected_total`). A slow client holds its history event of up to 8 MiB until it has read it: about 30 of them would exceed the `MemoryMax=256M` of the systemd
  unit, and the OOM kill (SIGKILL) would leave the fans where they are, without restoring them. 10 leaves room for
  several TUIs, a desktop widget and scripts.
- The buffer is kept when the last client leaves: the hub stops recording then, and the next client's history has a
  gap in the times. A config reload starts a new hub and an empty history.
- The event is encoded once per new client with `encoding/json`, from a copy of the rings in the columnar
  `apiv1.History`. A full 15 minute history of the setup above is about 1.3 MB (moving averages with many decimals;
  whole numbers make it smaller) and takes about 5 ms to encode, allocating about 5 MB once. A hand-written encoder
  straight from the rings was measured at 3.5 ms and 1.5 MB, not worth the code that has to match `encoding/json`.
- The snapshot is read under the same lock right after the last recorded cycle, and carries its `seq`: the last entry
  of the history is the cycle of the snapshot (if the hub was active until then), and the first `values` event the
  next cycle, so nothing is missing or duplicated between them except that last cycle, whose values the snapshot
  reads again.

**Missing values:** every field of the `apiv1` types is always present; a number, time, map or object an item
doesn't have is `null` (pointers in Go), strings without a value are empty. So `null` means "not supported" or "not
known yet" and `0` is a value: a fan without RPM sensor has `rpm: null`, a stopped fan `rpm: 0`. The sources say
which values they have: `fans.LastReadings` has pointers that a fan sets on its first successful read (a cmd fan
without `getRpm` returns an error, not 0; an nvidia fan never sets `pwm`, NVML reports the measured speed, not the
PWM value), `fans.PwmLimitsOf` returns nil for the limits an hwmon or nvidia fan has neither configured nor derived
from its RPM curve, and the controller's target is nil while it doesn't control the fan. A single rule is simpler for
clients than "omitted" for some fields and "zero" for others, and keeps the fields visible for exploration with
`curl`.

The `config` of each item in the snapshot is the same JSON as the `config` field of `/fan/<id>`, `/sensor/<id>` and
`/curve/<id>`. `snapshot` and `values` events carry `seq`, the number of the cycle,
also as the event `id:`. It counts the cycles the hub was active in, and only goes up within a generation.
`generation` is `<daemon start in unix nanoseconds>-<number of the orchestrator cycle>` today (every reload starts
a new cycle and hub, which counts `seq` from 0 again, even a reload that fails and keeps the old config), but opaque
for clients (compare it for equality only): a client that reconnects and sees another generation knows that the items may have changed. A `: ping` comment every 15 s (`apiv1.PingInterval`, part of the contract) keeps idle connections
(long intervals, long control cycles) alive through proxies and lets clients detect dead connections without knowing the
cycle: the Go client passes the comments on through `StreamOptions.OnPing`; the stream also sets `X-Accel-Buffering: no` for nginx.

**Lifecycle on reload:** the hub and the REST server of a cycle stop with the cycle's context. The hub closes all
subscriptions then, which ends the stream handlers, so the server's graceful shutdown (5 s timeout) doesn't wait for
them. A write of a chunk of 64 KiB to a client may take at most 10 s (`streamWriteTimeout`, the deadline is set
again per chunk): a client that stops reading but keeps the connection open would otherwise block its handler
forever, since the graceful shutdown doesn't close connections when it times out, and the handler would keep the old
registry alive. Per chunk, not per write of the initial events: with one deadline for the snapshot and a history of
up to 8 MiB, a client slower than about 800 KB/s never got them; per chunk, about 6.5 KB/s are enough. New connections after the hub stopped get `503`. The client sees the end of the stream (`apiv1.Client.Stream`
returns `io.ErrUnexpectedEOF`), reconnects to the new cycle's server and starts over with its snapshot. `Last-Event-ID`
is not supported: a reconnect always gets a full snapshot.
All webservers of the daemon (REST, statistics, profiling) close connections that don't send a request header
within 10 s or stay idle between requests for 2 minutes. They set no read or write timeout for whole requests: the
stream and pprof profiles are long responses.

**Why:** UI clients (fan2go-tui) polled `/fan` every 500 ms. Each poll copied and encoded all items, even if the
values hadn't changed, and the client still saw the values up to one poll late. The stream encodes the values once per
cycle for all clients, sends only what changes, and shows each cycle's values right away. Server-sent events need no
dependency and no upgrade handshake, work through HTTP proxies and with `curl`, and fit a one-way stream; the API is
read-only, so there is nothing to send back. The types are a separate package, independent of the internal
structures, so that internal refactorings don't change the contract, and clients don't need to import `internal/`.

**Alternatives:** WebSockets (a dependency and a handshake, for a two-way channel that isn't needed). Long polling or
ETags on the REST endpoints (still one request per update, and every request encodes everything). A diff per cycle
instead of all values (smaller events, but a client that missed one would need a new snapshot, and the values of a
handful of fans are small).

**Why a history:** a client that starts (e.g. a TUI with graphs) would otherwise show empty graphs and need minutes to
fill them. The daemon has the values anyway; keeping the last minutes costs well under a megabyte, and only once a
client used the stream. Recording only while clients are connected keeps the promise that the stream costs nothing
until it is used, at the price of gaps: the history only covers the times some client was connected since the last
reload (e.g. a TUI that is closed and opened again sees its previous session and a gap). Recording always would fill
the gaps, but cost memory and work on every daemon, also on those that never use the stream. A separate history
endpoint was not needed: the history belongs to the snapshot, and sending it on the same connection under the same
lock leaves no gap between the history and the first `values` event.

**Trade-offs:** A client that reads too slowly skips `values` events; for display, only the newest matters. `fan2go_stream_values_dropped_total` counts the skipped events, `fan2go_stream_disconnects_total{reason="writeTimeout"}` the clients cut off by the write timeout (see [Statistics](#statistics-local-only-no-hardware-reads-on-scrape)).
`values` contains all items every time, also those that didn't change. The contract allows less: an item missing from a
`values` event keeps its last value, so a later release can leave out unchanged items without breaking clients. The static data of the fans is compared
about once per second, so a `fan` event can lag up to a second behind the change. The hub reads the config JSON and
copies the RPM curve data of every fan for that check while a client is connected. While a client is connected,
the hub reads all items every cycle for the history, also if no client is due for a `values` event (a few
microseconds per cycle). The history event of a full buffer is large (about 1.3 MB for 4 fans, 6 sensors and 5
curves) and sent to every new client; clients that don't need it ask for less or none with `?history=`. The history
has the values of the `values` events of the items, but not the reading status of the sensors, the curve errors or
the controller states.

**Encode errors:** The events only contain numbers, strings and times, and values that JSON can't hold (NaN, infinite)
are sent as null (or left out of the RPM curve data). If encoding still fails, the hub logs the error the first time,
then at most every 5 minutes per item with the number of errors in between, and once more when it works again;
`fan2go_stream_encode_errors_total` counts every error. A `values` event that can't be encoded is skipped, a snapshot
that can't be encoded answers the new stream with 500. Logging every error would write one line per cycle.

### Notifications: tell the desktop user, never block the control path

**Decision:** Errors that need the user's attention (config errors, skipped fans and sensors, a stopped fan controller,
webservers that can't start, fatal errors) are logged and sent as desktop notifications via `notify-send`
(`internal/ui/notification.go`). fan2go finds graphical sessions with `who` (preferring the `DISPLAY` from its
environment; the unit sets `DISPLAY=:0`). As root, it uses `systemd-run --user --machine=<user>@.host` to reach the
user's session bus. If no session exists yet, notifications are queued (at most 100, the oldest are dropped) and a
background worker retries every second. Every external command has a 5 s timeout. The queue lock is never held while
a command runs, so queueing a notification doesn't wait for the worker.

**Why:** A daemon's log is easy to miss; a failing fan controller is a hardware risk (#79). The timeouts were added
because a hanging D-Bus could block a fan controller that was stopping after an error; the fan is now restored before
the user is notified (#548).

**Who benefits:** Desktop users. Headless systems lose nothing but a few `who` calls.

**Trade-offs:** Notifications depend on `who`, `systemd-run` and `notify-send` being present and permitted by the
unit's sandbox. Queued notifications are kept until a session appears; beyond 100, the oldest are lost (they are in
the log).

### Build variants: `disable_nvml`

**Decision:** NVIDIA support (NVML via cgo) is behind the build tag `disable_nvml`: with the tag, stub files replace
the NVIDIA fans, sensors and the NVML handle. CI builds both variants for every architecture with GoReleaser
(`.goreleaser.yaml`; locally `make build` and `make build-no-nvml`), release binaries with the suffix `-no-nvml` are
the `disable_nvml` variant. The `.deb` and `.rpm` packages ship the NVML variant. The test suite runs with
`disable_nvml`.

All release binaries are built on Ubuntu 26.04. They don't link libsensors: fan2go loads `libsensors.so.5`,
`libsensors.so.4` (Fedora, RHEL, openSUSE) or `libsensors.so` at runtime and detects the hwmon chips in sysfs if none
is installed (see [sensors](sensors.md#libsensors-is-loaded-at-runtime-with-a-sysfs-fallback)). So the plain
binaries, the `.deb` and the `.rpm` packages contain the same binary, and the packages only recommend libsensors. CI
rejects binaries that need a glibc newer than 2.34 or have a `NEEDED` entry for libsensors, and runs `fan2go detect`
with libsensors on every architecture.

The NVML variant doesn't link `libnvidia-ml`: go-nvml leaves the NVML symbols unresolved at link time and loads
`libnvidia-ml.so.1` with `dlopen()` when fan2go initializes NVML. The binary is linked with lazy binding
(`-z lazy`), so it starts on machines without the NVIDIA driver; NVML initialization then fails and fan2go runs
without NVIDIA devices. CI checks that the NVML variant has the NVML symbols and the `disable_nvml` variant has none.

**Why:** NVML needs cgo at build time and the NVIDIA driver at runtime; some users don't want NVIDIA code in the
binary at all.

**Trade-offs:** NVIDIA code is not covered by `make test`. A config with `nvidia` fans or sensors fails validation in a
`disable_nvml` build ("This version of fan2go was built without NVIDIA (nvml) support"). The NVML variant doesn't
start with `LD_BIND_NOW=1` set, since the dynamic linker then has to resolve the NVML symbols at startup.

### Versioning and upgrade notes

**Decision:** fan2go follows semantic versioning, strictly from `1.0.0` on (`RELEASING.md`). Releases up to `0.16.0`
used the pre-1.0 convention. The public interface is:

- config keys, their documented semantics and their defaults,
- the config file search paths and the environment variables with the `FAN2GO_` prefix,
- exit codes, signals (e.g. `SIGHUP` reloads the config),
- CLI commands, subcommands and flags (not their output, see below),
- metric names, labels, types and their documented meaning,
- the push API, the contract for applications: the Go package `pkg/api/v1` (its types and the client) and the event
  stream `GET /stream` (its event types, their fields and the `interval` and `history` parameters). Its values of open
  sets (warning kinds and codes, controller states) can grow in any release. The package
  stays in the main module: its import path follows fan2go's major version (`.../fan2go/v2/pkg/api/v1` from 2.0.0
  on), so a major release changes it even if the types don't change. A separate module would avoid that, at the cost
  of tagging and releasing two modules,
- the REST API endpoints, their status codes and the fields documented in [API](../reference/api.md). The REST API is legacy from
  1.0.0 on: it stays, but everything else in its bodies is best effort (it follows the internal structures),
- the database format: a new version reads the database of an older one. An older version refuses to use the
  database of a newer one with a higher format version, without changing it (see
  [the database format version](fan-analysis.md#database-format-version-refuse-a-newer-one)).

A change is breaking if it changes any of these incompatibly, so that an existing user may notice it after upgrading
without changing anything. A change of the control behaviour that can make a fan run slower or stop where it didn't
before is breaking as well, even as a bug fix, and even if it is only a change of timing or tuning.

Why the push API and not REST: the REST bodies are the internal structures of fans, sensors and curves (with
golden-file tests, but every refactoring touches them), while `pkg/api/v1` has its own types with a documented
`null` rule and PWM domains, a Go client, and costs the daemon one encoding per cycle instead of one per poll.
Covering every REST field as well would freeze the internals.

Not covered: the output of the CLI (it is written for humans; machine-readable output is planned as an explicit
option, see [#417](https://github.com/markusressel/fan2go/issues/417)), log lines, warning texts, and the exact timing
and tuning of the control behaviour within its documented semantics (e.g. detection delays, kick values, analysis
heuristics), unless the change can make a fan run slower or stop (see above). Changing them is a bug fix or a
feature, not labeled `breaking-change`; describe it in the PR's upgrade notes if users may notice it, so it reaches
the release notes.

Every PR has a "Breaking changes / upgrade notes" section; breaking PRs get the `breaking-change` label, which
Release Drafter turns into a release notes section and a major version bump. For each release with breaking changes,
an entry is appended to `packaging/aur/fan2go.install`; pacman prints it when a user upgrades across that version, for
both `fan2go` and `fan2go-git`. AUR packages are published manually with `packaging/aur/publish.sh`.

**Why:** fan2go controls hardware; a silently changed default (e.g. `statistics.host`, exit codes, stricter
validation) can break monitoring or stop the daemon after an unattended upgrade.

A narrower contract would leave users without warning; a wider one, covering every line of output and every timing,
would make nearly every control fix a major release, until the major versions say nothing.

**Who benefits:** Users of the Arch packages, packagers and anyone reading release notes.

**Trade-offs:** Upgrade notes are a manual step at release time. `fan2go-git` users get the warnings only once the
version is tagged, after they already run the change. The Makefile's `VERSION` default must be bumped by hand.

## Glossary

The REST API, the event stream (`pkg/api/v1`) and the metrics use the same name for the same value:

| Name | API field | Metric | Meaning |
|---|---|---|---|
| PWM | `pwm` | `fan2go_fan_pwm` | The PWM value the fan reported when fan2go read it last: a *raw* value (after the `pwmMap`), 0-255. `null` (no metric) if the fan can't report it |
| Target PWM | `targetPwm` | `fan2go_fan_target_pwm` | The PWM value fan2go last chose for the fan: a *target* value (before the `pwmMap`), 0-255, in the domain of `minPwm`, `startPwm`, `maxPwm`, the keys of `fanCurveData` and `fan2go_controller_kick_start_pwm`. `null` while fan2go doesn't control the fan |
| RPM | `rpm` | `fan2go_fan_rpm` | The RPM the fan reported when fan2go read it last (revolutions per minute). `null` without RPM sensor |
| RPM moving average | `rpmMovingAvg` | `fan2go_fan_rpm_moving_avg` | The moving average of the RPM (`rpmRollingWindowSize`), in revolutions per minute, which the controller uses (stall detection, analysis). `null` without RPM sensor |
| Sensor value | `value` | `fan2go_sensor_value` | The moving average of the sensor's readings (`tempRollingWindowSize`), the value the curves use, in millidegrees Celsius (`46000` is 46 °C; `file` and `cmd` sensors report this unit too). The single readings aren't exposed. `null` before the first successful reading |
| Curve value | `value` | `fan2go_curve_value` | The result of the curve's last successful evaluation, 0-255 in curve units (`255` is 100 %), before the scaling to the `minPwm`..`maxPwm` of a fan |

Raw and target PWM values are the same for a fan whose `pwmMap` is the identity, and differ otherwise (see
[fan-controller.md](fan-controller.md#from-curve-value-to-pwm-value)). `null` means that the item doesn't have the
value (not supported, or not known yet); `0` is a value (e.g. a stopped fan). Enum values (controller states,
warning codes, metric label values) are camelCase, like the enum values of the config. Durations are integer
nanoseconds, points in time RFC 3339.

## Configuration

All top-level and nested global keys (defaults from `setDefaultValues` in `internal/configuration/config.go`). A
duration needs a unit (`200ms`, `10s`), see [Durations](../configuration/index.md#durations).

| Key | Default | Unit | Notes |
|---|---|---|---|
| `dbPath` | `/var/lib/fan2go/fan2go.db` | path | Persistence of fan analysis results and original fan states ([fan-analysis.md](fan-analysis.md)), not reloadable |
| `runFanInitializationInParallel` | `true` | - | `false` analyzes one fan at a time ([fan-analysis.md](fan-analysis.md#optional-serialized-initialization-runfaninitializationinparallel)) |
| `maxRpmDiffForSettledFan` | `20` | RPM | Lower bound of the allowed drift while the fan analysis waits for a fan to settle, and of the flat RPM curve check. Must be >= 0 |
| `fanResponseDelay` | `2s` | duration | Only used by the fan analysis (readback retries, small steps). Must be >= 0 |
| `tempSensorPollingRate` | `200ms` | duration | Sensor monitor interval, also part of the startup warm-up. Must be > 0 |
| `tempRollingWindowSize` | `10` | readings | `n` of the sensor moving average, each reading moves it by 1/n ([sensors.md](sensors.md#exponential-moving-average-with-a-window-size-parameter)). Must be >= 1 |
| `sensorStaleTimeout` | `max(10s, 10 x tempSensorPollingRate)` | duration, unit required | Age of the last successful reading after which a sensor is stale ([sensors.md](sensors.md#staleness-sensorstaletimeout-with-a-derived-default)). Must be longer than `tempSensorPollingRate` |
| `rpmPollingRate` | `1s` | duration | RPM monitor interval. Must be > 0 |
| `rpmRollingWindowSize` | `10` | readings | `n` of the RPM moving average ([fan-controller.md](fan-controller.md#rpm-monitoring-with-an-exponential-moving-average)). Must be >= 1 |
| `analysis.coarseStep` | `16` | distinct PWM values | Step of the max boundary scan of the fan analysis; the interior uses `max(2 x coarseStep, 8)` ([fan-analysis.md](fan-analysis.md#the-rpm-curve-measurement)). Values below 1 are used as 1 |
| `analysis.sampleCount` | `3` | samples | RPM samples per point of the fan analysis (median). Must be >= 1 |
| `analysis.sampleDelay` | `200ms` | duration | Time between two samples. Must be >= 0 |
| `analysis.settleTimeout` | `30s` | duration | Longest wait for a fan to settle at a point of the analysis. Must be >= 0 |
| `fanController.adjustmentTickRate` | `200ms` | duration | Curve evaluator cycle, i.e. fan update interval. Must be > 0 |
| `fanController.pwmSetDelay` | `5ms` | duration | Minimum wait after a PWM write in the `setPwmToGetPwmMap` sweep and the fan analysis (the measured readback delay is used if longer); `fans[].pwmSetDelay` overrides it per fan. Must be >= 0 |
| `fanController.sensorWaitTimeout` | `60s` | duration, unit required | Longest wait of a fan controller at its start for a valid curve result (e.g. a missing hwmon sensor) before it takes control of the fan; `0` disables the wait. Must be >= 0 |
| `controllerAdjustmentTickRate` | - | - | Removed in 1.0.0, validation rejects it and shows the `fanController.adjustmentTickRate` that replaces it |
| `statistics.enabled` / `host` / `port` | `false` / `127.0.0.1` / `9000` | - | Prometheus exporter |
| `api.enabled` / `host` / `port` | `false` / `127.0.0.1` / `9001` | - | REST API and event stream |
| `api.maxStreamClients` | `10` | clients | Clients of the event stream at the same time, more get `503` (see [Push API](#push-api-an-event-stream-encoded-once-per-cycle)). Must be >= 1 |
| `profiling.enabled` / `host` / `port` | `false` / `127.0.0.1` / `6060` | - | pprof, not reloadable |
| `fans`, `sensors`, `curves` | empty | lists | See below |

The keys of the list entries are described in the `Configuration` sections of the subsystem documents:

- `fans[]`: [fan-controller.md](fan-controller.md#configuration) (limits, control mode, failure handling, sanity
  checks, kick start, fan types), [control-algorithms.md](control-algorithms.md#configuration) (`controlAlgorithm`),
  [fan-analysis.md](fan-analysis.md#configuration) (`pwmMap`, `setPwmToGetPwmMap`, `maxPwmRule`, `quirks`).
- `sensors[]`: [sensors.md](sensors.md#configuration).
- `curves[]`: [curves.md](curves.md#configuration).

CLI flags: `-c/--config`, `--no-color`, `--no-style`, `-v/--verbose`.

Environment variables override config keys (`bindEnvironmentVariables` in `internal/configuration/config.go`). The
name is `FAN2GO_` plus the key path in upper case, with `_` between the levels: `FAN2GO_DBPATH` for `dbPath`,
`FAN2GO_API_PORT` for `api.port`. Every key with a single value can be set this way, also keys without a default
(`FAN2GO_SENSORSTALETIMEOUT`); the lists (`fans`, `sensors`, `curves`) can't. The value is decoded and validated like
a value from the config file. An environment value is always a string, so the decode hooks treat a string that is a
plain number like that number: `FAN2GO_TEMPSENSORPOLLINGRATE=500` is rejected for its missing unit, like
`tempSensorPollingRate: 500` in the file. Variables without the prefix are ignored: up to 0.16, viper's `AutomaticEnv` without a
prefix let any variable named like a top-level key (`DBPATH`, `API`, ...) override it, which an unrelated variable of
the same name could do by accident. `InitConfig` logs a warning for every set variable named like a top-level
single-value key without the prefix (`unprefixedEnvironmentVariables`), so an upgrade from 0.16 doesn't silently
fall back to the config file value: a `DBPATH` that is ignored means another database, and fan2go analyzes all fans
again, which stops them. Nested keys are not checked, 0.16 didn't read them either.

Only the environment of the process counts, so for the daemon only root can set them (in the unit, e.g. with a
drop-in). An environment value takes the same path as a value from the config file: the same decoding, the same
validation, and the same rules wherever the config is used, also where fan2go uses the config's values after a
config error. They can't add `cmd` fans or sensors: commands only come from the config file, whose permissions are
checked if it has any, and every executable is checked before it runs.

## Known limitations and open questions

- **The config file watcher doesn't follow every symlink chain.** It watches the directory of the config file and of
  its final target. A change of an intermediate symlink in a third directory is not seen; `SIGHUP` still works. On
  network or FUSE file systems inotify may not report changes at all.
- **A valid reload releases all fans briefly**, even if only an unrelated key changed, and resets runtime-learned
  state. Errors that only object creation detects (not validation) also cause a release and takeover by the old
  controllers.
- **A reload during an analysis waits for it.** Until every running analysis of the current config has finished,
  the old config stays active. Fans that are new in the reloaded config are analyzed after it was applied.
- **One process per database.** The daemon takes an advisory lock on `<dbPath>.lock` at start and holds it until it
  exits; `fan2go fan init`, `fan reset` and the writing forms `fan speed <value>` and `fan mode <value>` take it too
  (only while they run). Whoever comes second refuses to run, with an error that says to stop the other process
  first (see [fan-analysis.md](fan-analysis.md)): a value written by the CLI would be overwritten by the daemon on its
  next update. The lock is per database, not per fan: a second daemon with another `dbPath` isn't detected.
  Read-only commands (`fan speed` and `fan mode` without a value, `fan rpm`, `fan curve`) don't take it. The daemon
  creates the directory of `dbPath` (`Persistence.Init`). If it doesn't exist, no daemon has used the database, and
  `fan speed`/`fan mode` write without the lock. A user who can't write the lock file takes a shared lock instead.
- **Skipped NVIDIA devices are never retried** (#510). An NVIDIA device that appears after startup needs a reload or
  restart. Missing hwmon devices are watched (see "Wait for missing hwmon devices"). When the device of a missing
  fan appears, the reload releases all fans briefly, like any reload. If that reload fails, the fan gets no
  controller until a reload succeeds: an invalid config file leaves the current cycle running, and its watcher has
  returned. If the objects can't be created, the restarted cycle watches only the sensors.
- **No fan at all means exit.** If every fan was skipped, fan2go exits with code 1 instead of waiting for their
  devices; systemd restarts it.
- **A killed daemon can't hand the fans back.** After `SIGKILL` or an OOM kill, fans stay in manual mode at their
  last PWM until fan2go starts again; the next start hands them back to the state saved before the killed run took
  over, also if the start fails then (see "Hand back the fans of an earlier run"). Not if the database can't be used
  (e.g. it is locked by another process, or corrupt), or if the device of a fan can't be found (e.g. its driver loads
  late; the state is kept and used by the next start or reload that finds the fan). If the config file is missing or
  can't be parsed, the default `dbPath` is used: a database at another `dbPath` is not checked then. Without a working
  database, the next run takes the manual state as the original one.
- **`CurrentConfig` is global mutable state.** Passing the config into the components is not done yet (out of scope
  of #542).
- **The current directory comes first in the config search.** Without `-c`, a `fan2go.yaml` in the current
  directory wins over `/etc/fan2go/fan2go.yaml`, e.g. when a CLI command runs in a fan2go source checkout. The
  daemon unit passes `-c`, so it isn't affected. Changing the order would break setups that rely on it.
- **The event stream has no resume.** A reconnect (e.g. after a config reload) always starts with a full snapshot;
  `Last-Event-ID` is ignored. A config reload ends all streams and starts a new, empty history.
- **The history of the event stream has gaps.** The daemon only records while a stream client is connected, so the
  `history` event only covers the times some client was connected in the last 15 minutes of the current config.
- **Non-config errors are retried forever** by the systemd unit (every 10 s), e.g. when no configured fan is found.
