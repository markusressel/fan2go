package controller

import "time"

// minThirdPartyConfirmationDelay is the shortest time between the read that finds a mismatch in a third party
// sanity check and the read that confirms it (see thirdPartyConfirmationDelay). Drivers like it87 cache the
// register values for 1.5 s, so a read within that time returns the same (possibly garbage) value again.
const minThirdPartyConfirmationDelay = 2 * time.Second

// defaultModeRecheckDelay is the time after which a second read of an unexpected control mode is taken as a fresh
// driver update, if no readback delay was measured: drivers like it87 cache the register values for 1.5 s.
const defaultModeRecheckDelay = 1500 * time.Millisecond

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
	// confirmationOverwritten: a pending mismatch didn't persist, but fan2go wrote a PWM value in between, so it
	// can't tell whether the first read was a glitch or a third party change that the write undid
	confirmationOverwritten
	// confirmationConfirmed: a pending mismatch persisted, it is a third party change
	confirmationConfirmed
)

// pendingConfirmation is the state of a third party sanity check that confirms a mismatch with a second read
// before it reports it: a single garbage read (e.g. a BIOS and the kernel driver racing on the index/data
// registers of a Super I/O chip) must not be reported as a third party change.
// The confirming read happens on a later update (see due), so the update loop never waits for it.
//
// A mismatch that may make the fan run slower than fan2go wants (urgent) is restored at once, only its report
// waits for the confirmation: writing the expected value again after a read glitch is harmless, waiting is not.
// Any other mismatch is neither reported nor restored before it is confirmed.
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
	// sawExpected is true if a read showed the expected value again since the mismatch was found and since the
	// last write of fan2go
	sawExpected bool
	// urgent is true if the last read showed an unexpected value that may make the fan run slower than fan2go
	// wants: it is restored before the mismatch is confirmed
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

// holdsWrites returns true while a mismatch is pending that is not restored before it is confirmed (see urgent).
func (p *pendingConfirmation) holdsWrites() bool {
	return p.pending() && !p.urgent
}

// restoresNow returns true while a mismatch is pending whose last read must be restored at once (see urgent).
func (p *pendingConfirmation) restoresNow() bool {
	return p.pending() && p.urgent
}

// noteWrite records that fan2go wrote a value, if a mismatch is pending. A read of the expected value before the
// write doesn't count anymore: a lagging readback may show an older value of fan2go after the write.
func (p *pendingConfirmation) noteWrite() {
	if p.pending() {
		p.written = true
		p.sawExpected = false
	}
}

// clear drops a pending mismatch.
func (p *pendingConfirmation) clear() {
	*p = pendingConfirmation{}
}

// observe evaluates a read of the check at now: matches is true if it shows the expected value, urgent is true if
// it shows an unexpected value that may make the fan run slower than fan2go wants. A first mismatch becomes pending
// for delay. A read before that only resolves it if it confirms it (see pendingConfirmation), a read after that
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
	written := p.written
	p.clear()
	switch {
	case !matches:
		return confirmationConfirmed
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
}
