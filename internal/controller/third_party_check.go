package controller

import (
	"time"

	"github.com/markusressel/fan2go/internal/ui"
)

// minThirdPartyConfirmationDelay is the shortest time between the read that finds a mismatch in a third party
// sanity check and the read that confirms it (see thirdPartyConfirmationDelay). Drivers like it87 cache the
// register values for 1.5 s, so a read within that time returns the same (possibly garbage) value again.
const minThirdPartyConfirmationDelay = 2 * time.Second

// defaultModeRecheckDelay is the time after which a second read of an unexpected control mode is taken as a fresh
// driver update, if no readback delay was measured: drivers like it87 cache the register values for 1.5 s.
const defaultModeRecheckDelay = 1500 * time.Millisecond

// repeatedRestoreCount and repeatedRestoreWindow define when PWM values that fan2go restored without a confirmation
// are reported as a third party change: repeatedRestoreCount restores within repeatedRestoreWindow (see
// notePwmRestoreEpisode). A read glitch causes at most one restore; on a racy Super I/O bus (it87 with firmware that
// reads the chip too) glitches were seen about once or twice per hour, so three within a minute are very unlikely
// (about one in 3000 glitches, every few months at that rate), while a program or firmware loop that changes the value every 30 s or faster is
// reported within a minute or two.
const (
	repeatedRestoreCount  = 3
	repeatedRestoreWindow = 60 * time.Second
)

// readbackSettleWindow is the time after a write of a new PWM value in which a reported value between the value
// written before and the new one is taken as a readback that is still settling, not as a third party change (see
// readbackMaySettle). Readbacks that ramp towards the written value take a few seconds.
const readbackSettleWindow = 10 * time.Second

// confirmationResult is the outcome of a read of a third party sanity check (see pendingConfirmation.observe).
type confirmationResult int

const (
	// confirmationMatch: the read shows the expected value, and no mismatch was pending
	confirmationMatch confirmationResult = iota
	// confirmationStarted: the read shows an unexpected value for the first time, it is confirmed later
	confirmationStarted
	// confirmationWaiting: a mismatch is pending, and the read doesn't resolve it yet
	confirmationWaiting
	// confirmationGlitch: a pending mismatch didn't persist, and fan2go didn't write in between: a read glitch
	confirmationGlitch
	// confirmationOverwritten: a pending mismatch didn't persist, but fan2go wrote a new value in between, so it
	// can't tell whether the first read was a glitch or a third party change that the write undid
	confirmationOverwritten
	// confirmationRestored: a pending mismatch didn't persist after fan2go restored its value: a read glitch, or a
	// third party change that the restore undid
	confirmationRestored
	// confirmationConfirmed: a pending mismatch persisted, it is a third party change
	confirmationConfirmed
)

// pendingConfirmation is the state of a third party sanity check that confirms a mismatch with a second read
// before it reports it: a single garbage read (e.g. a BIOS and the kernel driver racing on the index/data
// registers of a Super I/O chip) must not be reported as a third party change.
// The confirming read happens on a later update (see due), so the update loop never waits for it.
//
// The confirmation only decides about the report. Whether and when fan2go writes its value again is up to the
// check: the PWM value is restored at once (setTargetPwm), the control mode only after a second read (see urgent).
//
// A mismatch is confirmed by a read at or after due that still shows an unexpected value, or earlier by an urgent
// unexpected value that follows a read of the expected value without a write of fan2go in between: the value
// changed again after it was restored (e.g. a third party that writes its value every second), which a value cached
// by the driver can't do. A write of fan2go starts over: a readback that lags behind may show an older value of
// fan2go after it.
// Only used by the update loop.
type pendingConfirmation struct {
	// since is the time of the read that found the mismatch, zero if no mismatch is pending
	since time.Time
	// due is the time from which a read that still shows an unexpected value confirms the mismatch
	due time.Time
	// written is true if fan2go wrote a value since the mismatch was found (see noteWrite)
	written bool
	// restored is true if one of those writes restored the expected value (see noteWrite)
	restored bool
	// sawExpected is true if a read showed the expected value again since the mismatch was found and since the
	// last write of fan2go
	sawExpected bool
	// urgent is true if the last read showed an unexpected value that is restored before the mismatch is confirmed
	// (every PWM value; a control mode other than disabled, see ensureFanModeIsSetToExpectedMode)
	urgent bool
}

// pending returns true while a mismatch waits for its confirmation.
func (p *pendingConfirmation) pending() bool {
	return !p.since.IsZero()
}

// pendingFor returns the time since the read that found the pending mismatch, 0 if none is pending.
func (p *pendingConfirmation) pendingFor(now time.Time) time.Duration {
	if !p.pending() {
		return 0
	}
	return now.Sub(p.since)
}

// restoresNow returns true while a mismatch is pending whose last read is restored before it is confirmed
// (see urgent).
func (p *pendingConfirmation) restoresNow() bool {
	return p.pending() && p.urgent
}

