# Third-party changes

Another program, the BIOS or a driver can change the PWM value or the control mode of a fan while fan2go controls
it. The [fan controller](fan-controller.md) restores its PWM value on the next update (see
[Skip writes that would not change anything](fan-controller.md#skip-writes-that-would-not-change-anything-restore-any-other-value-at-once)).
This page covers how it tells a real third-party change from a stale or garbage reading, when it reports one, and
how it restores the control mode. The terms (readback delay, target value) are explained in the
[glossary](fan-controller.md#glossary).

The checks are `sanityCheck.pwmValueChangedByThirdParty` and `sanityCheck.fanModeChangedByThirdParty`. The code
lives in `internal/controller/controller.go` (`setTargetPwm`, `ensureNoThirdPartyIsMessingWithUs`, `checkFanMode`)
and `internal/controller/third_party_check.go` (`pendingConfirmation`).

## Design decisions

### Readback window: compare with the value written last

**Decision**: Once a readback delay was measured (`readbackDelay`, see [fan-analysis.md](fan-analysis.md)), the
readback may still show a value from before the last write for `max(readbackDelay, pwmSetDelay)` after it
(`readbackMayBeStale`; without a measured readback delay there is no window). In that window:

- The third-party check doesn't read, and `setTargetPwm` compares the target with the value written last instead of
  the readback. Otherwise a write of A, B, A within the delay would read back A for the second A and skip it, so B
  would stay.
- When the target doesn't change, `setTargetPwm` still reads the PWM. A value lower than every value the readback may
  still show (`staleFloorPwm`) can't be a stale readback, so it is written again at once
  (`restoreLowerPwmInStaleWindow`). Any other value waits until the window has passed.
- The floor starts at the lower of the value written and the value read before the window. Values written in the
  window lower it. Two reads in a row in the window raise it, because the readback moves towards the written value;
  a single garbage read doesn't raise it. A read of the written value means the readback caught up: the floor becomes
  the written value.
- fan2go writes again only for a value other than the one that made it write last. So a readback that always reads
  lower than written (an outdated `setPwmToGetPwmMap`, firmware that caps the value) doesn't cause a write on every
  update. That write doesn't restart the window.

**Why**: The window keeps a driver that reports a written value late (older `nct6687` versions, #272) from causing
writes and false reports. Its floor keeps a third party that writes a low value faster than the window from holding
the fan there.

**Alternatives considered**: Restoring higher values in the window before it has passed: that would need a ceiling
like the floor, for a value that doesn't slow the fan down.

**Trade-offs**:

- A third party that sets a higher value in the readback window, or the same low value twice in it without a read
  of the written value in between, keeps it until the window has passed (at most 2 s, or a longer `pwmSetDelay`).
- A readback that alternates between the written value and a lower one in the window can't be told apart from a
  third party: it causes a write about every other update.

### Confirm third-party changes before reporting them

**Decision**: When `pwmValueChangedByThirdParty` or `fanModeChangedByThirdParty` reads an unexpected value, the
controller doesn't warn or count it as a third party change yet. It remembers the mismatch (`pendingConfirmation`)
and reads the value again on every update. The confirmation delay is `max(readbackDelay, pwmSetDelay, 2 s)`; the
update loop doesn't wait for it. The confirmation only decides the report: the PWM value has been restored on the
update that read it. The control mode is different (see below).

A pending mismatch (PWM or mode) ends in one of these outcomes. Rows marked "PWM only" don't apply to the mode:

| Outcome | When | What fan2go does |
|---|---|---|
| Confirmed | A read after the delay still shows an unexpected value. Or a read before it shows one after a read of the expected value, without a write of fan2go in between: a value cached by the driver can't change back and forth, so this catches a third party that writes again faster than the delay. A write of fan2go starts over, because a readback that lags behind may show fan2go's previous value after it (e.g. during a ramp). | PWM: counts it in `UnexpectedPwmValueCount` (metric `fan2go_controller_unexpected_pwm_values_total`) and warns, rate-limited: the first change, every 25th in a row and the recovery. Mode: writes `controlMode.active` (`trySetManualPwm`), see below. |
| Restored | A read after the delay shows the expected value after fan2go restored it. That was a read glitch or a third party change that the restore undid; fan2go can't tell. | Logs it at debug level. PWM only: every restore is counted in `PwmRestoredBeforeConfirmationCount` (metric `fan2go_controller_pwm_restores_total`, at most once per readback window), whether the pending mismatch also saw a new target or not. |
| Repeated restores (PWM only) | 3 restored mismatches within 60 s (`repeatedRestoreCount`, `repeatedRestoreWindow`). | Reports a third party change: one count in `UnexpectedPwmValueCount` and the warning "PWM of `<fan>` was changed by third party! fan2go had to restore its PWM value ... 3 times within 1m0s", rate-limited per series (first, every 25th, and an INFO line once there was no restore for 60 s). Then the count starts over. A confirmed change resets it, because that one is reported already. |
| Glitch | A read after the delay shows the expected value, and fan2go didn't write in between. Since every PWM mismatch is restored at once, this only happens for the PWM when the restore write failed. | Counts it in `PwmReadGlitchCount` (PWM) or `ControlModeReadGlitchCount` (mode) (metrics `fan2go_controller_pwm_read_glitches_total`, `fan2go_controller_control_mode_read_glitches_total`). |
| Overwritten | fan2go wrote a new target in between, and no restore. | Ignores it (mode: logged at debug level). |
| Readback still settling (PWM only) | The first read lies between the value fan2go wrote before and the new one, within 10 s after that new value (`readbackSettleWindow`, `readbackMaySettle`). This is most likely a readback that lags behind or ramps towards the new value: no measured readback delay (e.g. a fan analyzed by an older version), or a readback that settles more slowly than the measured delay. | Its restore doesn't count towards repeated restores. A read that confirms it is only logged at debug level as long as it is still in that range. |

A PWM value that can't be read drops a pending mismatch.

**Control mode**: a single unexpected read doesn't write the mode. On a racy bus, the `pwm_enable` write is a
read-modify-write of a configuration register, and a fan in automatic mode is under firmware control, not stopped.

- The mode is read again on every update. If a read at least `modeRecheckDelay` after the first one still shows a
  mode other than the active one and other than disabled, `trySetManualPwm` writes `controlMode.active`, before the
  confirmation. `modeRecheckDelay` is the measured readback delay, but at least 1.5 s
  (`defaultModeRecheckDelay`, the cache period of `it87`) and at most the confirmation delay.
- Disabled (full speed on most drivers) is only restored after the confirmation.
- A restored mode is logged at debug level.
- Only a confirmed automatic mode replaces the automatic mode fan2go writes to hand the fan back (hwmon: the last
  known `pwm_enable` value >= 2); a glitched read doesn't.
- The fan resolves the it87 quirk (`pwm_enable` reads 0 at PWM 255, see
  [hardware-quirks.md](../reference/hardware-quirks.md)) before the check sees the mode: manual mode at full duty
  reads as manual PWM, and 0 at any other PWM reads as disabled.
- Handing the fan back (`onSensorFailure: restore`) and a new run drop pending mismatches and restore episodes.

**Why**: On a board with an ITE IT8665 Super I/O whose BIOS also reads the chip (through ACPI/WMI, with the
out-of-tree `it87` driver and `acpi_enforce_resources=lax`), single readings return garbage: both PWM channels of
the chip read the same wrong value, and the next reading is fine again, about once or twice per hour. The BIOS and
the driver most likely race on the index/data register pair of the chip. Without a confirmation, every such reading
was reported. A second read right away doesn't help: `it87` caches the register values for 1.5 s; after 2 s, the
read comes from a fresh update of the driver.

Because fan2go restores the PWM at once, a third party that changes it less often than the confirmation delay is
never confirmed by a second read. Firmware or tools that do that periodically are common (#64, #75, #378), so
repeated restores are reported. 3 within 60 s: a glitch causes at most one restore, so at one or two glitches per
hour, three within a minute happen about once in 3000 glitches (every few months at that rate), while anything that
changes the value every 30 s or faster is reported within a minute or two. Two restores would already be reported
about once a day.

**Who benefits**: Users of Super I/O chips that firmware accesses as well: no false warnings. Users with competing
software: a warning, whether it writes every second or every 20 s.

**Trade-offs**:

- A one-off third party change, or one less often than 3 per minute, is restored but not reported; it shows up in
  `fan2go_controller_pwm_restores_total`. A higher value is restored at once too, so a one-off raise is not reported
  either.
- Two garbage reads within one confirmation delay, with a good read between them, are reported as a third party
  change.
- A third party change that fan2go overwrites with a new target before the confirmation is not reported. With a
  target that changes on most updates and a measured readback delay, the check rarely runs (see
  [fan-analysis.md](fan-analysis.md)).
- Without a measured readback delay, a stale readback right after a write can be restored and counted as a restore.
- PWM reads that fail now and then drop a pending mismatch each time.
- A third party that sets a value between fan2go's previous and new value within 10 s after a target change is not
  reported for that change.
- A garbage mode read that a driver caches for longer than `modeRecheckDelay` still writes the mode once.
- A fan switched to automatic mode by a third party stays in it for `modeRecheckDelay` plus one update after the
  check reads it.

### Sanity checks switch themselves off when they cannot work

**Decision**: `sanityCheck.pwmValueChangedByThirdParty` needs a PWM readback, and
`sanityCheck.fanModeChangedByThirdParty` needs a readable control mode. If the fan lacks the feature, the
controller logs a warning once and calls `fan.DisableSanityCheck`, which sets a runtime override in the fan
config under the fan lock. The REST API shows the effective value, `"enabled": false`.

For hwmon fans, `Supports` reads `pwm` (and `pwm_enable`) up to 3 times before it reports the feature as missing,
and remembers a successful read for the lifetime of the fan, so that expensive reads (e.g. over SMBus) don't run
twice per update. A failed read isn't remembered: the next call tries again, so a transient read error only
affects that one update (or disables the sanity check). A fan whose `pwm` can't be read at all costs up to 3 reads
per call.

`fanModeChangedByThirdParty` reads the control mode at most once per `throttleDuration` (default 10 s), and on
every update while a mismatch is pending. It compares the mode with the active one (`controlMode.active`, default
pwm). An hwmon fan reads every `pwm_enable` value >= 2 as automatic, so with a driver specific integer
`controlMode.active` >= 3, a read of automatic counts as a match. On a mismatch, it calls `trySetManualPwm` again,
which writes `controlMode.active`:

- for most modes, once a read after `modeRecheckDelay` shows an unexpected mode again;
- for disabled (full speed on most drivers; on some, e.g. `oxp-sensors`, it hands the fan to the embedded
  controller), only after a confirming read (see
  [Confirm third-party changes](#confirm-third-party-changes-before-reporting-them)).

The restore is logged at debug level only. This check also runs inside `setTargetPwm`, so it covers the max PWM
writes during a sensor failure.

A failed PWM write reads the mode at once, regardless of the throttle: `it87` rejects PWM writes with `EBUSY` while
the fan is in automatic mode. Without that, a third party switch to automatic right after a mode check left the
next check 10 s away, and the write failures stopped the controller first (see
[Persistent PWM write failures](fan-controller.md#persistent-pwm-write-failures-restore-and-stop-after-10-s-and-3-attempts)).
Now the mode is restored `modeRecheckDelay` (at most 2 s) plus one update after the first failed write.

**Why**: Some BIOSes and tools switch `pwm_enable` back to automatic while fan2go runs. The throttle avoids a
`pwm_enable` read and write every cycle. `DisableSanityCheck` replaced `fan.SetConfig(...)`, which swapped the whole
config while the RPM monitor read it (#544).

**Who benefits**: Users whose BIOS or vendor tools take back fan control; users of `file` fans and `cmd` fans without `getMode` (no mode read).

**Trade-offs**:

- A config reload creates new fan objects, so the override and its warning come back after each reload.
- While PWM writes keep failing for another reason, every failed write reads the mode once more. Failed mode reads
  and failed restores are logged rate-limited (the first, every 25th and the recovery).
- With `fanModeChangedByThirdParty` disabled, a fan that a third party switches to a mode that rejects PWM writes
  stops the controller after 10 s.

## Constants

Not configurable. `maxReadbackDelay` (the longest readback window with the default `pwmSetDelay`) and
`failureLogInterval` are in the [table of the core page](fan-controller.md#constants).

| Constant | Value | Where |
|---|---|---|
| `minThirdPartyConfirmationDelay` | 2 s, the shortest confirmation delay | `internal/controller/third_party_check.go` |
| `defaultModeRecheckDelay` | 1.5 s, the shortest `modeRecheckDelay` | `internal/controller/third_party_check.go` |
| `repeatedRestoreCount`, `repeatedRestoreWindow` | 3 restores within 60 s | `internal/controller/third_party_check.go` |
| `readbackSettleWindow` | 10 s | `internal/controller/third_party_check.go` |

## Known limitations

- A third-party change that is rarer than 3 per minute is restored, but not reported (see
  [Confirm third-party changes](#confirm-third-party-changes-before-reporting-them)).
- A higher value set in the readback window stays until the window has passed (see
  [Readback window](#readback-window-compare-with-the-value-written-last)).
- The runtime overrides of the sanity checks are lost on reload.
