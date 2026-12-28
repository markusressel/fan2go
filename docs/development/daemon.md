# The daemon: lifecycle

This document describes how the fan2go daemon starts, runs, reloads its configuration and shuts down, how it hands
fans back after a crash, and how it reacts to failures: exit codes, signals, panics and the systemd unit. The daemon
is the default command of the CLI (`fan2go` without a subcommand, `cmd/root.go`). Its lifecycle lives in
`internal/daemon.go`, object creation in `internal/factory.go`, the sensor monitor in `internal/monitor.go`, the
missing hwmon watcher in `internal/hwmon_watcher.go` and the webservers in `internal/webservers.go`.

Two more documents cover the daemon as a whole:

- [Interfaces](interfaces.md): the Prometheus exporter, the REST API, the push API, desktop notifications and the
  glossary of reported values.
- [Contributor rules](conventions.md): concurrency, time injection, build variants and versioning.

The subsystems have their own documents: [sensors](sensors.md), [curves](curves.md),
[control algorithms](control-algorithms.md), the [fan controller](fan-controller.md), the
[fan analysis](fan-analysis.md), [`maxPwm`](max-pwm.md) and [persistence](persistence.md).

## Overview

### Terms

- **Hand back**: fan2go gives a fan back to the state it had before fan2go took it over (usually automatic control
  by the BIOS or driver), or to what `controlMode.onExit` says. A fan controller hands its fan back when it stops.
- **Control cycle**: one round of the curve evaluator. Every `fanController.adjustmentTickRate` it evaluates every
  curve once, then each fan controller updates its fan.
- **Curve evaluator** (evaluator): the single goroutine that evaluates all curves and stores one result per curve
  (see [curves](curves.md)).
- **Registry** (`registry.Registry`): the shared maps of the fans, sensors, curves and fan controllers of one config,
  read by the API and the statistics.
- **Generation**: the objects created from one config: registry, sensors, curves, fans, fan controllers, evaluator,
  webservers. A reload replaces the whole generation. The code calls it a "cycle" (`runOrchestratorCycle`); this
  document says generation, to keep it apart from the control cycle.
- **Orchestrator** (`runOrchestrator`): the actor that runs one generation at a time, and stops and replaces it on a
  reload.
- **Actor**: a top-level goroutine of the daemon's `oklog/run` group: the orchestrator, the signal handler, the config
  file watcher and the profiling webserver.

### Start here by symptom