// noteWrite records that fan2go wrote a value, if a mismatch is pending; restore is true if the write restored the
// expected value (the value didn't change). A read of the expected value before the write doesn't count anymore:
// a lagging readback may show an older value of fan2go after the write.
func (p *pendingConfirmation) noteWrite(restore bool) {
	if p.pending() {
		p.written = true
		p.restored = p.restored || restore
		p.sawExpected = false
	}
}

// clear drops a pending mismatch.
func (p *pendingConfirmation) clear() {
	*p = pendingConfirmation{}
}

// observe evaluates a read of the check at now: matches is true if it shows the expected value, urgent is true if
// it shows an unexpected value that is restored before the confirmation. A first mismatch becomes pending for
// delay. A read before that only resolves it if it confirms it (see pendingConfirmation), a read after that
// always does.
func (p *pendingConfirmation) observe(now time.Time, delay time.Duration, matches bool, urgent bool) confirmationResult {
	if !p.pending() {
		if matches {
			return confirmationMatch
		}
		*p = pendingConfirmation{since: now, due: now.Add(delay), urgent: urgent}
		return confirmationStarted
	}
	if now.Before(p.due) {
		p.urgent = !matches && urgent
		switch {
		case matches:
			p.sawExpected = true
		case p.sawExpected && urgent:
			// the value changed again after a read showed the expected value (e.g. after the restore)
			p.clear()
			return confirmationConfirmed
		}
		return confirmationWaiting
	}
	written, restored := p.written, p.restored
	p.clear()
	switch {
	case !matches:
		return confirmationConfirmed
	case restored:
		return confirmationRestored
	case written:
		return confirmationOverwritten
	default:
		return confirmationGlitch
	}
}

// thirdPartyConfirmationDelay returns the time a third party sanity check waits before it reads a value again to
// confirm a mismatch: the measured readback delay of the fan or pwmSetDelay, but at least
// minThirdPartyConfirmationDelay, so the second read comes from a fresh update of a caching driver.
func (f *DefaultFanController) thirdPartyConfirmationDelay() time.Duration {
	return max(f.readbackDelay, f.getPwmSetDelay(), minThirdPartyConfirmationDelay)
}

// clearPendingThirdPartyChecks drops the pending mismatches of the third party sanity checks, e.g. when fan2go
// hands the fan back: the values it reads afterwards are not compared with what it found before.
func (f *DefaultFanController) clearPendingThirdPartyChecks() {
	f.pendingPwmMismatch.clear()
	f.pendingModeMismatch.clear()
	f.pwmRestoreEpisodes = nil
	f.repeatedPwmRestores = consecutiveFailures{}
}

// notePwmRestoreEpisode records a PWM mismatch that fan2go restored and that a later read didn't confirm (see
// confirmationRestored): a read glitch, or a third party that changed the value once. If there were
// repeatedRestoreCount of them within repeatedRestoreWindow, it reports them as a third party change (counted in
// UnexpectedPwmValueCount, warned rate-limited) and starts over. Something that keeps changing the value less often
// than the confirmation delay is never confirmed by a second read, but it shows up here.
func (f *DefaultFanController) notePwmRestoreEpisode(now time.Time, written int, expected int) {
	episodes := f.pwmRestoreEpisodes[:0]
	for _, at := range f.pwmRestoreEpisodes {
		if now.Sub(at) < repeatedRestoreWindow {
			episodes = append(episodes, at)
		}
	}
	f.pwmRestoreEpisodes = append(episodes, now)
	f.lastPwmRestoreEpisodeAt = now
	if len(f.pwmRestoreEpisodes) < repeatedRestoreCount {
		return
	}
	f.pwmRestoreEpisodes = nil
	// the third party may have stopped the fan, give it time to start again after fan2go's write
	f.restartStallReactionPeriod()
	f.statsMutex.Lock()
	f.stats.UnexpectedPwmValueCount += 1
	f.statsMutex.Unlock()
	count, _, log := f.repeatedPwmRestores.fail(now)
	if log {
		ui.Warning("PWM of %s was changed by third party! fan2go had to restore its PWM value '%d' (expected reported "+
			"pwm '%d') %d times within %s (series in a row: %d; only the first and every %dth series are logged)",
			f.fan.GetId(), written, expected, repeatedRestoreCount, repeatedRestoreWindow, count, failureLogInterval)
	}
}

// endRepeatedPwmRestores logs the end of a series of repeated restores (see notePwmRestoreEpisode) once fan2go
// had no restore episode for repeatedRestoreWindow.
func (f *DefaultFanController) endRepeatedPwmRestores(now time.Time) {
	if f.repeatedPwmRestores.count == 0 || now.Sub(f.lastPwmRestoreEpisodeAt) < repeatedRestoreWindow {
		return
	}
	count := f.repeatedPwmRestores.succeed()
	ui.Info("PWM of %s didn't have to be restored repeatedly for %s, after %d series", f.fan.GetId(),
		repeatedRestoreWindow, count)
}
