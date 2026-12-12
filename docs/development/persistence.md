# Persistence: the database

fan2go keeps two kinds of data in a local database: the results of the [fan analysis](fan-analysis.md), so later
starts skip the measurement, and the original state of each fan while fan2go controls it, so a later run can hand the
fan back after a crash (see [Hand back the fans of an earlier run](daemon.md#hand-back-the-fans-of-an-earlier-run)).
This document describes the file and its buckets, the process lock that keeps two fan2go processes apart, the format
version, and the commands `fan2go fan init` and `fan2go fan reset` that replace and delete the data.

The code lives in `internal/persistence/persistence.go` (storage), `internal/persistence/analysis_info.go` (the
`fanAnalysisInfo` record), `internal/persistence/process_lock.go` (the process lock), `internal/persistence/trust.go`
(the trust check), `internal/persistence/original_state.go` (the saved original states) and `cmd/fan/init.go` /
`cmd/fan/reset.go` (CLI).

## Overview

### Start here by symptom

- **The daemon exits with code 78 and names the database format version**: the database was written by a newer
  fan2go. See [Database format version](#database-format-version-refuse-a-newer-one).
- **The daemon, `fan init` or `fan reset` refuses to run because another fan2go process uses the database**: see
  [the process lock](#one-process-per-database-the-process-lock).
- **The daemon exits with code 78 and names the directory of `dbPath`**: the directory isn't writable, see
  [Startup sequence](daemon.md#startup-sequence).
- **A fan is analyzed again on every start, or never again**: see
  [Re-analyze only on missing or corrupt data](fan-analysis.md#re-analyze-only-on-missing-or-corrupt-data).

### Terms

- **Analysis data**: the RPM curve, the `setPwmToGetPwmMap`, the `pwmMap` and the `fanAnalysisInfo` record of a fan.
- **Original state**: the control mode and PWM value a fan had before fan2go took it over, with the part of the fan
  config needed to hand it back (`fanOriginalState`).
- **Process lock**: an advisory lock on `<dbPath>.lock` that only one fan2go process can hold.

## How it works

### The file

Data is stored in a bbolt database at `dbPath` (default `/var/lib/fan2go/fan2go.db`). The daemon calls
`Persistence.Init`, which creates the parent directory (mode 0755); the file is created with mode 0600. In a
directory that fails the trust check (`persistence.CheckDatabaseTrust`, see
[the trust check](daemon.md#security-the-trust-check-of-the-database)), the file is opened with `O_NOFOLLOW`. Every
`Load`/`Save`/`Delete` opens the database, runs one transaction and closes it again. bbolt takes an exclusive file
lock on open and waits up to 1 minute (`bolt.Options{Timeout: 1 * time.Minute}`) before it gives up.

### The buckets

Five buckets, keyed by fan `id`, values are JSON, and the `meta` bucket with the format version of the database (see
[Database format version](#database-format-version-refuse-a-newer-one)):

| Bucket                 | Content                                  | Example                       |
|------------------------|------------------------------------------|-------------------------------|
| `fans`                 | RPM curve, target PWM to RPM (or `null`) | `{"0":0,"1":0,...,"255":1510}`|
| `fanSetPwmToGetPwmMap` | set PWM to reported PWM                  | `{"0":0,"1":1,...}`           |
| `fanPwmMapping`        | `pwmMap`, an array of exactly 256 values | `[0,1,2,...,255]`             |
| `fanOriginalState`     | state before fan2go took control, only while it controls the fan | `{"hardware":"hwmon:nct6798/1/pwm1","controlMode":2,"automaticControlMode":5,"pwm":120,"fan":{"version":1,"hwMon":{"platform":"nct6798","index":1,"rpmChannel":1,"pwmChannel":1,"hwmonName":"nct6798",...}}}` |
| `fanAnalysisInfo`      | see below | `{"quirk":"corsaircpro","quirkVersion":1,"readbackDelayMillis":0,"breakawayPwm":116,"tachIntervalMillis":1000,"spinUpMillis":1800,"coastDownMillis":6500,"maxPwmRule":"peakRatio","pwmRange":255}` |

The `fanAnalysisInfo` record describes how the analysis data was measured:

- the known hardware quirks entry the analysis data of a hwmon fan was measured with
  ([details](../reference/hardware-quirks.md#persistence));
- the measured readback delay, for fans whose PWM can be read back (see
  [Measure the readback delay](fan-analysis.md#measure-the-readback-delay));
- the measured breakaway PWM value, tach interval, spin-up delay and coast-down time (see
  [Measure the breakaway PWM value](fan-analysis.md#measure-the-breakaway-pwm-value));
- the saturation rule of the curve (see [`maxPwm`](max-pwm.md#the-saved-saturation-rule-of-the-curve));
- whether the saved `setPwmToGetPwmMap` was assumed for a `neverStop` fan (`assumedSetPwmToGetPwmMap`, also for file
  and cmd fans; see [`neverStop` fans aren't swept unattended](fan-analysis.md#neverstop-fans-arent-swept-unattended));
- the range of the saved PWM values (`pwmRange`, 255). A record without it has nvidia values in percent, converted on
  start (see [fan-controller.md](fan-controller.md#nvidia-fans-use-0255-like-every-other-fan-type)).

A fan without an RPM sensor stores `null` in `fans`: it counts as "analyzed, no curve" as long as the fan has no
RPM sensor. If a hwmon or nvidia fan has one later (a fixed `rpmChannel`, a driver that was loaded late), the `null`
curve counts as missing and the fan is analyzed again. File and cmd fans store their fixed linear curve (0..255 to
0..255). It isn't a measurement: their boundaries come from the config, and it doesn't count as a working tach for
the stall check and the kick start (`tachIsCredible`). `fan2go fan curve` shows it, though.

`fanOriginalState` is not analysis data: it is described in [fan-controller.md](fan-controller.md), uses a 5 s lock
timeout, and its entries of removed fans are handed back at daemon start and deleted if that is complete (see
[Hand back the fans of an earlier run](daemon.md#hand-back-the-fans-of-an-earlier-run)).

## Design decisions

### One bbolt file, opened per operation

**Decision**: All data is in one bbolt file. Every access opens it, runs one transaction and closes it again (see
[The file](#the-file)). Values are JSON.

**Why**: bbolt is an embedded, pure Go key-value store: no external service, one file, crash-safe transactions.
Opening it per operation lets the read-only CLI commands (`fan curve`, `fan rpm`) read the file while the daemon runs,
because no process keeps the bbolt lock. `fan init` and `fan reset` take the exclusive process lock and refuse to run
next to the daemon (see [below](#one-process-per-database-the-process-lock)). JSON values are easy to inspect and
tolerant of small type changes.

**Who benefits**: Packagers (no service dependency, one path to configure), users who run CLI commands while the
daemon runs.

**Trade-offs**: Every access pays for opening the file and taking the lock; parallel controllers in one process
serialize on it. If another process keeps the file open for more than a minute, loads fail and the affected
controllers stop (see [Re-analyze only on missing or corrupt data](fan-analysis.md#re-analyze-only-on-missing-or-corrupt-data)).
Analysis data of fans that were removed from the config is never cleaned up.

### One process per database: the process lock

**Decision**: A database is used by one fan2go process at a time. The daemon, `fan init`, `fan reset` and the writing
forms `fan speed <value>` and `fan mode <value>` take an advisory lock (`flock`) on `<dbPath>.lock` and refuse to run
if another process holds it (`persistence.AcquireProcessLock`). The daemon holds it from its start until it exits,
the commands only while they run.

- The file contains the PID of the holder for the error message.
- The kernel releases the lock when the process exits, also after `SIGKILL`, so a lock file left behind never blocks
  and needs no stale-PID check.
- The lock file is truncated, so it is always opened with `O_NOFOLLOW` and must be a regular file.
- Read-only commands don't take the lock: `fan curve`, `fan rpm`, and `fan speed` and `fan mode` without a value.
- The daemon creates the directory of `dbPath`. If it doesn't exist, no daemon has used the database, and
  `fan speed <value>` and `fan mode <value>` take no lock (and don't create the directory).
- A user that can't write the lock file (`fan speed <value>` for a file fan, without root) takes a shared lock on it
  instead (`persistence.AcquireProcessLockShared`), so writing to a fan that this user may access keeps working while
  no daemon runs.

The error tells the user to stop the other process first: "another fan2go process (PID 1234) uses the fan2go database
(lock file /var/lib/fan2go/fan2go.db.lock). Is the fan2go daemon running? Stop it first (e.g. 'sudo systemctl stop
fan2go'), then run this command again". The daemon refuses to start while one of the commands runs (exit code 1).

**Why**: A value written by the CLI would be overwritten by the daemon on its next update. `fan init` used to run next
to the daemon: both wrote to the same fan, the measurement was garbage, and the daemon kept its old data. The API
can't be used to detect the daemon, because it is off by default.

**Trade-offs**: The daemon has to be stopped for `fan init` and `fan reset`, also to analyze a fan it doesn't control.
The lock is per database, not per fan: a second daemon with another `dbPath` isn't detected. The lock of
`runFanInitializationInParallel: false` only covers one process.

### Database format version: refuse a newer one

**Decision**: The `meta` bucket holds the key `formatVersion`, a decimal number (`persistence.FormatVersion`, 1). Every
open of the database (`openPersistenceFile`) checks it. A database without it has version 1 (the format of the
versions before it was introduced) and gets it written. A database with a newer version, or one that can't be read
as a number, is closed again without reading or changing anything: every `Load`/`Save`/`Delete` returns an error that
wraps `persistence.ErrUnsupportedFormat`, which is not `IsMissingOrCorrupt`, so no entry is deleted as corrupt and no
fan is analyzed again. The daemon checks the version right after it took the process lock, before it touches a fan
(`persistence.CheckFormatVersion`), and exits with a config error (code 78), so systemd doesn't restart it. `fan init`
and `fan reset` check it before they touch a fan (`openPersistenceExclusively`). The error says to install the newer
version again or to move the database away. RELEASING.md says when to increment the version.

**Why**: Without a version, an older fan2go (after a downgrade) deletes the entries that it can't parse as corrupt
(see [Re-analyze only on missing or corrupt data](fan-analysis.md#re-analyze-only-on-missing-or-corrupt-data)) and
analyzes the fans again, which stops them. Worse, it may parse an entry whose meaning has changed and control the fans
with wrong data. Refusing to start leaves the fans with the firmware or driver, as before fan2go ran, and keeps the
data for the newer version. Running without the database was rejected: every fan without usable data would have to
be analyzed (and stopped) on every start, and the original fan states for the hand back after a crash couldn't be
saved.

**Who benefits**: Users who downgrade after a problem with a new release: the newer version keeps its data, and the
older one doesn't stop the fans for an analysis or run them with misread data.

**Trade-offs**: A downgrade across a format version needs the user to act (move the database away, which means a
new analysis). Releases up to 0.16.0 don't check the version: they ignore the `meta` bucket and may delete entries
they can't parse. While the daemon refuses to start, fans that a crashed newer version didn't hand back stay as it
left them: their saved original states are in the database the older version doesn't read.

### `fan2go fan init`: fresh data, replaced on success

**Decision**: `fan2go fan --id <id> init` measures the fan again with `RunInitializationAndRestore`: the
`setPwmToGetPwmMap` (unless it comes from the config or a known readback formula), the `pwmMap` and the RPM curve.

- It doesn't use the saved data of the fan (`freshAnalysis`), and doesn't change it until the analysis succeeded.
  Then it deletes the saved RPM curve, `setPwmToGetPwmMap`, `pwmMap` and analysis info, and saves the new ones in one
  transaction (`Persistence.ReplaceFanAnalysisData`). A failed or interrupted run, or a failed save, keeps the saved
  data.
- It prints the measured curve.
- It always hands the fan back afterwards: on success, on errors, on SIGINT/SIGTERM and on panics (unless it failed
  before writing to the fan). Hand back means the original control mode and PWM value, or `controlMode.onExit` (see
  [Fan controller](fan-controller.md)).
- Like the daemon, it saves the original state in `fanOriginalState` while it controls the fan, uses a saved one (left
  behind by a killed daemon or `fan init`) instead of the current state, and deletes it after a complete hand back.
- It sweeps fans with `neverStop` too (see
  [`neverStop` fans aren't swept unattended](fan-analysis.md#neverstop-fans-arent-swept-unattended)).
- It creates the database directory (`Persistence.Init`) and takes the process lock.
- Flags: `--fan-response-delay` (`-e`) and `--assume-pwm-map-identity`.

Errors saving the result are returned (the analysis fails), in `fan init` and in the daemon. Before, the daemon only
logged a failed save and then failed with a confusing "not exist" when it loaded the data again.

**Why**: Before #512, a failed or interrupted `fan init` left the fan in manual mode, in one case at PWM 255 (#511).
Before #549, a successful run left the fan in manual mode at the last PWM value of the analysis while the daemon was
stopped. Before 1.0.0, `fan init` deleted the data before it measured, so a failed or interrupted run lost valid data
and the next start ran an unexpected analysis. On a system where the daemon never ran, the command failed with "no
such file or directory".

**Who benefits**: Users re-analyzing a fan by hand, especially without the daemon running: the fan never stays at an
arbitrary speed, and the old data survives a failed run.

**Trade-offs**: The daemon (which analyzes only fans without usable data) saves the analysis info and then the curve,
in two transactions; if it is killed in between, the curve is missing, and the next start analyzes the fan again. The
other order would leave a curve without its record, which counts as data of an older version (see
[Persistence](../reference/hardware-quirks.md#persistence)). A running daemon doesn't pick up data written by
`fan init` until restart or reload; it has to be stopped for `fan init` anyway.

### `fan2go fan reset`: hand back, then delete

**Decision**: `fan2go fan --id <id> reset` deletes the analysis data of the fan. It creates the database directory
and takes the process lock, like `fan init`.

- If there is a saved original state, it first hands the fan back to it like the daemon start does for a fan without
  a controller (with the saved fan config and `onExit`, `internal.ResetSavedFanState`), and then deletes it. It
  deletes it also if the hand back was incomplete, the fan can't be found, or the database fails its trust check for
  the saved config of a `cmd` or `file` fan (the command doesn't run, the file isn't written; see
  [the trust check](daemon.md#security-the-trust-check-of-the-database)).
- It accepts the id of a fan that is not configured anymore if it has a saved original state.
- For a configured fan whose device can't be found (e.g. a removed hwmon chip), it still hands back and deletes the
  saved original state, then fails with the lookup error: the analysis data is kept.
- Only a config that can't be loaded stops it before the saved state is touched.

**Why**: The warnings about a saved state that can't be handed back point to this command: it is the way to clear a
state whose fan is gone for good. The user asked to clear it, so it is deleted even if the hand back didn't work.

## Configuration

| Key | Default | Used for |
|---|---|---|
| `dbPath` | `/var/lib/fan2go/fan2go.db` | the bbolt database file; not reloadable (restart needed). A new database makes fan2go analyze all fans again |

With the systemd unit, a `dbPath` outside `/var/lib/fan2go`, `/etc/fan2go`, `/var/log/fan2go` and `/run/fan2go`
needs `ReadWritePaths=` (see [systemd](daemon.md#systemd-hardened-unit-restart-on-any-exit)).

CLI: `fan2go fan --id <id> init [--fan-response-delay <delay>] [--assume-pwm-map-identity]`,
`fan2go fan --id <id> reset`, `fan2go fan --id <id> curve`.

## Known limitations and open questions

- Entries of fans removed from the config stay in the database.
- `dbPath` changes need a restart: the daemon creates its persistence once (`runDaemon`) and reuses it on reload
  (a reload logs a warning if `dbPath` changed).
- The daemon has to be stopped for `fan init` and `fan reset`, and doesn't pick up the data of `fan init` until
  restart or reload.
- One process per database, not per fan: a second daemon with another `dbPath` isn't detected.