- **fan2go exits with code 78 and systemd doesn't restart it**: a config error, a `dbPath` that isn't writable, or a
  database of a newer fan2go. See [Startup sequence](#startup-sequence) and
  [Exit codes](#exit-codes-78-for-config-errors-returned-errors-instead-of-osexit).
- **fan2go exits with code 1 and systemd restarts it every 10 s**: no fan was found, another fan2go process holds
  the database, or a panic. See [Startup sequence](#startup-sequence) and
  [Panic recovery](#panic-recovery-a-failing-part-must-not-take-down-the-other-fans).
- **The fans are released for a few seconds during a reload**: every valid reload hands all fans back and takes
  them over again. See [Reload rebuilds everything](#reload-rebuilds-everything).
- **A reload doesn't take effect**: it waits for a running fan analysis. See [Config reload](#config-reload).
- **A hand-back warning repeats on every start**: a saved state whose fan can't be found or handed back
  completely. See [Hand back the fans of an earlier run](#hand-back-the-fans-of-an-earlier-run).
- **A fan stayed in manual mode after fan2go was killed**: see
  [Hand back the fans of an earlier run](#hand-back-the-fans-of-an-earlier-run).
- **The fan analysis stopped a fan or a pump**: see [Fan analysis](fan-analysis.md).
- **A sensor went stale, or a fan went to its fail-safe speed or back to the BIOS**: see [Sensors](sensors.md) and
  [Sensor failures](../how-it-works.md#sensor-failures).

## How it works

### Startup sequence

1. **Read the config file** (`configuration.DetectAndReadConfigFile`). The path comes from `-c`, otherwise viper
   uses the first `fan2go.yaml` (or `fan2go` with another extension viper reads, e.g. `.yml`) in `./`, `$HOME/` and
   `/etc/fan2go/`, in this order (`ConfigSearchPaths`). The systemd unit passes `-c /etc/fan2go/fan2go.yaml`.
2. **Load and validate** (`configuration.LoadConfig`, `configuration.ValidateConfig`). Errors are logged once, sent as
   a desktop notification and returned as `loggedError` (`cmd/root.go`).
3. **Take the database** (`runDaemon`). Steps 3.2 to 3.4 can end the start:
    1. Check the process owner (`checkProcessOwner`). Running as non-root only logs a hint.
    2. Create the database directory (`Persistence.Init`).
    3. Take the process lock of the database (`persistence.AcquireProcessLock`, `<dbPath>.lock`, see
       [the process lock](persistence.md#one-process-per-database-the-process-lock)). The daemon doesn't run without
       the lock and the database: the lock keeps other fan2go processes away from the fans, and the database holds the
       original fan states needed for the hand back.
    4. Check the format version of the database (`persistence.CheckFormatVersion`, see
       [the database format version](persistence.md#database-format-version-refuse-a-newer-one)), before any fan or
       the database is touched. A check that fails for another reason only logs a warning.
    5. Warn if the database fails the trust check (`warnAboutUntrustedDatabase`, see
       [the trust check](#security-the-trust-check-of-the-database)).
    6. Subscribe to the signals (`subscribeSignals`). From here on, `SIGINT`/`SIGTERM` never kill the process with
       their default action.
    7. From here on, whenever the daemon returns (it fails, its startup panics, or it stops), it hands back all fans
       whose saved state is still there before it releases the lock (`handBackSavedFanStatesOnExit`). A panic in
       `runDaemon` itself is returned as an error.
4. **Create the objects** (`InitializeObjects`):
    - `hwmon.GetChips()` scans the hwmon chips once.
    - Sensors: hwmon sensors are resolved against the scanned chips. An hwmon sensor whose device isn't found is
      created anyway, without an input, with a warning and a notification ("Sensor Not Found"). It has no reading,
      so it is stale, and it is recorded in the registry (`Registry.AddMissingHwmonSensor`), see
      [Wait for missing hwmon devices](#wait-for-missing-hwmon-devices). Any other sensor that can't be created is
      skipped with a warning and a notification. Every created sensor gets a first reading to seed its moving
      average, a function sensor after the sensors it combines; if that fails, the sensor stays stale until the
      sensor monitor reads it.
    - Curves.
    - Fans: like sensors, a fan that can't be resolved or created is skipped with a warning and a notification. An
      hwmon fan whose device isn't found is recorded too (`Registry.AddMissingHwmonFan`).
    - NVIDIA devices are resolved the same way, through NVML (only in builds with NVML support).
5. **Create the fan controllers and the curve evaluator** (`initializeFanControllers`). The evaluator gets all
   curves. Each fan gets a `controller.DefaultFanController` that subscribes to the evaluator's control cycles. The
   fan controllers are added to the registry (for the REST API), and only then the Prometheus collectors of all new
   objects replace the previous ones (`statistics.ReplaceAll`).
6. **Hand back the fans of an earlier run** (`handBackSavedFanStates` with `adoptedByControllerOf`, see
   [below](#hand-back-the-fans-of-an-earlier-run)). Steps 4 to 6 are `startDaemon`.
7. **Start the actors** (`runDaemon`, an `oklog/run` group): the orchestrator, the signal handler, the config file
   watcher and, if enabled, the profiling webserver.
8. If no fan is left after step 4, the orchestrator returns an error ("no valid fan configurations, exiting").

How each failure ends the start:

| Step | Failure | Exit code | Before it exits |
|---|---|---|---|
| 1 | Config file missing, or a YAML syntax error | 78 | Hands back the fans of an earlier run, from the default `dbPath` |
| 2 | Config can't be decoded or validated | 78 | Hands back the fans of an earlier run (see below for the `dbPath`) |
| 3.2, 3.3 | Directory or lock file can't be created: permission denied or read-only file system (e.g. a `dbPath` outside the directories of the systemd unit) | 78, the message names the directory (`databaseAccessError`) | Nothing |
| 3.2, 3.3 | Other errors (e.g. a full disk) | 1 | Nothing |
| 3.3 | Another fan2go process holds the lock (`fan init`, `fan reset`, a writing `fan speed`/`fan mode`, a second daemon) | 1, the message names its PID | Nothing |
| 3.4 | The database was written by a newer fan2go | 78 | Nothing |
| 4 | A curve can't be created | 78 | Hands back all saved fans |
| 5 | The curve evaluator can't be created (e.g. a curve dependency cycle) | 78 | Hands back all saved fans |
| 5 | The Prometheus collectors can't be registered | 1 | Hands back all saved fans |
| 8 | No fan left after skipping missing hardware | 1 | Hands back all saved fans |
| any after 3.6 | A panic | 1 | Hands back all saved fans |

On a config error (steps 1 and 2), fan2go hands back the fans an earlier run didn't hand back
(`HandBackFansOfEarlierRun`), because systemd doesn't restart it. It uses the `dbPath` of the config file only if
viper could read the file and the file passes the permission check of a config with `cmd` fans
(`util.CheckFilePermissionsForExecution`: owned by root, not writable by group, unless the group is root, or others:
the error is a mistake, not a config another user changed). Otherwise it uses the default `dbPath`
(`/var/lib/fan2go/fan2go.db`): a config that others can change must not decide which database, and so which saved
commands, fan2go uses (`handBackDbPath` in `cmd/root.go`). Here it takes the process lock itself, and does nothing if
another process holds it or the database doesn't exist (it doesn't create one).

"No fan left" is not a config error: the fans may have been skipped because their hardware isn't available yet, so
systemd restarts fan2go.

### Fan controller startup

Each fan controller (`DefaultFanController.Run`) goes through these steps before it controls its fan:

1. Reset its runtime state (`resetRuntimeState`) and create the database directory (`Persistence.Init`).
2. Store the state of the fan before fan2go touches it (`storeInitialFanState`), or use the saved one.
3. Wait `startupSensorWarmup` (2 s) plus one `tempSensorPollingRate`, so the sensor monitors have fresh readings.
4. Wait up to `fanController.sensorWaitTimeout` for a valid result of its curve (`waitForCurve`, see "Wait for the
   curve before taking control" in [fan-controller.md](fan-controller.md)).
5. Run the fan analysis if needed, and load the saved curve and PWM mappings. This can still run the 0..255
   `setPwmToGetPwmMap` sweep if that map is missing (see [fan-analysis.md](fan-analysis.md)).
6. Take manual control and wait `startupUpdateDelay` (1 s) before its first speed update.

A database read error stops that fan's controller, not the daemon. Both delays are fields of the controller with
fixed defaults; they are injectable for tests (`NewFanController`), not configurable by users.

### Hand back the fans of an earlier run

A saved original state (see [Persist the original state](fan-controller-handback.md#persist-the-original-state-until-the-fan-is-handed-back)) means that an earlier run didn't hand the fan back
completely: it was killed (`SIGKILL`, OOM kill, the stop timeout of systemd), crashed, or its restore failed. The fan
may still be in manual mode at the last PWM value of that run. `handBackSavedFanStates` hands such fans back before
any fan controller runs, whether or not the fan is still configured.

"Handed back like on exit" below means `controller.HandBackSavedFanState`: `restoreControlMode` with the saved
`onExit`. `onExit.speed` and the full speed fallback go through the `pwmMap`, like on a stop before the `pwmMap` was
computed (`ResolveRestorePwmMap`, see [`onExit.speed` is a target value](fan-controller-handback.md#onexitspeed-is-a-target-value)): the
configured `pwmMap` saved with the state, else the saved maps of the fan id (loaded with the short database timeout of
5 s), else full speed (raw 255). A complete hand back deletes the saved state.

| Situation | What is written | Saved state |
|---|---|---|
| Daemon start: a created fan uses the state (same id, and its device is the one the state was saved for, `controller.SavedStateMismatch`) | Only the saved original state, see [below](#a-fan-that-its-controller-takes-over) | Kept, saved again with the current fan config |
| Daemon start: the fan is not configured anymore, renamed, its device in the config changed, or it couldn't be created | Handed back like on exit | Deleted if complete |
| Config error at start (step 1 or 2) | All fans with a saved state are handed back like on exit | Deleted if complete |
| `runDaemon` returns after step 3 (stop, failure, panic) | All fans whose state is still there: those whose restore was incomplete, whose controller never ran (e.g. stopped right after the start), or that a controller moved out of the way | Deleted if complete |
| The device isn't found (e.g. its driver isn't loaded yet), and the fan is configured, or the config is unknown (step 1 or 2) | Nothing | Kept: the next start tries again, and a controller of the fan uses it. The warning repeats on every start |
| The fan is neither configured nor found | Nothing; the state is logged with the saved control mode and PWM value, so the user can check that fan | Deleted |
| Saved by an older version, without the fan config; a configured fan has the id | Nothing: left to that controller | Kept: the controller saves it again with the fan config |
| Saved by an older version, without the fan config; no configured fan has the id | Nothing; logged | Deleted |
| The saved fan config can't be read (e.g. saved by a newer version) | Nothing; logged | Kept: the fan may still be in the state the earlier run left behind. If no controller uses it, the warning repeats on every start |
| The hand back is incomplete (e.g. the command of a removed `cmd` fan fails, or the file of a removed `file` fan is gone: `cmd` and `file` fans are always "found") | Tried | Kept; the warning repeats on every start |
| A `cmd` or `file` fan from an untrusted database | Nothing; skipped with a warning (see [below](#security-the-trust-check-of-the-database)) | Kept: a controller of the fan still uses it (it uses the fan of the config, not the saved config) |
| `fan2go fan --id <id> reset` | Handed back once more like here (`internal.ResetSavedFanState`), except `cmd` and `file` fans from an untrusted database | Deleted, also if that didn't work (the user asked to clear it) |
| Config reload | Nothing: this doesn't run on reload | The stopped controllers delete the entries of their fans when they hand them back, and keep them for the new controllers if the restore was incomplete |

The configured fans are those of the config the daemon was started with and of the current config. The warnings
point to `fan2go fan --id <id> reset`, which also takes the id of a fan that is not configured anymore. A state whose
saved fan config can't be read can also be cleared by starting the version of fan2go that saved it once (it hands the
fan back), or by configuring a fan with the id of the state for that device and starting fan2go once (its controller
uses the state, and deletes it when it hands the fan back on exit). Errors and panics (e.g. bbolt panics on a corrupt
database page) are logged; they don't change the exit code.

#### A fan that its controller takes over

When the daemon starts normally (step 6), a fan whose controller uses the saved state is not handed back like on
exit. It is only set to its saved original state (`controller.WriteSavedOriginalFanState`: a plain restore of the saved
control mode and PWM value), and the saved state is kept, saved again with the current fan config (so a later hand
back uses the current `onExit`):

- An unknown original PWM value is written as full speed, or with `onExit.speed` as that speed (through the `pwmMap`,
  like on exit before the `pwmMap` was computed).
- With `onExit: none`, a fan whose original PWM value is unknown and that the restore wouldn't hand back to automatic
  control is not touched (like on exit) instead of being set to full speed. A known original state is still written,
  since the killed run may have left the fan at a low PWM value (e.g. 0 during an analysis, which can take minutes
  with `runFanInitializationInParallel: false`).
- A fan whose original state is manual control at a known PWM value (or at the `onExit.speed` that replaces an
  unknown one) is not touched if it is in manual control at that PWM value or above already (e.g. the killed run left
  it fast under load): it is never lowered while it waits for its controller.
- An automatic or other original control mode is always written, and so is the original state if the current state
  can't be read.

So the fan doesn't stay at the last PWM value of the earlier run (which may be low or 0) during the sensor warmup and
the analysis, and its controller still uses the true original state: it restores the fan to it when it stops (see
[Taking and handing back control](fan-controller-handback.md)), also with an `onExit` other than `restore`.

#### How the fan is found

The fan is found with the part of the fan config that was saved with the state (`FanOriginalState.Fan`: the device,
`controlMode.onExit`, the configured `pwmMap` and `quirks.enabled`), not with the current config. An hwmon fan is
resolved again from platform and channels, but only among the hwmon devices with the saved identity: the
`name` and `device/modalias` of the hwmon device and the resolved path of its `device` link (`hwmon.DevicePath`). So a
platform regex that matches several chips doesn't resolve to another chip that appeared meanwhile. After the
resolution, the identity is checked again; a device that doesn't match is not touched. There is one hwmon scan, only
if needed.

#### Security: the trust check of the database

The saved config of a `cmd` fan decides which commands run, the one of a `file` fan which file is written (as root).
Otherwise a user who can write the database or its directory could make fan2go run any command, or overwrite any
file, as root. So these saved configs are only used if the database passes its permission check
(`persistence.CheckDatabaseTrust`):

- The database file is a regular file, not a symlink.
- It and its directory are owned by root or the user fan2go runs as.
- Neither is writable by group (unless the group is root) or others.

The default database (created by the daemon as root with mode `0600` in `/var/lib/fan2go`) passes, and so does a
database of a daemon that runs as a normal user in a directory of that user.

The loaders of the saved states (`LoadFanOriginalState(s)`) check the file they read (`fstat` of the opened file, so it
can't be swapped between the check and the read) and mark each state (`FanOriginalState.Trusted`).
`createFanFromSavedConfig`, which every hand back from a saved state uses to create the fan (also `fan reset`), only
creates `hwmon` and `nvidia` fans from an untrusted state. The daemon itself never drops a state because the database
is untrusted.

`hwmon` and `nvidia` fans are handed back from an untrusted database too: they are only resolved among the devices of
the machine, so the database can't make fan2go touch anything but a fan. It can still decide how such a fan is handed
back (e.g. manual control at PWM 0), and the measured `pwmMap` and RPM data that the controllers use. So the daemon
logs a warning at startup if the database fails the check (`warnAboutUntrustedDatabase`).

In a directory that fails the check, the database is opened without following a symlink, and the lock file always is
(see [The file](persistence.md#the-file) and [the process lock](persistence.md#one-process-per-database-the-process-lock)).

### Goroutines at runtime

```
runDaemon (run.Group)
├── orchestrator ── per generation:
│     ├── sensor monitor (1 per sensor)      reads the sensor every tempSensorPollingRate
│     ├── curve evaluator (1)                evaluates all curves every fanController.adjustmentTickRate,
│     │                                      then notifies the subscribed fan controllers
│     ├── fan controller (1 per fan)
│     │     ├── RPM monitor                  every rpmPollingRate (fans with an RPM sensor)
│     │     └── update loop                  one update per control cycle, the only writer to the fan
│     ├── REST API / statistics servers     if enabled
│     ├── push API hub (1)                   with the REST API, see interfaces.md
│     └── missing hwmon watcher             only if an hwmon sensor or fan wasn't found
├── signal handler                           SIGINT/SIGTERM: shut down, SIGHUP: reload
├── config file watcher                      content change: reload (watches the config directory)
└── profiling webserver                      if enabled (pprof)
```

Data flows one way: sensor monitors write readings and moving averages into the sensors, the evaluator reads them and
stores one result per curve, and each fan controller reads its curve's result after every control cycle. The API and
the statistics read the same stored values. Shared objects live in the registry (concurrent maps of fans, sensors,
curves and, for the REST API, the fan controllers).

### Config reload

`SIGHUP` or a change of the config file content triggers a reload (`runOrchestrator`, `waitForReload`):

1. While the current generation keeps running, `loadNewConfiguration` re-reads, parses and validates the file. If
   that fails, the error is logged and notified ("Reload failed: ... Keeping current configuration."), and nothing
   else happens: no fan is touched. viper replaces its in-memory config only after a successful parse, and
   `configuration.CurrentConfig` is not changed.
2. If a fan controller is analyzing its fan (`FanController.IsInitializing`: the fan analysis or the
   `setPwmToGetPwmMap` sweep runs because there is no usable saved data), the reload is deferred ("Config reload
   deferred until the analysis of fan(s) ... has finished.") and checked again every second. Another reload request
   meanwhile reads the file again: a valid file replaces the deferred config, an invalid one drops it. A shutdown is
   never deferred, and wins over a reload request that arrives at the same time. A shutdown while step 4 runs
   doesn't start the new generation.
3. The current generation is cancelled. The orchestrator waits until all fan controllers, sensor monitors and
   webservers have stopped, then stops the curve evaluator. Every fan controller hands its fan back on the way out
   (`onExit`). The push API's hub stops with the generation, which ends all event streams (see
   [Push API](interfaces.md#push-api-an-event-stream-encoded-once-per-cycle)).
4. `applyConfiguration` makes the validated config the current one and creates new objects from scratch (hwmon
   scan, registry, curves, fans, controllers, evaluator, collectors).
5. On success, the new generation starts. A warning is logged for each key that only applies on startup (`dbPath`,
   `profiling.*`), if this reload changed it and it differs from the value fan2go was started with. If the objects
   can't be created, the error is logged and notified, the old config stays current, and the previous objects are
   started again. `Run` resets the runtime state at its start (`resetRuntimeState`), so a restarted fan controller
   controls the fan like a new one. It keeps the fan state from before fan2go took over the fan, whether the fan
   still has to be handed back, what it knows about the saved original state in the database (see
   [Taking and handing back control](fan-controller-handback.md)), its cumulative statistics counters, what the kick start learned (a fan a
   kick can't start isn't kicked again, and `kick.targetTooLowLogged`), and the log-once flags of a missing
   `setPwmToGetPwmMap` (`missingSetPwmToGetPwmMapLogged`, `missingSetPwmToGetPwmMapEntryLogged`). If its last restore was incomplete, that counts as
   a write: `Run` then restores the fan also on early errors.

Fan controllers don't survive a reload. Every fan is handed back and taken over again by a new controller after the
startup delays.

The config file watcher (`runFileWatcher`) watches the directory of the config file, not the file itself, so it also
sees atomic saves (a temporary file renamed over the config, as vim, most GUI editors, `sed -i` and Ansible do).
Events of other files in the directory are ignored. If the config file is a symlink, the directory of its target is
watched too (re-resolved after each change), and any change in the directory of the symlink is considered. After the
last change, the watcher waits 500 ms (`configWatchDebounce`), then hashes the file and requests a reload only if
the content changed. An inotify queue overflow also makes it check the file.

If the watcher can't be set up (e.g. the inotify limits are reached), stops, or the config directory itself is
removed or renamed (inotify drops the watch then), it warns and notifies once ("Automatic config reload is
disabled"), and the daemon keeps running; `SIGHUP` still reloads. The watcher is not set up again until fan2go
restarts.

### Wait for missing hwmon devices

Some drivers register their hwmon device only seconds after fan2go started during boot (e.g. amdgpu, while the GPU
initializes). Each generation runs `watchMissingHwmonDevices` (`internal/hwmon_watcher.go`) if its registry recorded
an hwmon sensor or fan whose device wasn't found:

1. It logs "Waiting for the hwmon device of sensor gpu to appear ..." and rescans the hwmon chips
   (`getHwmonChips`) after 2 s (`missingHwmonFirstCheckDelay`). The interval doubles after each scan that found none
   of the missing devices, up to 1 min (`missingHwmonMaxCheckInterval`).
2. A scan resolves copies of the recorded configs, like `InitializeObjects` does.
    - A sensor whose device appeared is resolved in place (`HwmonSensor.Resolve`: input, label, index, channel, min,
      max), and logged ("Sensor gpu: its hwmon device appeared, reading ... from now on"). Its sensor monitor reads
      it on its next poll, so the curves that use it can be evaluated again. No reload, no fan is touched.
    - A fan whose device appeared needs a fan controller, which only a new generation creates. The watcher logs "The
      hwmon device of fan ... appeared, reloading the configuration to control it", requests a reload on the reload
      channel (like `SIGHUP`; nothing if a reload is already requested) and returns. The reload re-reads the config
      file and creates all objects again (see [Config reload](#config-reload)); devices that are still missing are
      watched by the new generation.
3. It returns when nothing is missing anymore.

Only sensors and fans whose hwmon device wasn't matched are watched. A fan whose device is found but that can't be
created (e.g. an unreadable file) isn't recorded, so it doesn't trigger a reload on every scan. A device that already
appeared between the startup scan and the first rescan is found by the first rescan.

If the objects of a reload can't be created, the previous objects start again, with the old registry that still
lists the missing fans. The watcher of that generation only watches the sensors and logs that it doesn't wait for the
fans. Otherwise it would find the device again after 2 s and request the same reload, which would fail the same way
and release all fans every time. Such a failure doesn't depend on the hwmon devices (a fan that can't be created is
skipped), so a retry fails the same way. The next reload that succeeds (after a change of the config file or a
`SIGHUP`) creates the fan controller, and its generation watches the fans again.

The fan controllers of fans whose curve uses a missing sensor don't apply `onSensorFailure` right away at startup:
they wait up to `fanController.sensorWaitTimeout` (60 s) for their curve without touching the fan (state
`waitingForSensors`, see "Wait for the curve before taking control" in [fan-controller.md](fan-controller.md)).

### Shutdown

1. `SIGINT` or `SIGTERM` makes the signal handler return, which cancels the shared context.
2. Every fan controller stops its update loop and RPM monitor and hands its fan back (`restoreControlModeOnce`, see
   [fan-controller.md](fan-controller.md)).
3. The orchestrator waits for all of them, and the profiling webserver shuts down.
4. After `g.Run()` returns, `runDaemon` hands back the fans whose saved state is still there
   (`handBackSavedFanStatesOnExit`, e.g. after an incomplete restore).
5. `runDaemon` releases the process lock and returns.
6. `main` shuts NVML down (`nvidia_base.CleanupAtExit`) and exits with code 0.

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
from systemd; #550 changed it to code 1, and a dedicated code (78) then stopped the systemd restart loop (see
[Exit codes](#exit-codes-78-for-config-errors-returned-errors-instead-of-osexit)). Missing hardware is different: a
single wrong `platform` or a removed fan made the whole daemon refuse to start, leaving every fan uncontrolled (#70,
#415).

**Who benefits:** Users editing their config get the error at load time, from the CLI or in `systemctl status`, not
after the fans spun up. Users with changing hardware (removed fan, unplugged disk) keep control of the remaining fans.

**Alternatives considered:** Ignoring invalid values with defaults was not done: a wrong default for a fan control
setting is a safety problem. Failing on missing hardware was the old behaviour and was rejected (#70).

**Trade-offs:**

- Until a missing sensor has a reading, a curve that uses it can't be evaluated, so its fans wait up to
  `fanController.sensorWaitTimeout` and then apply their `onSensorFailure` action (by default, the fans are handed
  back to the BIOS). hwmon sensors that appear late during boot are resolved in place; hwmon fans that appear late
  are picked up by a reload, which releases all fans briefly (see
  [Wait for missing hwmon devices](#wait-for-missing-hwmon-devices)). NVIDIA devices that appear late (#510) stay
  skipped until the next restart.
- Unknown config keys only produce a warning (`WarnUnknownKeys`), so typos in optional keys load silently with
  defaults apart from that warning. Top-level keys starting with `x-` or `.` get no warning: they hold YAML anchors.
  Viper splits keys on `.`, so a `.templates` section shows up as an unused top-level key with an empty name.
- The hwmon keys that fan2go fills in when it resolves a fan or sensor (`hwMon.sysfsPath`, `rpmInputPath`,
  `pwmPath`, `pwmEnablePath`, `hwmonName`, `modalias` of fans, `hwMon.tempInput` of sensors) are fields of the
  config structs, so the REST API shows them, but they are not config keys: a config file that sets one fails
  validation with an error that names it (`runtimeOnlyKeysError`). Up to 0.16 they were decoded and then
  overwritten when the fan or sensor was resolved, so a value had no effect, and `fan2go config validate` accepted e.g. `pwmPath: /etc/shadow`. A non-empty field of a loaded config
  can only come from the file: fan2go never validates a resolved config, and the saved state in the database has its
  own types (`internal/persistence`).

### Removed config forms are config errors (1.0.0)

**Decision:** The deprecated config forms are removed in 1.0.0. A config that still uses one fails validation (exit
code 78) with an error that names the exact replacement:

| Removed | Replacement |
|---|---|
| `controllerAdjustmentTickRate` | `fanController.adjustmentTickRate`, with the same value |
| fan `controlLoop` | `controlAlgorithm.pid` with the same gains (see [control-algorithms.md](control-algorithms.md)) |
| fan `pwmMap` as a bare map (e.g. `pwmMap: {0: 0, 255: 255}`) | the same points under `pwmMap.values` (step interpolation, as before) |
| sensor `hwMon.index` | `hwMon.channel`, from the `Channel` column of `fan2go detect` (the index counted its rows; validation doesn't read the hardware, so it can't name the channel) |
| fan `hwMon.index` | `hwMon.rpmChannel`, or for a fan without an RPM sensor `hwMon.pwmChannel`, from `fan2go detect`. The index counted the fans and PWM outputs of the chip, so an `ignore` statement in `/etc/sensors3.conf`, a missing libsensors, or one before 3.6.1 (which doesn't list PWM outputs) could change it. `pwmChannel` alone is new: before, only `index` could select a PWM output without an RPM sensor |
| `controlAlgorithm.direct.maxPwmChangePerCycle` | `rampUp` and `rampDown` with the same limit per second at the configured `fanController.adjustmentTickRate` (see [control-algorithms.md](control-algorithms.md)) |

The removed keys are still decoded (`Configuration.RemovedControllerAdjustmentTickRate`,
`FanConfig.RemovedControlLoop`, `DirectControlAlgorithmConfig.RemovedMaxPwmChangePerCycle`), only to be rejected;
the bare `pwmMap` is rejected by its decode hook (`removedBarePwmMapError`). A removed key whose field is shown by the
REST API keeps its JSON name there, so the REST output doesn't change; its value is always the zero value.

**Why:** every key that ships in 1.0.0 has to keep working until 2.0.0. Unknown keys only cause a warning, so
dropping a key silently would change the behaviour of an existing config, e.g. a different cycle rate. A hard error
with the replacement makes the change visible at the first start and tells the user what to write.

**Trade-offs:** a daemon with a config that still uses a removed form doesn't start until the config is changed.
Until then, it hands back the fans of an earlier run (see [Startup sequence](#startup-sequence)) and doesn't control
any fan, and systemd doesn't restart it.

### Durations need a unit

**Decision:** Every duration key needs a Go duration string, or `0`. Any other plain number is rejected at load (see
[Durations](../configuration/index.md#durations)). Keys added in 1.0 (`sensorStaleTimeout`,
`fanController.sensorWaitTimeout`, `cmd.timeout` of sensors and fans, `kickStart.duration`,
`controlAlgorithm.direct.timeConstant`) are a `UnitDuration` ("use a unit, e.g. 10s or 500ms"). Keys that exist in
0.16 read a plain number as milliseconds (`time.Duration`) or seconds (`fanResponseDelay`, `SecondsOrDuration`) up to
0.16; their error names the replacement in that unit ("write 200ms (before fan2go 1.0.0, a plain number meant
milliseconds)"). The removed `controllerAdjustmentTickRate` still reads plain milliseconds
(`RemovedMillisecondsDuration`), so its migration error shows the replacement.

**Why:** Before, the new keys read a plain number either as milliseconds (`sensorStaleTimeout`, `cmd.timeout`) or as
seconds (`kickStart.duration`, `timeConstant`). `sensorStaleTimeout: 10` loaded as 10 ms without a warning, so with
the default polling rate every sensor was always stale. The older keys read plain numbers in two different units.
Requiring a unit everywhere removes the guessing, and 1.0.0 is the release where breaking config changes are
expected anyway.

### Exit codes: 78 for config errors, returned errors instead of `os.Exit`

**Decision:** fan2go exits with one of four codes, defined in `cmd/exitcodes.go` and listed in
[Exit codes](../reference/cli.md#exit-codes): 0 (stopped normally, or the command succeeded), 1 (any other error), 69
(not supported, `EX_UNAVAILABLE`) and 78 (config error, `EX_CONFIG` from `sysexits.h`). The
[startup table](#startup-sequence) has the code of each failure of the daemon.

Errors caused by the config are marked as `configuration.ConfigError`: `InitConfig`, `ReadInConfig`, `LoadConfig`,
`ValidateConfig`, and the curve and curve evaluator creation in `runDaemon` (sensors and fans that can't be created
are skipped there). Two database errors are config errors too, because a restart can't fix them:

- A database directory or lock file that can't be created because of permissions or a read-only file system
  (`databaseAccessError`): the `dbPath`, the permissions or the unit have to be changed.
- A database with a newer format version, in the daemon (see
  [the database format version](persistence.md#database-format-version-refuse-a-newer-one)).

Other database errors (e.g. a full disk), a newer database in the other commands (e.g. `fan init`), and an error
registering the Prometheus collectors exit with 1. The other commands create single objects for display (e.g.
`fan2go fan curve`); an error there exits with 1. A failing config file watcher only warns. Every command returns its
errors to cobra (`RunE`); `cmd.Execute` prints errors that weren't logged yet and maps them to the exit code
(`exitCode`); `main` shuts NVML down and calls `os.Exit`. No other code calls `os.Exit` or a panicking log function.
The codes are the same for all commands, e.g. `fan2go config validate` exits with 78 for an invalid config.

The commands that print a single value print it for humans, with its unit and a newline: `fan speed` without a value
`128 (50 %)`, `fan rpm` `1200 RPM`, `sensor` `46.0 °C`. A value the device doesn't provide is an error wrapping
`global.ErrNotSupported`: `Execute` prints it to stderr and exits with 69. Only the CLI commands use 69, never the
daemon. Up to 0.16.0, these cases printed `N/A` to stdout with exit code 0, the values had no unit (except
`RPM: <value>`) and no trailing newline.

**Why:** Object creation errors went through pterm's `Fatal` printer, which panics: exit code 2 with a Go stack trace
for a config mistake. `os.Exit` in `RunDaemon` skipped the NVML shutdown deferred in `main`. With one code for all
errors, systemd restarted fan2go every 10 s forever on an invalid config, with a desktop notification each time; a
dedicated code lets the unit stop that (`RestartPreventExitStatus=78`).

**Why (single values):** The CLI is written for humans, so its output can change in any release and isn't part of the
public interface; a bare number without a unit served neither humans nor scripts well. Scripts get a stable,
structured format as an explicit option later ([#417](https://github.com/markusressel/fan2go/issues/417)), which is an
additive change. What scripts can rely on today are the exit codes: 69 means "the device doesn't provide this value"
(permanent), 1 a failed read (may work next time). `N/A` on stdout with exit code 0 looked like a value.

**Who benefits:** Users running fan2go as a service: an invalid config shows up once as a failed unit instead of a
notification every 10 s. Scripts and packagers can tell config errors from other failures.

**Alternatives considered:** A start limit (`StartLimitBurst`) would also stop the loop on config errors, but also
after real crashes, and only after several notifications. Code 78 for "no fan found" was rejected: the hardware may
appear later (#510), so a restart can help.

**Trade-offs:** After fixing the config, the user has to restart the unit; it isn't retried and the file watcher isn't
running. Exit code 1 for config errors (#550) was never released, so 78 is the first change since 0.16.0 (exit code
0 for config errors of the daemon, 1 for the other commands).

### The actor model: one orchestrator, independent workers

**Decision:** Each subsystem runs in its own goroutine and is stopped through a `context.Context`. The top level is an
`oklog/run` group: when one actor returns, all are interrupted. The orchestrator owns one generation at a time and
stops it as a whole. The curve evaluator has its own context, which is cancelled only after the fan controllers have
stopped.

**Why:** Reload and shutdown need a single, ordered stop path. Fan controllers are driven by control cycles; stopping
the evaluator last means controllers never wait on a stopped evaluator while they shut down (they don't need it for
the restore either). The structure came with the SIGHUP reload (#497) and the file watcher (#498).

**Who benefits:** Maintainers: every worker has the same lifecycle (start with ctx, stop on cancel, wait on a
`WaitGroup`). Users: a reload and a shutdown hand the fans back in the same way.

**Trade-offs:** Any top-level actor that returns stops the whole daemon. Optional actors must therefore not return on
their own errors: the file watcher warns and then waits for the shutdown instead.

### Reload rebuilds everything

**Decision:** A reload reads, parses and validates the new config while the old objects keep running. A config that
fails this keeps the old objects running untouched. A valid config stops all fan controllers (which hand their fans
back), then every object is created again. If the objects can't be created, the old objects are restarted with a
reset runtime state, and `configuration.CurrentConfig` keeps the old value.

**Why:** Rebuilding avoids reconciling old and new state (fan IDs, curve graphs, PID state, collectors); an earlier
version kept the controllers and swapped their curves (#497). Before #540, an invalid config was applied on `SIGHUP` and could crash the daemon. Validating before the old
generation stops means
that a typo in a saved config doesn't hand every fan back to the BIOS for a few seconds. The objects are still created
after the old generation stopped: object creation swaps the global `configuration.CurrentConfig`, which the running
workers read without a lock.

**Who benefits:** Users who tune curves or PID values (#424) and see the effect without `systemctl restart`.

**Trade-offs:**

- During a reload each fan is briefly back in its original mode (usually automatic) for the startup delays, about 3 s
  plus `tempSensorPollingRate`, and longer if a new fan needs its analysis.
- A reload doesn't cancel a running fan analysis (it would start over, since the RPM curve is saved only after a
  complete run): it is deferred until no fan is analyzed anymore, which can take a few minutes on the first start.
- Every reload resets settings that the controller learned at runtime (e.g. the `minPwm` offset of a stalling fan),
  also when the old controllers are restarted after a failed object creation.
- The profiling webserver and the persistence are created once in `runDaemon`, so `profiling` and `dbPath` changes
  need a restart; a reload logs a warning for them.

**Alternatives considered:** Keeping the controllers of unchanged fans running (a diff-based reload) would avoid the
hand back and the deferral, but needs per-object reconciliation. Letting a second `SIGHUP` force a deferred reload was
not done: the analysis ends on its own, and the extra path adds little.

### Signals: restore before exit, ignore repeated signals

**Decision:** `runDaemon` subscribes to `SIGINT`, `SIGTERM` and `SIGHUP` (`subscribeSignals`) right after it took the
process lock, before the startup touches a fan, so a signal that arrives during the startup or while the fan
controllers start is queued for the signal handler. The subscription is never stopped and the channel never closed.
After the first `SIGINT`/`SIGTERM`, further signals are logged ("waiting for the fan settings to be restored (send
SIGKILL to force exit)") and ignored until the process exits. A `SIGHUP` while a reload is pending is dropped (the
reload channel has a buffer of one).

**Why:** Closing the channel made a second signal panic with `send on closed channel`, and `signal.Stop` would let the
default action of a second `SIGTERM` kill the process. Both skipped the restore and left fans in manual mode at the
last PWM value (#548).

**Who benefits:** Users who press Ctrl-C twice, and systemd setups where a stop and a reload overlap.

**Trade-offs:** Only `SIGKILL` forces an immediate exit. A shutdown that hangs (e.g. a stuck `cmd` fan script) waits
for the command timeouts; with systemd, `TimeoutStopSec` ends it eventually. After `SIGKILL` or an OOM kill, the
fans are only handed back by the next start (see
[Hand back the fans of an earlier run](#hand-back-the-fans-of-an-earlier-run)).

### Panic recovery: a failing part must not take down the other fans

**Decision:** Panics are recovered where they can happen during normal operation:

- Fan controller (`Run`, RPM monitor, update loop): the panic is logged with a stack trace and returned as an error.
  The fan is restored if fan2go may have written to it. The other fans keep running.
- Sensor monitor: a panic while reading a sensor counts as a failed reading; the monitor keeps running.
- Curve evaluator: a panic in one curve is stored as that curve's error, so its fans apply `onSensorFailure`. A panic
  of the evaluator itself restarts it after 1 s (`startCurveEvaluator`).
- REST API: echo's `Recover` middleware. Statistics: `net/http` recovers handler panics.
- Push API hub and missing hwmon watcher: they are optional, so a panic is logged and stops only that goroutine. The
  streams end; a missing device is found on the next reload.
- Orchestrator (`runOrchestrator`, including `waitForReload` and `applyConfiguration`): the panic is logged and
  returned as an error once the fan controllers of the current generation have stopped and handed back their fans
  (the deferred cleanup of `runOrchestratorCycle` runs on the way out). fan2go then exits with code 1, and systemd
  restarts it. The other actors of `runDaemon` (signal handler, config file watcher, profiling webserver) are wrapped
  the same way (`recoverActorPanic`): their panic stops the run group, which stops the orchestrator.

**Why:** A panic in any goroutine used to end the process without restoring the fans (#548).

**Who benefits:** Everyone with more than one fan, and users of `cmd` fans and sensors, whose scripts are outside
fan2go's control.

**Trade-offs:** A fan whose controller stopped after a panic or error stays handed back (uncontrolled by fan2go) until
the next reload or restart. The user gets a "Fan Controller: <id>" notification. A panic of the orchestrator or of
another actor ends the daemon (after the fans are handed back) instead of keeping it running without them. Panics in
other goroutines (e.g. a sensor monitor outside of a sensor read, a webserver outside of a handler) still end the
process; the next start hands back the fans (see
[Hand back the fans of an earlier run](#hand-back-the-fans-of-an-earlier-run)).

### systemd: hardened unit, restart on any exit

**Decision:** `fan2go.service` starts after the units that load the hwmon modules (`lm-sensors.service` on
Debian/Ubuntu, `lm_sensors.service` on Arch, Fedora and openSUSE, `systemd-modules-load.service`), runs as root with
`Restart=always`, `RestartSec=10` and `RestartPreventExitStatus=78` (no restart after a config error), passes the
config with `-c` and `--no-style`, and restricts the process:

- `ProtectSystem=strict` with write access to `/sys/class/hwmon`, `/sys/class/thermal`, `/sys/devices` and the state
  directory `/var/lib/fan2go`.
- Device access for hwmon, thermal, i2c, misc and NVIDIA devices, and read-only access to SCSI and extended block
  devices (`block-sd`, `block-blkext`, for SMART reads of `disk` sensors).
- Network limited to localhost, a system call filter, `MemoryMax=256M`, `TasksMax=512`.

**Why:** fan2go needs root for sysfs writes, but nothing else of root's power. `Restart=always` brings fan control
back after a crash. A config error can't be fixed by a restart, so it ends the restarts; `systemctl status` shows the
failed unit and the error.

**Who benefits:** Packagers and users running fan2go headless.

**Trade-offs:**

- After a config error, the user has to restart the unit once the config is fixed. Other errors (e.g. no fan found)
  are still retried every 10 s forever.
- The unit's `IPAddressAllow=localhost` blocks remote Prometheus scrapes and API clients even when `statistics.host`
  or `api.host` is `0.0.0.0`; users need a drop-in override with `IPAddressAllow=`.
- A `dbPath` outside the unit's directories (`/var/lib/fan2go`, `/etc/fan2go`, `/var/log/fan2go`, `/run/fan2go`) is
  read-only under `ProtectSystem=strict` and needs `ReadWritePaths=` (and the directory must exist); without it,
  fan2go doesn't start (exit code 78). Both are documented in [Running fan2go](../guides/service.md#systemd).
- NVIDIA access needed manual overrides in the past (#472, #510). The unit allows the NVIDIA device groups
  (`char-nvidia`, `char-nvidiactl`, `char-nvidia-frontend`, `char-nvidia-uvm`, `char-nvidia-caps`), which cover every
  GPU and device nodes created after the start, plus the device paths of the first four GPUs. systemd resolves both
  when the unit starts: if the NVIDIA driver is loaded only after that, fan2go can't open the GPU until it is
  restarted. The unit is ordered after `nvidia-persistenced.service`, which loads the driver; this only helps if that
  unit is enabled.
- `TasksMax=` counts fan2go's threads and the processes of `cmd` fans and sensors. The Go runtime aborts the process
  when it can't create a thread, so the limit (512) is far above what fan2go needs: about one thread per CPU core
  under load, plus one thread and one process per running command. A limit of 50 can be reached on machines with
  many cores.

## Configuration

[Global options](../configuration/index.md#global-options) shows every global key with its default. This table adds
the limits that validation checks (defaults from `setDefaultValues` in `internal/configuration/config.go`). A duration
needs a unit, see [Durations](../configuration/index.md#durations).

| Key | Default | Unit | Limits and notes |
|---|---|---|---|
| `dbPath` | `/var/lib/fan2go/fan2go.db` | path | Not reloadable; a new database makes fan2go analyze all fans again ([persistence](persistence.md)) |
| `runFanInitializationInParallel` | `true` | - | `false` analyzes one fan at a time (the example `fan2go.yaml` sets `false`; [fan-analysis.md](fan-analysis.md#optional-serialized-initialization-runfaninitializationinparallel)) |
| `maxRpmDiffForSettledFan` | `20` | RPM | >= 0. Lower bound of the allowed drift while the fan analysis waits for a fan to settle, and of the flat RPM curve check |
| `fanResponseDelay` | `2s` | duration | >= 0. Only used by the fan analysis (readback retries, small steps) |
| `tempSensorPollingRate` | `200ms` | duration | > 0. Sensor monitor interval, also part of the startup warm-up |
| `tempRollingWindowSize` | `10` | readings | >= 1 ([sensors.md](sensors.md#exponential-moving-average-with-a-window-size-parameter)) |
| `sensorStaleTimeout` | `max(10s, 10 x tempSensorPollingRate)` | duration | > `tempSensorPollingRate` ([sensors.md](sensors.md#staleness-sensorstaletimeout-with-a-derived-default)) |
| `rpmPollingRate` | `1s` | duration | > 0 |
| `rpmRollingWindowSize` | `10` | readings | >= 1 ([Stall detection and kick start](fan-controller-stalls.md#rpm-monitoring-with-an-exponential-moving-average)) |
| `analysis.coarseStep` | `16` | distinct PWM values | Values below 1 are used as 1. Step of the max boundary scan; the interior uses `max(2 x coarseStep, 8)` ([fan-analysis.md](fan-analysis.md#the-rpm-curve-measurement)) |
| `analysis.sampleCount` | `3` | samples | >= 1. RPM samples per point of the fan analysis (median) |
| `analysis.sampleDelay` | `200ms` | duration | >= 0. Time between two samples |
| `analysis.settleTimeout` | `30s` | duration | >= 0. Longest wait for a fan to settle at a point of the analysis |
| `fanController.adjustmentTickRate` | `200ms` | duration | > 0. The length of a control cycle |
| `fanController.pwmSetDelay` | `5ms` | duration | >= 0; `fans[].pwmSetDelay` overrides it per fan. In the sweep and `measureAtPwm`: the wait before the first readback. In the control loop, the readback counts as stale for `max(readbackDelay, pwmSetDelay)` after a write ([fan-analysis.md](fan-analysis.md#measure-the-readback-delay)) |
| `fanController.sensorWaitTimeout` | `60s` | duration | >= 0; `0` turns the wait off |
| `controllerAdjustmentTickRate` | - | - | Removed in 1.0.0, see [above](#removed-config-forms-are-config-errors-100) |
| `statistics.enabled` / `host` / `port` | `false` / `127.0.0.1` / `9000` | - | Prometheus exporter ([interfaces.md](interfaces.md#statistics-local-only-no-hardware-reads-on-scrape)) |
| `api.enabled` / `host` / `port` | `false` / `127.0.0.1` / `9001` | - | REST API and event stream ([interfaces.md](interfaces.md#rest-api-read-only-local-off-by-default)) |
| `api.maxStreamClients` | `10` | clients | >= 1 ([interfaces.md](interfaces.md#push-api-an-event-stream-encoded-once-per-cycle)) |
| `profiling.enabled` / `host` / `port` | `false` / `127.0.0.1` / `6060` | - | pprof, not reloadable |

The keys of the list entries are described in the `Configuration` sections of the subsystem documents:

- `fans[]`: [fan-controller.md](fan-controller.md#configuration) (limits, control mode, failure handling, sanity
  checks, kick start, fan types), [control-algorithms.md](control-algorithms.md#configuration) (`controlAlgorithm`),
  [fan-analysis.md](fan-analysis.md#configuration) (`pwmMap`, `setPwmToGetPwmMap`, `quirks`),
  [max-pwm.md](max-pwm.md#configuration) (`maxPwmRule`).
- `sensors[]`: [sensors.md](sensors.md#configuration).
- `curves[]`: [curves.md](curves.md#configuration).

CLI flags: `-c/--config`, `--no-color`, `--no-style`, `-v/--verbose`.

### Environment variables

Environment variables override config keys (`bindEnvironmentVariables` in `internal/configuration/config.go`); the
naming is in [Configuration](../configuration/index.md). Every key with a single value can be set this way, also
keys without a default (`FAN2GO_SENSORSTALETIMEOUT`). The value is decoded and validated like a value from the config
file. An environment value is always a string, so the decode hooks treat a string that is a plain number like that
number: `FAN2GO_TEMPSENSORPOLLINGRATE=500` is rejected for its missing unit, like `tempSensorPollingRate: 500` in the
file.

Variables without the `FAN2GO_` prefix are ignored. Up to 0.16, viper's `AutomaticEnv` without a prefix let any
variable named like a top-level key (`DBPATH`, `API`, ...) override it, which an unrelated variable of the same name
could do by accident. `InitConfig` logs a warning for every set variable named like a top-level single-value key
without the prefix (`unprefixedEnvironmentVariables`), so an upgrade from 0.16 doesn't silently fall back to the
config file value: a `DBPATH` that is ignored means another database, and fan2go analyzes all fans again, which stops
them. Nested keys are not checked, 0.16 didn't read them either.

Only the environment of the process counts, so for the daemon only root can set them (in the unit, e.g. with a
drop-in). An environment value takes the same path as a value from the config file: the same decoding, the same
validation, and the same rules wherever the config is used, also where fan2go uses the config's values after a
config error. They can't add `cmd` fans or sensors: commands only come from the config file, whose permissions are
checked if it has any, and every executable is checked before it runs.

## Known limitations and open questions

Reload:

- **A valid reload releases all fans briefly**, even if only an unrelated key changed, and resets runtime-learned
  state. Errors that only object creation detects (not validation) also cause a release and takeover by the old
  controllers.
- **A reload during an analysis waits for it.** Until every running analysis of the current config has finished,
  the old config stays active. Fans that are new in the reloaded config are analyzed after it was applied.
- **The config file watcher doesn't follow every symlink chain.** It watches the directory of the config file and of
  its final target. A change of an intermediate symlink in a third directory is not seen; `SIGHUP` still works. On
  network or FUSE file systems inotify may not report changes at all.

Hardware that is missing or appears late:

- **Skipped NVIDIA devices are never retried** (#510). An NVIDIA device that appears after startup needs a
  restart: a reload doesn't look for NVIDIA devices again. Missing hwmon devices are watched (see "Wait for missing hwmon devices"). When the device of a missing
  fan appears, the reload releases all fans briefly, like any reload. If that reload fails, the fan gets no
  controller until a reload succeeds: an invalid config file leaves the current generation running, and its watcher has
  returned. If the objects can't be created, the restarted generation watches only the sensors.
- **No fan at all means exit.** If every fan was skipped, fan2go exits with code 1 instead of waiting for their
  devices; systemd restarts it.
- **Non-config errors are retried forever** by the systemd unit (every 10 s), e.g. when no configured fan is found.

Database and hand back:

- **One process per database.** The lock is per database, not per fan: a second daemon with another `dbPath` isn't
  detected. See [the process lock](persistence.md#one-process-per-database-the-process-lock).
- **A killed daemon can't hand the fans back.** After `SIGKILL` or an OOM kill, fans stay in manual mode at their
  last PWM value until fan2go starts again; the next start hands them back to the state saved before the killed run
  took over, also if the start fails then (see "Hand back the fans of an earlier run"). Not if the database can't be
  used (e.g. it is locked by another process, or corrupt), or if the device of a fan can't be found (e.g. its driver
  loads late; the state is kept and used by the next start or reload that finds the fan). If the config file is
  missing or can't be parsed, the default `dbPath` is used: a database at another `dbPath` is not checked then.
  Without a working database, the next run takes the manual state as the original one.

Config:

- **The current directory comes first in the config search.** Without `-c`, a `fan2go.yaml` in the current
  directory wins over `/etc/fan2go/fan2go.yaml`, e.g. when a CLI command runs in a fan2go source checkout. The
  daemon unit passes `-c`, so it isn't affected. Changing the order would break setups that rely on it.
- **`CurrentConfig` is global mutable state**, see
  [Contributor rules](conventions.md#concurrency-leaf-locks-one-writer-per-fan-race-in-ci).
