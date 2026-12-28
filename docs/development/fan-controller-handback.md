# Taking and handing back control

Before the [fan controller](fan-controller.md) can set the speed of a fan, it has to switch the fan to manual PWM
control. When it stops, it hands the fan back: to the state the fan had before fan2go touched it, or to what
`controlMode.onExit` says. This page covers how fan2go takes control, how it remembers the original state (also
across a killed process), and how it makes sure that every way out restores the fan once. The terms (target value,
fail-safe speed, handed back) are explained in the [glossary](fan-controller.md#glossary).

The code lives in `internal/controller/controller.go` (`takeManualControl`, `storeInitialFanState`,
`restoreControlMode`), `internal/controller/restore_pwm_map.go` and `internal/controller/original_state.go`.

## Design decisions

### Control modes: take manual control, no fallback

**Decision**: `takeManualControl` writes `controlMode.active` (default `pwm`) through `fan.SetControlMode`. There
is no fallback to another mode. If the write fails and the fan doesn't read back as manual PWM anyway, the error
(`fan2go can't control the fan: can't switch fan X to control mode pwm (1): <cause>`) is returned. `Run` then stops
with state `stoppedError` and that error (status, `fan2go_controller_state`, `/controller`), hands the fan back
(see below), and the daemon warns and notifies; other fans keep running.

- If the write fails but the fan reads back as manual PWM (e.g. a read-only `pwm_enable` that is 1 already), the
  error is ignored.
- When the recovery after `onSensorFailure: restore` can't take manual control again, the fan stays handed back
  (see [Sensor and curve failures](fan-controller.md#sensor-and-curve-failures-restore-by-default-max-on-request)).
- The fan analysis and the set→get PWM sweep take manual control the same way and fail with that error instead of
  measuring a fan that fan2go doesn't control.
- Fans that cannot write a control mode (file, cmd without `setMode`, hwmon without `pwm_enable`) skip this step.
- If the fan has a [known hardware quirks](../reference/hardware-quirks.md) entry with a hint (e.g.
  `thinkpad_acpi fan_control=1`), the hint is added to the error. A fan that skips this step gets the hint on its
  first failed PWM write instead (e.g. the mainline `nct6683` driver, whose `pwm` is read-only on most boards).

On hwmon, `SetControlMode` reads `pwm_enable` back to verify it:

- Any value `>= 2` counts as automatic. The last automatic value seen (e.g. 5 on nct6775) is remembered and written
  when fan2go hands the fan back to automatic.
- Integer `active` values `>= 3` are written as is.
- A write-only `pwm_enable` (e.g. `dell_smm_hwmon`, #229) is accepted without verification.
- Many `it87` chips report manual mode at `pwm` 255 as `pwm_enable` 0. For them, the
  [`it87` known hardware quirks entry](../reference/hardware-quirks.md#it87-pwm_enable-0-at-full-duty) makes 0 with
  `pwm` 255 count as manual mode (also in the `fanModeChangedByThirdParty` sanity check, see
  [Third-party changes](fan-controller-third-party.md#sanity-checks-switch-themselves-off-when-they-cannot-work)).

Config validation rejects negative integers (all fans) and integers `>= 3` on nvidia fans, in `active` and
`onExit.mode`. hwmon fans reject a negative mode and nvidia fans a mode `>= 3` when it is set; on exit that meant
full speed and an incomplete restore whose saved state warned on every start. On nvidia fans a negative mode meant
automatic control (use `auto`). On `file` fans and `cmd` fans without `setMode` the mode has no effect, and validation
warns about it.

**Why**: fan2go cannot set the speed unless the driver is in manual mode. Up to 0.16.0, a failed write of `pwm`
fell back to `disabled` (`pwm_enable=0`). That fallback came with the first working version (2021, 052cb34) without
a documented reason, and no issue names a device that needs it. Per the kernel
hwmon docs and driver sources, `0` is not supported by `dell_smm_hwmon`, `f71882fg` (`EINVAL`) and `it87` on
IT8603E/IT8623E, so the fallback only replaced the real error with a second one. On most other drivers (e.g.
`nct6775`, other `it87` chips) `0` means full speed, and PWM writes have no effect: the controller kept running and
reported the fan as controlled while it ran at full speed. A controller that can't control its fan must say so.

**Who benefits**: Users whose fan can't be switched to manual mode (missing permissions, `thinkpad_acpi` without
`fan_control=1`): they see the real error, the status shows that fan2go doesn't control the fan, and the fan
stays in its original mode instead of running at full speed. Drivers that reject `0` (`dell_smm_hwmon`, `f71882fg`)
log only the real error.

**Alternatives considered**: Keeping the fallback for drivers where `0` is known to work: on all of them `0` is
full speed without PWM control, which is not "controlled" either. Users who want that can set
`controlMode.active: disabled` explicitly.

**Trade-offs**: On a driver that rejects `1` but accepts `0`, the fan used to run at full speed; now it is handed
back to its original (usually automatic) mode and fan2go doesn't control it. This is a breaking change.

### Control modes of cmd fans: `setMode` and `getMode`

**Decision**: A `cmd` fan has a control mode if it has a `cmd.setMode` command (`FeatureControlModeWrite`); it can read
it with `cmd.getMode` (`FeatureControlModeRead`). Everything else is the code all fan types share: taking control, the
third-party check of the mode, the restore, and handing back a fan of a killed run (the saved fan config contains both
commands).

- `%mode%` in the `args` of `setMode` is replaced with the name of the mode: `pwm`, `auto` or `disabled`. `getMode`
  prints a name or number like `controlMode.active` takes. Any other output, also a driver specific mode (3 or more),
  is a failed read.
- Without `getMode`, the original mode is unknown, so the restore switches to `auto` like for an hwmon fan with a
  write-only `pwm_enable`. `GetControlMode` returns an error then, not `pwm`: `takeManualControl` ignores a failed
  `setMode` if the fan reads as manual.
- Validation rejects `getMode` without `setMode` (a mode that can't be restored), and a `setMode` without `%mode%` in
  its `args` (it would do the same for every mode).

**Why**: Devices behind a command often have their own automatic control (BMCs of servers, laptop ECs). Without a mode,
fan2go could only leave such a fan at a fixed PWM on exit, and `onSensorFailure: restore` always fell back to `max`.

**Alternatives considered**:

- One command per mode (`setManual`, `setAuto`): no script needed for tools with a different syntax per mode, but more
  keys, and no way to set `disabled`.
- Passing the number of the mode (0, 1, 2) like `pwm_enable`: names are readable in a script, and can be passed to
  a tool that uses the same words.
- Reading the mode after each `setMode` to check it, like for hwmon fans: one more command on exit. The exit code of the
  command says whether it worked, and the third-party check finds a wrong mode while fan2go runs.

**Trade-offs**: Taking control and handing back run one more command each, so a hanging `setMode` delays the exit by its
`timeout`, or twice that without `getMode` (`auto` fails, then `pwm` with the original PWM). If the device is in manual
mode when fan2go starts for the first time, e.g. because an earlier `setPwm` script left it there, `getMode` makes that
the original mode, and every exit restores it. The mode of a device whose `setPwm` switches to manual control on its own is set twice.

### Snapshot the original state, restore it exactly once

**Decision**: Before touching the fan, `Run` stores a `FanStateSnapshot` (`storeInitialFanState`). Only values
that were read successfully are stored. On every way out of `Run` (cancel, reload, error, panic, stall), the fan is
restored through `restoreControlMode`, which is the single place that resets a fan. A `sync.Once` that `Run`
creates anew on every call (`restoreOnce`) makes sure the normal stop, an update error and a panic restore only
once. What `restoreControlMode` does depends on `controlMode.onExit`:

| `onExit`              | Control mode written                                    | PWM written                                   |
|-----------------------|---------------------------------------------------------|-----------------------------------------------|
| unset or `restore`    | original mode (if known)                                | original raw PWM, unless the mode is automatic |
| `none`                | nothing                                                 | nothing                                        |
| `mode` and/or `speed` | `mode` if set; else the original mode unless it was auto | `speed` through the `pwmMap`; else original PWM unless handing back to auto |

Special cases:

- Original mode unknown, but writable (e.g. write-only `pwm_enable`), default `restore`: switch to automatic and
  write no PWM, because on some drivers a PWM write switches back to manual. Only if that fails, set manual mode at
  the original PWM, if known (`restoreUnknownControlMode`).
- Writing the control mode fails: write the mapped value of 255 instead (full speed).
- The fan can't write its control mode, but `onExit.mode` is `auto`: the fan isn't handed back, so the PWM is written
  like without a mode. Before, such a fan (e.g. a cmd fan) stayed at the last PWM with nobody controlling it.
- The fan is read-only (`fans.IsReadOnly`; hwmon: `pwm` has no write permission bit, and `pwm_enable` has none or
  doesn't exist, e.g. `corsair-psu`): nothing is written, and the restore counts as complete. sysfs refuses to open
  such a file for writing, also for root, so fan2go can't have changed the fan, and the full-speed fallback would
  fail the same way. The check uses the file mode, not the error of a write.
- The original PWM is unknown (no readback, read failed), but needed (the fan isn't handed back to automatic, and
  `onExit` sets no `speed`): write the mapped value of 255 (full speed). Nobody controls the fan after fan2go, and
  the last speed fan2go set may be low or 0. This counts as a complete restore: the original PWM can't be known
  better. If the original mode is unknown and switching to automatic fails, full speed is written too (like a failed
  mode write: neither handed over nor complete).
- `onExit.speed` and the full-speed fallback go through the `pwmMap` (see
  [`onExit.speed` is a target value](#onexitspeed-is-a-target-value)).
- Errors before fan2go may have written to the fan (`mayHaveWrittenToFan`) don't restore anything, so a fan fan2go
  never touched is not changed by an explicit `onExit.speed`.

**Why**: Leaving a fan in manual mode at the last PWM value after fan2go exits is unsafe: the fan does not react
to temperature anymore. The old snapshot made up values it could not read (PWM 0, mode `disabled`), and restoring
them stopped fans for good (#543). `onExit: none` exists for hardware controllers that remember their last setting
and would otherwise jump to full speed (#416).

**Who benefits**: Everyone who stops or reloads fan2go; fans without PWM readback (no made-up PWM 0 on exit).

**Alternatives considered**: Restoring the PWM before the control mode (#127, like `fancontrol`); instead, the
PWM is only written when the fan is not handed back to automatic.

**Trade-offs**: Fans whose original PWM could not be read run at full speed after fan2go exits, which may be louder
than before fan2go started (set `onExit.speed` to choose the speed). Before, they kept the last speed fan2go set,
which could leave a fan stopped with nobody controlling it. The restore is best effort: failures are
logged, not retried.

### `onExit.speed` is a target value

**Decision**: `controlMode.onExit.speed: N` is a target value like the ones the control loop sets: fan2go writes
`pwmMap[N]`, the same raw value it writes for target `N` while it runs. It is not scaled to `minPwm..maxPwm`, and
`minPwm`, `startPwm`, `neverStop` and kick-starts are not applied to it. The written value doesn't depend on when
the controller stops (`restorePwmMap` in `internal/controller/restore_pwm_map.go`):

- After the `pwmMap` was computed (the normal case): `pwmMap[N]`.
- Before that (stop during the startup or the fan analysis): the `pwmMap` the controller would compute, as far as it
  is known without measuring the fan (`ResolveRestorePwmMap`), in the order `computePwmMap` uses: the configured
  `pwmMap` (identity, values, linear), else the saved one, else the one autodetected from the set -> get PWM map.
  That map is the configured one or the formula of a known hardware quirk, else the saved one, else the one this
  run measured already, else the identity for a fan without PWM readback.
- During `fan2go fan init` (a fresh analysis), the same order is used also after the new `pwmMap` was computed: the
  new maps are only saved if the analysis succeeds, so an interrupted analysis (also by a panic) writes the value the
  next start uses. Once they are saved, the restore uses them.
- If none of these is known: full speed (raw 255), logged as a warning with the cause. This happens if a fan without
  a known map is stopped before its set -> get PWM sweep finished (on its first start, or after the sweep failed),
  or if the saved maps couldn't be loaded when the controller started (e.g. the database was locked) and the run
  didn't load or measure the set -> get PWM map since.

The restore doesn't access the database. The saved `pwmMap` and set -> get PWM map are loaded once when the
controller starts (`loadSavedPwmMapsForRestore`, with the short lock timeout of the original state functions, 5 s)
and kept in the controller. They are dropped when they are deleted because the known hardware quirks changed and the
saved RPM curve isn't usable (see [Persistence](../reference/hardware-quirks.md#persistence); usable data is kept).
The map is resolved at most once per restore. `ResolveRestorePwmMap` and `LoadRestorePwmMap` (which loads the saved
maps with the same short timeout) can also be used to map `onExit.speed` without a running controller.

Config validation warns (not an error) if the configured `pwmMap` maps `N` to 0 (with the autodetected `pwmMap`: if
`N` is 0), or if `N` is below `minPwm` (else below `startPwm`): the fan may stop after fan2go exits. With an
`onExit.mode` other than manual PWM, the warning says the fan "may" stop, since it may ignore the speed.

**Why**: Before, a stop before the `pwmMap` was computed wrote `N` unmapped. With a non-identity `pwmMap`, the same
config gave two different exit speeds, and the unmapped one could be much lower (e.g. `N = 128` with a `pwmMap`
that maps it to 200). Without a known `pwmMap`, neither `N` nor the unknown `pwmMap[N]` is the higher value in
general: a stepped map can map `N` above or below it. Full speed is never lower than either. The restore runs on
shutdown, where waiting for a locked database (up to 1 minute per access) could exceed the stop timeout of the
service manager and leave the fan in manual mode at whatever value it had, e.g. 0 during the sweep.

**Alternatives considered**: Writing `N` unmapped before the `pwmMap` exists (the old behaviour, inconsistent and
possibly too slow); using the identity in that case (the same). Keeping the original PWM value instead (not what the
user configured). Loading the saved maps on exit (blocks the restore on a locked database).

**Trade-offs**: A fan without a known map that is stopped during its set -> get PWM sweep (or whose saved maps
couldn't be loaded at start) runs at full speed after exit. The saved maps are loaded once more on every start of a
controller (one more database access, skipped if the `pwmMap` is configured).

### Persist the original state until the fan is handed back

**Decision**: The snapshot is also saved in the bbolt database (bucket `fanOriginalState`, keyed by fan id, see
[fan-analysis.md](fan-analysis.md)) while fan2go controls the fan (`internal/controller/original_state.go`).

When it is saved, used and deleted:

- Saved right before fan2go may write to the fan (`markMayWriteToFan`): at the start of the initialization, the
  set -> get PWM sweep, `takeManualControl` in `Run`, and taking control again after `onSensorFailure: restore`. A
  `Run` that stops during the warm-up saves nothing.
- Deleted after a complete restore (`restoreControlModeOnceAndForget`): no write failed, no fallback to full speed,
  no panic. This covers exit, reload, update errors, panics, `fan2go fan init` and `onSensorFailure: restore` if
  the fan was handed over. `onExit: none` counts as complete. If `restore` falls back to `max`, fan2go still controls
  the fan and the entry stays. After an incomplete restore, the entry stays too, and the stopped controller reports
  the error "fan not handed back completely, see the log" in its status (`/controller`).
- On start, `storeInitialFanState` reads the fan as before, then loads the entry. A saved state wins over the
  read one (logged as a warning): the fan is presumably still in the state a killed run left behind. The hwmon
  driver value of the automatic mode is seeded into the fan (`fans.AutomaticControlModeKeeper`), so the restore
  writes e.g. 5 and not 2. Because the fan is not in its original state, the controller also restores it on errors
  or a stop before it touched the fan (`handbackPending`).
- A `controlMode.onExit.mode` that can't be parsed counts as an incomplete restore. A fan that can't write
  its control mode counts as complete (nothing more can be done), and so does a read-only fan.

How an entry is matched to its fan:

- The entry stores a hardware key built from stable config values (hwmon `platform/index/pwmChannel`, nvidia
  `device/index`, file `path`, cmd `setPwm` command), not from resolved sysfs paths. It also stores the part of the
  fan config that is needed to find the device and hand it back (`FanOriginalState.Fan`, see below).
- An entry belongs to the fan if the key matches and, for hwmon fans, the saved identity of the hwmon device
  (`name`, `device/modalias`, the resolved path of the `device` link) matches the device the fan was resolved to
  (`SavedStateMismatch`).
- Otherwise the read state is used, and the entry is moved out of the way to the key `<id> (<hardware key>)`
  (`keepSavedStateOfOtherHardware`) instead of being overwritten. The exit of the daemon or the next start hands that
  device back, or forgets it if it isn't found.
    - If that key holds the entry of another device already, the next free key `<id> (<hardware key>) #2`, `#3`,
      ... is used.
    - If it holds an entry of the same device (e.g. its hand back was incomplete), that one is kept, since it is the
      earlier and so the more original state, and the entry of the fan id is deleted.
    - If the move fails, the entry is treated like one that can't be loaded (neither overwritten nor deleted).

The saved fan config:

- `FanOriginalState.Fan` has its own JSON types (`internal/persistence/original_state_fan.go`, with a `version`),
  not the config types, whose decoding is made for the config file. It holds the device config without resolved
  sysfs paths plus the identity of an hwmon device, `controlMode.onExit`, the configured `pwmMap` and
  `quirks.enabled`.
- A fan config that can't be read (e.g. another version) doesn't make the entry corrupt: the entry is used without
  it (`FanUnreadable`).
- When a controller uses an entry (or the start sets the fan to it), the entry is saved again with the current fan
  config if it differs (`saveWithCurrentFanConfig`): entries of older versions without it, and entries with the
  `onExit` or `pwmMap` of the killed run. The original control mode and PWM are kept. So a hand back without the
  controller (e.g. after an incomplete restore, when the daemon exits) uses the current `onExit`.
- With the saved fan config, every start hands back the fans of entries that no controller of the run uses, before
  any controller runs, also when the config is invalid or the fan was removed from it, and all fans if the start
  fails (see "Hand back the fans of an earlier run" in [daemon.md](daemon.md)). The saved commands of `cmd` fans and
  paths of `file` fans are only used if the database file and its directory are owned by root or the user fan2go runs
  as, and not writable by group or others.
- Entries of fans that are no longer configured are handed back at daemon start, then deleted. If the device
  can't be found, or the entry was saved by an older version without the fan config, they are logged once and
  deleted (see [daemon.md](daemon.md)).

Errors:

- Corrupt entries (unparsable, PWM outside 0..255, control mode other than 0, 1, 2) are deleted and ignored.
- Database errors never stop a controller. A load error (e.g. the database is locked): the read state is used,
  and this controller neither overwrites nor deletes the entry, so a later run can still use it. The load is retried
  once per `Run`, right before fan2go takes over the fan. A save error: fan2go takes control anyway (as before). A
  delete error: the next run restores to the same state again. These operations wait at most 5 s for the database
  lock, not 1 minute.

**Why**: Before, the snapshot lived in memory only. After SIGKILL or an OOM kill (`MemoryMax=256M` in the unit),
the fan stays in manual mode at the last PWM; systemd restarts fan2go, which took that state as "original" and
"restored" manual mode at a fixed PWM on its next exit. The same happened on reload when the old controller's
restore was incomplete: the new controller snapshotted fan2go's own state. An entry that only exists while fan2go
controls the fan is a precise marker for "not handed back".

**Who benefits**: Users running fan2go under systemd (OOM kills, crashes, hard restarts); hwmon users with a
driver specific automatic mode.

**Alternatives considered**:

- Treating manual mode at startup as unknown and handing the fan back to automatic control (wrong for users who keep
  a fan in manual mode on purpose).
- A boot id check, so that entries from before a reboot are ignored (rejected: a warm reboot can keep manual mode,
  and the saved state is still the one from before fan2go touched the fan).
- An `ExecStopPost` helper that restores without a new start (not implemented).
- A state file at a fixed path (e.g. in the `StateDirectory` of the unit) instead of the database, so the hand back
  doesn't depend on the `dbPath` of the config. The default `dbPath` is in that directory already, the process lock
  is per database, and `fan2go fan init` uses the same entries; only a config error with another `dbPath` in a
  config file that others can change is not covered (the hand back then uses the default `dbPath`).

**Trade-offs**:

- A fan left behind by a killed run is only handed back when fan2go starts the next time, not right after the kill
  (systemd restarts it after 10 s). If the user changes the fan state between the kill and the next start, the saved
  state still wins.
- A configured fan whose controller uses its entry is only set to its saved state at the start, not handed back like
  on exit, until its controller takes over. `onExit` only counts there where the saved state doesn't say what to
  write: with `none`, a fan whose original PWM is unknown and that isn't handed back to automatic control is left
  untouched instead of being set to full speed (the loud burst `none` is chosen to avoid); a known original state is
  still written. `speed` replaces an unknown original PWM, which is written as full speed otherwise.
- The hand back at the start maps `onExit.speed` like a stop before the `pwmMap` was computed (configured, else
  saved, else full speed); a `pwmMap` that would only be measured is not known there.
- Without a working database, the behaviour is the old one.
- A fan whose restore always fails (e.g. a driver that rejects automatic mode) keeps its entry, so every start logs
  the "didn't hand the fan back completely" warning; the saved state is still its true original.
  `fan2go fan --id <id> reset` hands such a fan back once more and deletes the entry (also for a fan that is not
  configured anymore).
- `fan2go fan init` refuses to run while the daemon uses the same database (see [fan-analysis.md](fan-analysis.md)),
  so it can't use and delete the daemon's entry.

### Panics, signals and hanging commands must not skip the restore

**Decision**:

- `Run`, the RPM monitor and the update loop recover panics, log them with a stack trace and return them as
  errors. The update loop restores right away, because it is the only goroutine that writes to the fan. A panic in
  the RPM monitor stops the update loop first, and `Run` restores after `g.Run()` returns, so an in-flight
  `SetPwm` can't land after the restore. A panic inside the restore is logged too.
- On an update error, the fan is restored first and the user notified afterwards (`stopAfterUpdateError`), so a
  hanging notification (D-Bus, `systemd-run`) cannot delay the restore.
- The signal handler keeps its subscription until the process exits. Further SIGINT/SIGTERM/SIGHUP during shutdown
  are logged and ignored (`ignoreSignalsDuringShutdown`). Only SIGKILL forces an exit.
- `cmd` fan commands have a timeout (`timeout`, default 2 s). On timeout, the whole process group is killed, and
  a 500 ms wait delay bounds waiting for output held open by background processes.
- A failing controller only stops itself. The daemon logs and notifies ("Fan Controller: <id>"), and other fans
  stay controlled.

**Why**: Before #548, a second Ctrl-C crashed the process (`panic: send on closed channel`), a non-executable
`cmd` crashed the daemon, a background process could block a command (and the restore) forever, and any panic
left all fans in manual mode.

**Who benefits**: People running fan2go headless under systemd; `cmd` fan and sensor users.

**Trade-offs**: SIGKILL and OOM kills still leave the fan at its last PWM until the next start hands it back (see
above, and "Hand back the fans of an earlier run" in [daemon.md](daemon.md)). After a power loss, the firmware resets
the fan; the next start still finds the saved state of the run that was interrupted and handles it the same way.
Ctrl-C twice still waits for the restore. A stopped controller stays stopped until restart or reload.

## Known limitations

- A fan left behind by SIGKILL or an OOM kill is only handed back by the next start (see
  [Persist the original state](#persist-the-original-state-until-the-fan-is-handed-back)).
- A fan whose original PWM is unknown runs at full speed after fan2go exits, unless `onExit.speed` is set.
- The restore is best effort: failures are logged, not retried.
