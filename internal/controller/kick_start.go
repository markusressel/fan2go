package controller

import (
	"fmt"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

// Kick start from standstill (see docs/development/fan-controller.md, "Kick start from standstill"):
// a fan needs more power to start than to keep spinning (static friction). Every time the update loop sets a target
// that should make a stopped fan spin (after a stopping target, or at the first update of a run), it supervises the
// start until the RPM readings show the fan spinning. If the fan stands still, it first sets a higher PWM value (the
// kick), hands the fan back to its target once it spins, and keeps watching for a short while. A kick that doesn't
// start the fan is raised (mode auto).

const (
	// kickStartStepDivisor: a kick that doesn't start the fan raises the kick PWM value of mode auto by
	// 1/kickStartStepDivisor of the full range (32 of 255)
	kickStartStepDivisor = 8
	// kickStartMarginDivisor: mode auto kicks at the breakaway PWM value measured by the analysis plus
	// 1/kickStartMarginDivisor of the full range (8 of 255), since starting can take more power on some days
	kickStartMarginDivisor = 32
	// kickStartFallbackDivisor: without a measured breakaway PWM value, mode auto kicks at startPwm plus
	// 1/kickStartFallbackDivisor of the range between startPwm and the highest kick PWM value (only after the target
	// didn't start the fan, see kickStartState.levelGuessed)
	kickStartFallbackDivisor = 4
	// kickStartStepDownAfter is the number of kicks in a row that started the fan at the first attempt after which
	// a kick PWM value raised at runtime is lowered by half a step again (never to a value that failed in this run)
	kickStartStepDownAfter = 5
	// kickStartJudgeReadings is the number of RPM readings in a row (taken after the fan could react) that must show
	// the fan spinning to end a kick, or standing still to count a start as failed
	kickStartJudgeReadings = 2
	// minKickStartTimeout is the shortest time after which a kick counts as failed
	minKickStartTimeout = 4 * time.Second
	// defaultTachInterval is the tach update interval if the analysis didn't measure it
	defaultTachInterval = time.Second
	// defaultSpinUpDelay is the time a fan needs from a write to a spinning RPM reading when it starts from
	// standstill, if the analysis didn't measure it
	defaultSpinUpDelay = 2 * time.Second
	// maxKickTimingValue caps the measured tach interval and spin-up delay (e.g. corrupt data)
	maxKickTimingValue = 10 * time.Second
	// defaultCoastDown is the time a fan takes to stop after a stopping write, if the analysis didn't measure it
	defaultCoastDown = 5 * time.Second
	// maxCoastDown caps the measured coast-down time
	maxCoastDown = 30 * time.Second
	// minSpinningRepeatWindow and maxSpinningRepeatWindow bound the time within which a reading other than 0 that
	// repeats the value of the last sample is the same sample (a value the driver caches, also a wrong one)
	minSpinningRepeatWindow = 2500 * time.Millisecond
	maxSpinningRepeatWindow = 5 * time.Second
	// kickStartGiveUpTimeouts: a kick that the RPM readings can't judge (e.g. reading the RPM keeps failing) ends
	// unjudged after this many kick timeouts, and the fan gets its target
	kickStartGiveUpTimeouts = 3
	// defaultTimedKickDuration is the time a kick of a fan whose RPM can't be checked is held, if
	// kickStart.duration isn't set (with a working RPM sensor, a kick is held until the fan spins, see
	// kickStartTimeout)
	defaultTimedKickDuration = 3 * time.Second
)

// kickPhase is the phase of the supervision of a start from standstill.
type kickPhase int

const (
	// kickPhaseNone: no start is supervised
	kickPhaseNone kickPhase = iota
	// kickPhaseKicking: the kick value is set, waiting for the fan to spin
	kickPhaseKicking
	// kickPhaseWatching: the target is set (after a start without a kick, or after a kick), watching that the fan
	// spins until the window ends
	kickPhaseWatching
)

// kickStartState is the state of the kick start of the fan. Only used by the update loop.
type kickStartState struct {
	// phase of the supervised start, and the time of the write that started it
	phase kickPhase
	since time.Time
	// until is the end of the window of kickPhaseWatching
	until time.Time
	// pending is the phase that starts once the write of this update succeeded (see kickStartAfterWrite), and
	// pendingLevel the kick value of a pending kick
	pending      kickPhase
	pendingLevel int
	// kicked is true once the current start got a kick, kickLevel is the value of the last kick
	kicked    bool
	kickLevel int
	// spun is true once the RPM readings showed the fan spinning at the last kick (it was handed to its target)
	spun bool
	// retried is true once the fan got its one extra kick in the current start because it stopped again at its
	// target after a kick had made it spin; pendingRetry marks the pending kick as that one
	retried      bool
	pendingRetry bool
	// attempt is the number of kicks that failed in the current start from standstill
	attempt int
	// level is the kick PWM value (pre-pwmMap) of mode auto, 0 until it was determined in this run; baseLevel is the
	// first value of the run, and levelSource describes where it comes from
	level       int
	baseLevel   int
	levelSource string
	levelLogged bool
	// levelGuessed is true if the kick PWM value of mode auto is the fallback: neither configured nor measured. A
	// start is then always watched at its target first, and the fan is kicked only if it doesn't start there.
	levelGuessed bool
	// failedLevel is the highest kick value that failed in this run (0: none): the step down never returns to it
	failedLevel int
	// successStreak counts the kicks in a row that started the fan at the first attempt
	successStreak int
	// disabled is set when even a kick at the highest PWM value didn't start the fan (mode auto): it isn't kicked
	// again by this controller (it survives an error restart, not a reload)
	disabled bool
	// cantKickLogged is set once it was logged that mode auto can't kick the fan (no working RPM sensor, no value)
	cantKickLogged bool
	// fixedTooLowLogged is set once it was logged that kickStart.pwm of mode fixed isn't above the target
	fixedTooLowLogged bool
	// targetTooLowLogged is set once it was warned that the fan stops at its target after a start
	targetTooLowLogged bool
	// tooLowTarget is the highest target (pre-pwmMap) at which the fan stopped again after two kicks had made it spin
	// in one start (0: none). Starts at this target or below aren't supervised for the rest of the run: kicks can't
	// keep the fan spinning there. A higher target (e.g. a raised minPwm) is supervised again.
	tooLowTarget int
}

// rpmSample is a new reading of the RPM monitor (see recordRpmSample). Immutable once stored.
type rpmSample struct {
	// seq numbers the samples of a Run, from 1
	seq uint64
	rpm int
	// at is the time the value was first read
	at       time.Time
	spinning bool
	// streak is the number of samples in a row, up to this one, that show the same state (spinning or standing
	// still); prevAt is the time of the sample before this one in the streak (zero if streak is 1)
	streak int
	prevAt time.Time
}

// recordRpmSample stores a successful RPM reading of the RPM monitor as a new sample. A reading other than 0 that
// repeats the value of the last sample within spinningRepeatWindow is the same sample: a driver that updates the RPM
// value only every tach interval reports a value again, also a wrong one, which must not count twice (the value of a
// spinning fan changes from one tach update to the next). Readings of 0 are always new samples: a stopped fan reports
// 0 every time, and skipping them would delay a kick.
func (f *DefaultFanController) recordRpmSample(rpm int, now time.Time) {
	prev := f.rpmSample.Load()
	spinning := fans.IsRpmLikelySpinning(float64(rpm))
	if prev != nil && rpm != 0 && rpm == prev.rpm && now.Sub(prev.at) < f.spinningRepeatWindow() {
		return
	}
	sample := &rpmSample{seq: 1, rpm: rpm, at: now, spinning: spinning, streak: 1}
	if prev != nil {
		sample.seq = prev.seq + 1
		if prev.spinning == sample.spinning {
			sample.streak = prev.streak + 1
			sample.prevAt = prev.at
		}
	}
	f.rpmSample.Store(sample)
}

// spinningRepeatWindow returns the time within which a reading other than 0 with the value of the last sample is the
// same sample: 3/4 of the measured tach interval, within [minSpinningRepeatWindow, maxSpinningRepeatWindow] (a
// driver may cache a value longer than its tach interval, e.g. data without a measured interval).
func (f *DefaultFanController) spinningRepeatWindow() time.Duration {
	return spinningRepeatWindowFor(f.tachInterval)
}

// spinningRepeatWindowFor returns the spinningRepeatWindow for a tach interval, see
// DefaultFanController.spinningRepeatWindow.
func spinningRepeatWindowFor(tachInterval time.Duration) time.Duration {
	return util.Coerce(tachInterval*3/4, minSpinningRepeatWindow, maxSpinningRepeatWindow)
}

// kickStartReadings returns whether the last kickStartJudgeReadings (2) samples of the RPM monitor, all taken at or
// after judgeFrom, show the fan spinning or standing still. Both are false if they don't agree, are older, or
// reading the RPM fails.
func (f *DefaultFanController) kickStartReadings(judgeFrom time.Time) (spinning bool, standstill bool) {
	sample := f.rpmSample.Load()
	if sample == nil || f.rpmReadFailing.Load() || sample.streak < kickStartJudgeReadings || sample.prevAt.Before(judgeFrom) {
		return false, false
	}
	return sample.spinning, !sample.spinning
}

// kickStartStandstillAfterResponse returns true if the RPM samples show that the fan didn't start within the
// response delay after the write of the current phase: the last sample, taken after the response delay, and the one
// before, taken after the readback and spin-up delay (it may be one tach update old), show it standing still.
func (f *DefaultFanController) kickStartStandstillAfterResponse() bool {
	sample := f.rpmSample.Load()
	_, standstill := f.kickStartReadings(f.kick.since.Add(f.kickStartResponseDelay() - f.kickStartTachInterval()))
	return standstill && !sample.at.Before(f.kick.since.Add(f.kickStartResponseDelay()))
}

// kickStart decides how the fan starts from standstill in this update. It returns the target to set instead of
// speedTarget (pre-pwmMap) and true while the fan is kicked, and false if speedTarget is to be set as usual (also
// while a start is watched). UpdateFanSpeed calls kickStartAfterWrite after the write.
func (f *DefaultFanController) kickStart(speedTarget int) (target int, kicking bool) {
	config := f.fan.GetConfig().GetKickStart()
	f.kick.pending = kickPhaseNone
	if config.Mode == configuration.KickStartOff {
		f.abortKickStart()
		return 0, false
	}
	now := f.getClock().Now()
	if !f.targetSpinsFan(speedTarget) {
		// the fan is supposed to stop: nothing to supervise
		if f.kick.phase != kickPhaseNone {
			f.finishKickStart(now)
		}
		return 0, false
	}
	transition := f.lastTarget == nil || !f.targetSpinsFan(*f.lastTarget)

	if !f.kickStartCanCheckRpm() {
		return f.timedKickStart(config, speedTarget, transition, now)
	}
	switch f.kick.phase {
	case kickPhaseKicking:
		return f.superviseKick(config, speedTarget, now)
	case kickPhaseWatching:
		return f.superviseStart(config, speedTarget, now)
	}
	if !transition || f.kick.disabled {
		return 0, false
	}
	if f.kick.tooLowTarget > 0 && speedTarget <= f.kick.tooLowTarget {
		ui.Debug("Fan %s: its target %d doesn't keep it spinning after a kick (see the warning above), no kick start",
			f.fan.GetId(), speedTarget)
		return 0, false
	}
	return f.beginStartSupervision(config, speedTarget)
}

// beginStartSupervision starts the supervision of a start from standstill: a kick right away if a fresh RPM reading
// shows the fan standing still and the kick value is above the target and configured or measured, else the target,
// watched for a while (the reading may be stale or show a coasting fan, or the target may not be enough to start the
// fan). A guessed kick value (see kickStartState.levelGuessed) is only used once the target didn't start the fan.
func (f *DefaultFanController) beginStartSupervision(config configuration.KickStartConfig, speedTarget int) (int, bool) {
	f.kick.kicked = false
	f.kick.kickLevel = 0
	f.kick.attempt = 0
	f.kick.spun = false
	f.kick.retried = false
	// a single reading can be wrong (e.g. another program accesses the chip at the same time): kick right away only
	// if a fresh reading and the last kickStartJudgeReadings samples of the RPM monitor all show the fan standing
	// still. Otherwise the watch decides.
	standstill := false
	if rpm, err := f.fan.GetRpm(); err == nil {
		_, monitorStandstill := f.kickStartReadings(time.Time{})
		standstill = !fans.IsRpmLikelySpinning(float64(rpm)) && monitorStandstill
	} else {
		ui.Debug("Fan %s: can't read its RPM to check for standstill, watching its start: %v", f.fan.GetId(), err)
	}
	if level := f.kickStartLevel(config); standstill && level > speedTarget && !f.kick.levelGuessed {
		f.kick.pending = kickPhaseKicking
		f.kick.pendingLevel = level
		return level, true
	}
	f.kick.pending = kickPhaseWatching
	return 0, false
}

// superviseKick handles an update while the fan is kicked: it hands the fan back to its target once
// kickStartJudgeReadings samples showed it spinning, and counts the kick as failed once, after kickStartTimeout, the
// samples show the fan standing still. A kick that the samples can't judge (e.g. reading the RPM keeps failing) ends
// unjudged after kickStartGiveUpTimeouts timeouts: the fan gets its target, like a fan without an RPM sensor.
func (f *DefaultFanController) superviseKick(config configuration.KickStartConfig, speedTarget int, now time.Time) (int, bool) {
	spinning, standstill := f.kickStartReadings(f.kick.since.Add(f.readbackDelay))
	if spinning {
		ui.Debug("Fan %s: started from standstill with a kick at PWM %d, setting its target %d", f.fan.GetId(),
			f.kick.kickLevel, speedTarget)
		f.kick.spun = true
		// the target may not keep the fan spinning: watch it for a while
		f.kick.pending = kickPhaseWatching
		return 0, false
	}
	timeout := f.kickStartTimeout()
	elapsed := now.Sub(f.kick.since)
	if standstill && elapsed >= timeout {
		f.kickStartFailed(f.kick.kickLevel, timeout)
		f.kick.since = now
		return f.escalateKickStart(config, speedTarget, now)
	}
	if elapsed >= kickStartGiveUpTimeouts*timeout {
		ui.Info("Fan %s: the RPM readings can't show whether the kick at PWM %d started the fan (reading the RPM "+
			"fails, or the readings disagree), setting its target %d", f.fan.GetId(), f.kick.kickLevel, speedTarget)
		f.finishKickStart(now)
		return 0, false
	}
	return max(f.kick.kickLevel, speedTarget), true
}

// superviseStart handles an update while a start is watched (after a start without a kick, or after a kick made the
// fan spin). If kickStartJudgeReadings samples, taken after the fan could react, show the fan standing still:
//   - without a kick yet, the start failed: the fan is kicked;
//   - after a kick made the fan spin, the kick worked, but the target doesn't keep the fan spinning (it wasn't up to
//     speed, or the target is below the PWM value that keeps the fan spinning): see retryAfterStopAtTarget.
//
// The start succeeded once kickStartJudgeReadings samples, taken after the coast-down allowance, show the fan
// spinning: a fan that stops slowly is still seen spinning before. Without a verdict, the supervision ends unjudged
// at the end of the window.
func (f *DefaultFanController) superviseStart(config configuration.KickStartConfig, speedTarget int, now time.Time) (int, bool) {
	if f.kickStartStandstillAfterResponse() {
		f.kick.since = now
		if !f.kick.kicked {
			ui.Debug("Fan %s doesn't spin at its target %d after a start from standstill", f.fan.GetId(), speedTarget)
			return f.escalateKickStart(config, speedTarget, now)
		}
		return f.retryAfterStopAtTarget(config, speedTarget, now)
	}
	spinning, _ := f.kickStartReadings(f.kick.since.Add(f.kickStartCoastAllowance() + f.kickStartResponseDelay()))
	if spinning {
		if f.kick.kicked {
			if f.kick.retried && config.Mode == configuration.KickStartAuto && f.kick.kickLevel > f.kick.level {
				ui.Info("Fan %s keeps spinning at its target only after a kick at PWM %d, kicking it at PWM %d from now on",
					f.fan.GetId(), f.kick.kickLevel, f.kick.kickLevel)
				f.kick.level = f.kick.kickLevel
			}
			f.kickStartSucceeded(config, f.kick.kickLevel)
		}
		f.finishKickStart(now)
		return 0, false
	}
	if !now.Before(f.kick.until) {
		ui.Debug("Fan %s: the RPM readings didn't confirm the start from standstill, ending its supervision", f.fan.GetId())
		f.finishKickStart(now)
	}
	return 0, false
}

// retryAfterStopAtTarget handles a fan that stopped at its target after a kick had made it spin. That is not a
// failed kick, and doesn't raise the kick value by itself: the fan is kicked once more in this start, one step higher
// (mode auto; adopted for later starts only if the fan then keeps spinning at its target). If it stops again, the
// target is below the PWM value that keeps the fan spinning: the start ends with a warning (once per run), and starts
// at this target or below aren't supervised again in this run (see tooLowTarget).
func (f *DefaultFanController) retryAfterStopAtTarget(config configuration.KickStartConfig, speedTarget int, now time.Time) (int, bool) {
	fanId := f.fan.GetId()
	if f.kick.retried {
		f.kick.tooLowTarget = max(f.kick.tooLowTarget, speedTarget)
		if !f.kick.targetTooLowLogged {
			f.kick.targetTooLowLogged = true
			advice := "Raise minPwm, or set neverStop: true"
			if f.fan.ShouldNeverStop() {
				advice = "Raise minPwm: until then, fan2go raises the minimum PWM value of this fan (neverStop) by 1 " +
					"at a time while it doesn't spin"
			}
			ui.Warning("Fan %s stops at its target PWM %d after a start from standstill, although a kick at PWM %d "+
				"made it spin: the target is below the PWM value that keeps the fan spinning. fan2go doesn't kick it "+
				"at this target again until its config is reloaded or fan2go is restarted. %s", fanId, speedTarget,
				f.kick.kickLevel, advice)
		} else {
			ui.Debug("Fan %s stopped again at its target %d after a kick at PWM %d", fanId, speedTarget, f.kick.kickLevel)
		}
		f.finishKickStart(now)
		return 0, false
	}
	level := f.kick.kickLevel
	if config.Mode == configuration.KickStartAuto {
		level = f.nextKickStartLevel(level)
	}
	level = max(level, speedTarget)
	ui.Info("Fan %s stopped again at its target %d after a kick at PWM %d made it spin, kicking it once more at PWM %d",
		fanId, speedTarget, f.kick.kickLevel, level)
	f.kick.retried = true
	f.kick.attempt++
	f.kick.pending = kickPhaseKicking
	f.kick.pendingLevel = level
	f.kick.pendingRetry = true
	return level, true
}

// escalateKickStart kicks the fan (again) after a failed start: at the kick value if there was no kick yet and it is
// above the target, else (mode auto) one step above the last kick or the target, up to fans.FailSafeMaxPwm. If that
// isn't possible, it gives up: mode auto doesn't kick the fan again.
func (f *DefaultFanController) escalateKickStart(config configuration.KickStartConfig, speedTarget int, now time.Time) (int, bool) {
	fanId := f.fan.GetId()
	current := speedTarget
	if f.kick.kicked {
		current = max(f.kick.kickLevel, speedTarget)
	} else if level := f.kickStartLevel(config); level > speedTarget {
		f.kick.pending = kickPhaseKicking
		f.kick.pendingLevel = level
		return level, true
	}
	if config.Mode == configuration.KickStartFixed {
		if !f.kick.kicked {
			if !f.kick.fixedTooLowLogged {
				f.kick.fixedTooLowLogged = true
				ui.Warning("Fan %s doesn't start from standstill at its target %d, and kickStart.pwm (%d) isn't above it. "+
					"Raise kickStart.pwm", fanId, speedTarget, f.kickStartLevel(config))
			}
		} else {
			ui.Warning("Fan %s didn't start from standstill with a kick at PWM %d (kickStart.pwm). Raise kickStart.pwm, "+
				"or use kickStart.mode: auto", fanId, f.kick.kickLevel)
		}
		f.finishKickStart(now)
		return 0, false
	}
	next := f.nextKickStartLevel(current)
	if next <= current {
		f.kick.disabled = true
		ui.Warning("Fan %s didn't start from standstill, even with a kick at PWM %d (the highest kick). fan2go doesn't "+
			"kick it again until its config is reloaded or fan2go is restarted. Check the fan and its tach signal, or set "+
			"kickStart.mode: off for this fan", fanId, current)
		f.finishKickStart(now)
		return 0, false
	}
	if f.kick.kicked {
		ui.Info("Fan %s didn't start from standstill with a kick at PWM %d, kicking it at PWM %d", fanId, f.kick.kickLevel, next)
	} else {
		ui.Info("Fan %s didn't start from standstill at its target %d, kicking it at PWM %d", fanId, speedTarget, next)
	}
	f.kick.attempt++
	f.kick.pending = kickPhaseKicking
	f.kick.pendingLevel = next
	return next, true
}

// timedKickStart handles a fan whose RPM can't be checked: on a start from standstill (standstill is assumed), it
// is kicked at an explicitly configured value (kickStart.pwm, or a startPwm above minPwm) for kickStart.duration
// (the only use of kickStart.duration).
func (f *DefaultFanController) timedKickStart(config configuration.KickStartConfig, speedTarget int, transition bool, now time.Time) (int, bool) {
	if f.kick.phase == kickPhaseKicking {
		hold := config.Duration.Duration()
		if hold <= 0 {
			hold = defaultTimedKickDuration
		}
		hold = max(hold, configuration.MinKickStartDuration.Duration())
		if now.Sub(f.kick.since) >= hold {
			f.finishKickStart(now)
			return 0, false
		}
		return max(f.kick.kickLevel, speedTarget), true
	}
	if f.kick.phase != kickPhaseNone {
		// e.g. the RPM sensor was seen working before: end what it started
		f.finishKickStart(now)
	}
	if !transition {
		return 0, false
	}
	level, ok := f.explicitKickStartLevel(config)
	if !ok {
		// a configured startPwm at or below minPwm needs no kick: the target is already at least startPwm
		startPwm := f.fan.GetConfig().StartPwm
		startPwmIsFloor := startPwm != nil && *startPwm <= f.fan.GetMinPwm()
		if !f.kick.cantKickLogged && !startPwmIsFloor {
			f.kick.cantKickLogged = true
			ui.Info("Fan %s: kickStart.mode: auto can't kick this fan from standstill: its RPM sensor is missing or "+
				"hasn't been seen working. Set kickStart.pwm, or kickStart.mode: fixed with kickStart.pwm, to kick it", f.fan.GetId())
		}
		return 0, false
	}
	if level <= speedTarget {
		return 0, false
	}
	f.kick.kicked = false
	f.kick.pending = kickPhaseKicking
	f.kick.pendingLevel = level
	return level, true
}

// kickStartAfterWrite starts the phase kickStart decided on for this update, if the write succeeded. A failed write
// changes nothing: the next update decides again.
func (f *DefaultFanController) kickStartAfterWrite(written bool) {
	pending := f.kick.pending
	retry := f.kick.pendingRetry
	f.kick.pending = kickPhaseNone
	f.kick.pendingRetry = false
	if pending == kickPhaseNone || !written {
		if retry {
			f.kick.retried = false
			f.kick.attempt--
		}
		return
	}
	now := f.getClock().Now()
	f.kick.phase = pending
	f.kick.since = now
	switch pending {
	case kickPhaseWatching:
		f.kick.until = now.Add(f.kickStartCoastAllowance() + 2*f.kickStartWatchWindow())
	case kickPhaseKicking:
		level := f.kick.pendingLevel
		f.kick.kicked = true
		f.kick.kickLevel = level
		f.kick.spun = false
		// the extra kick after a stop at the target is only adopted if it keeps the fan spinning (superviseStart)
		if !retry && f.fan.GetConfig().GetKickStart().Mode == configuration.KickStartAuto && level > f.kick.level {
			// remembered for the next starts in this run
			f.kick.level = level
		}
		if !f.kick.levelLogged && f.kick.levelSource != "" {
			f.kick.levelLogged = true
			ui.Info("Fan %s: kicking the fan from standstill, at PWM %d first (%s)", f.fan.GetId(), f.kick.baseLevel, f.kick.levelSource)
		}
		f.statsMutex.Lock()
		f.stats.KickStartCount += 1
		f.stats.KickStartPwm = level
		f.statsMutex.Unlock()
		ui.Debug("Fan %s: kicking the fan from standstill at PWM %d", f.fan.GetId(), level)
	}
}

// kickStartSupervising returns true while a start from standstill is supervised (or starts with this update).
func (f *DefaultFanController) kickStartSupervising() bool {
	return f.kick.phase != kickPhaseNone || f.kick.pending != kickPhaseNone
}

// finishKickStart ends the supervision: the stall checks give the fan their full reaction period from now on.
func (f *DefaultFanController) finishKickStart(now time.Time) {
	f.kick.phase = kickPhaseNone
	f.kick.pending = kickPhaseNone
	f.kick.pendingRetry = false
	f.kick.attempt = 0
	f.restartStallReactionPeriod()
	f.pwmFloorSetAt = now
}

// abortKickStart ends the supervision without judging it, e.g. when the curve fails or kickStart is off.
func (f *DefaultFanController) abortKickStart() {
	f.kick.phase = kickPhaseNone
	f.kick.pending = kickPhaseNone
	f.kick.pendingRetry = false
	f.kick.attempt = 0
}

// kickStartFailed records a kick that didn't start the fan.
func (f *DefaultFanController) kickStartFailed(level int, after time.Duration) {
	ui.Debug("Fan %s: the kick at PWM %d didn't start the fan (after %s)", f.fan.GetId(), level, after.Round(time.Millisecond))
	f.statsMutex.Lock()
	f.stats.FailedKickStartCount += 1
	f.statsMutex.Unlock()
	f.kick.successStreak = 0
	f.kick.failedLevel = max(f.kick.failedLevel, level)
}

// kickStartSucceeded records a kick that started the fan, and lowers a kick PWM value of mode auto that was raised
// at runtime again after kickStartStepDownAfter kicks in a row that started the fan at the first attempt. It never
// lowers it below the first value of the run, and never to (or within half a step above) a value that failed in
// this run.
func (f *DefaultFanController) kickStartSucceeded(config configuration.KickStartConfig, level int) {
	if config.Mode != configuration.KickStartAuto || f.kick.attempt > 0 || level <= f.kick.baseLevel {
		f.kick.successStreak = 0
		return
	}
	f.kick.successStreak++
	if f.kick.successStreak < kickStartStepDownAfter {
		return
	}
	f.kick.successStreak = 0
	halfStep := f.kickStartStep() / 2
	lowered := max(f.kick.baseLevel, level-halfStep)
	if f.kick.failedLevel > 0 {
		// keep half a step of distance to a value that failed: a value just above it would fail again sooner or later
		lowered = max(lowered, f.kick.failedLevel+halfStep)
	}
	if lowered >= level {
		return
	}
	ui.Info("Fan %s started from standstill with a kick at PWM %d %d times in a row, kicking it at PWM %d from now on",
		f.fan.GetId(), level, kickStartStepDownAfter, lowered)
	f.kick.level = lowered
}

// kickStartCanCheckRpm returns true if the RPM of the fan shows whether it stands still and whether a kick started
// it: the fan has an RPM sensor, and it has been seen working (a measured RPM curve with a spinning point, or a
// spinning fan in this run, see tachIsCredible).
func (f *DefaultFanController) kickStartCanCheckRpm() bool {
	return f.fan.Supports(fans.FeatureRpmSensor) && f.tachIsCredible()
}

// targetSpinsFan returns true if the given target (pre-pwmMap) should make the fan spin: it is above 0 and the
// pwmMap doesn't map it to 0.
func (f *DefaultFanController) targetSpinsFan(target int) bool {
	return target > 0 && f.applyPwmMapToTarget(target) > 0
}

// explicitKickStartLevel returns the kick value configured for the fan, and false if there is none:
// kickStart.pwm, or (mode auto) a configured startPwm above the minPwm the target is scaled to (GetMinPwm:
// configured, else derived; without a configured minPwm it is the configured startPwm, so that one doesn't kick).
func (f *DefaultFanController) explicitKickStartLevel(config configuration.KickStartConfig) (int, bool) {
	highest := fans.FailSafeMaxPwm(f.fan)
	if config.Pwm != nil {
		return util.Coerce(*config.Pwm, 1, highest), true
	}
	if startPwm := f.fan.GetConfig().StartPwm; config.Mode == configuration.KickStartAuto && startPwm != nil &&
		*startPwm > f.fan.GetMinPwm() {
		return util.Coerce(*startPwm, 1, highest), true
	}
	return 0, false
}

// kickStartLevel returns the PWM value (pre-pwmMap) of the next kick: kickStart.pwm for mode fixed, the current
// level for mode auto (determined by kickStartBaseLevel at the first use in a run).
func (f *DefaultFanController) kickStartLevel(config configuration.KickStartConfig) int {
	highest := fans.FailSafeMaxPwm(f.fan)
	if config.Mode == configuration.KickStartFixed && config.Pwm != nil {
		return util.Coerce(*config.Pwm, 1, highest)
	}
	if f.kick.level == 0 {
		level, source, guessed := f.kickStartBaseLevel(config, highest)
		f.kick.baseLevel = level
		f.kick.level = level
		f.kick.levelSource = source
		f.kick.levelGuessed = guessed
	}
	return f.kick.level
}

// kickStartBaseLevel returns the first kick PWM value (pre-pwmMap) of mode auto, at most highest, and where it
// comes from: kickStart.pwm, else a configured startPwm above minPwm (see explicitKickStartLevel: one at or below
// minPwm can't be a kick, the target is at least minPwm), else the breakaway PWM value measured by the analysis plus
// a margin, else startPwm plus a quarter of the range up to highest. guessed is true for the last one.
func (f *DefaultFanController) kickStartBaseLevel(config configuration.KickStartConfig, highest int) (level int, source string, guessed bool) {
	if explicit, ok := f.explicitKickStartLevel(config); ok {
		level = explicit
		source = "kickStart.pwm"
		if config.Pwm == nil {
			source = "the configured startPwm"
		}
	} else if f.breakawayPwm != nil {
		margin := ceilDiv(fans.FullRangeMaxPwm(f.fan), kickStartMarginDivisor)
		level = *f.breakawayPwm + margin
		source = fmt.Sprintf("the breakaway PWM value %d measured by the fan analysis plus a margin of %d",
			*f.breakawayPwm, margin)
	} else {
		derivedStartPwm := f.fan.GetStartPwm()
		level = derivedStartPwm + max(0, highest-derivedStartPwm)/kickStartFallbackDivisor
		guessed = true
		source = fmt.Sprintf("startPwm %d plus a quarter of the range up to %d, after its target didn't start it",
			derivedStartPwm, highest)
		if config := f.fan.GetConfig(); config.HwMon != nil || config.Nvidia != nil {
			source += fmt.Sprintf(": the breakaway PWM value wasn't measured, run 'fan2go fan --id %s init' to "+
				"measure it", f.fan.GetId())
		}
	}
	return util.Coerce(level, 1, highest), source, guessed
}

// kickStartStep returns the step by which a failed kick raises the kick PWM value of mode auto.
func (f *DefaultFanController) kickStartStep() int {
	return ceilDiv(fans.FullRangeMaxPwm(f.fan), kickStartStepDivisor)
}

// nextKickStartLevel returns the kick PWM value one step above level, at least the next value that the pwmMap maps
// to another raw value, at most FailSafeMaxPwm. Returns level if it is the highest already.
func (f *DefaultFanController) nextKickStartLevel(level int) int {
	highest := fans.FailSafeMaxPwm(f.fan)
	if level >= highest {
		return level
	}
	next := min(level+f.kickStartStep(), highest)
	for next < highest && f.applyPwmMapToTarget(next) == f.applyPwmMapToTarget(level) {
		next++
	}
	return next
}

// kickStartTachInterval returns the time between two RPM readings that can show a new value: the tach update
// interval measured by the analysis (defaultTachInterval if unknown), at least rpmPollingRate.
func (f *DefaultFanController) kickStartTachInterval() time.Duration {
	interval := f.tachInterval
	if interval <= 0 {
		interval = defaultTachInterval
	}
	return max(interval, configuration.CurrentConfig.RpmPollingRate)
}

// kickStartResponseDelay returns the time after a write until an RPM reading can show whether the fan started:
// readback delay + spin-up delay (measured, else defaultSpinUpDelay) + one tach interval.
func (f *DefaultFanController) kickStartResponseDelay() time.Duration {
	spinUp := f.spinUpDelay
	if spinUp <= 0 {
		spinUp = defaultSpinUpDelay
	}
	return f.readbackDelay + spinUp + f.kickStartTachInterval()
}

// kickStartWatchWindow returns how long a start is watched after the target was set: the response delay plus
// kickStartJudgeReadings tach intervals.
func (f *DefaultFanController) kickStartWatchWindow() time.Duration {
	return f.kickStartResponseDelay() + kickStartJudgeReadings*f.kickStartTachInterval()
}

// kickStartCoastAllowance returns the time a fan that stops may still be seen spinning: the coast-down time measured
// by the analysis (defaultCoastDown if unknown).
func (f *DefaultFanController) kickStartCoastAllowance() time.Duration {
	if f.coastDown > 0 {
		return f.coastDown
	}
	return defaultCoastDown
}

// kickStartTimeout returns the time after which a kick that didn't start the fan counts as failed: the watch window,
// at least minKickStartTimeout. kickStart.duration doesn't change it: it is the hold time of a kick of a fan whose RPM
// can't be checked (see timedKickStart).
func (f *DefaultFanController) kickStartTimeout() time.Duration {
	return max(f.kickStartWatchWindow(), minKickStartTimeout)
}

// loadKickStartInfo loads the breakaway PWM value, the tach interval, the spin-up delay and the coast-down time measured by the analysis
// of the fan (see persistence.FanAnalysisInfo). Values that weren't measured (e.g. data saved by an older version)
// or can't be read are unknown, and the kick start uses its defaults.
func (f *DefaultFanController) loadKickStartInfo() {
	fan := f.fan
	f.breakawayPwm = nil
	f.tachInterval = 0
	f.spinUpDelay = 0
	f.coastDown = 0
	if config := fan.GetConfig(); config.HwMon == nil && config.Nvidia == nil {
		return
	}
	info, err := f.persistence.LoadFanAnalysisInfo(fan.GetId())
	if err != nil {
		if !persistence.IsMissingOrCorrupt(err) {
			ui.Warning("Fan %s: unable to load the measured breakaway PWM value: %v", fan.GetId(), err)
		}
		return
	}
	if info.BreakawayPwm != nil {
		breakaway := util.Coerce(*info.BreakawayPwm, fans.MinPwmValue, fans.MaxPwmValue)
		f.breakawayPwm = &breakaway
	}
	f.tachInterval = loadKickTiming(fan.GetId(), "tach interval", info.TachIntervalMillis, maxKickTimingValue)
	f.spinUpDelay = loadKickTiming(fan.GetId(), "spin-up delay", info.SpinUpMillis, maxKickTimingValue)
	f.coastDown = loadKickTiming(fan.GetId(), "coast-down time", info.CoastDownMillis, maxCoastDown)
	breakaway := "unknown"
	if f.breakawayPwm != nil {
		breakaway = fmt.Sprint(*f.breakawayPwm)
	}
	ui.Debug("Fan %s: measured kick start data: breakaway PWM %s, tach interval %s, spin-up delay %s, coast-down %s",
		fan.GetId(), breakaway, f.tachInterval, f.spinUpDelay, f.coastDown)
}

// loadKickTiming returns a saved kick start time value (0: not measured), at most limit. A value above the limit is
// logged at INFO: the kick start uses the limit then.
func loadKickTiming(fanId string, name string, millis *int64, limit time.Duration) time.Duration {
	if millis == nil {
		return 0
	}
	value := time.Duration(*millis) * time.Millisecond
	if value > limit {
		ui.Info("Fan %s: the measured %s (%s) is above %s, using %s", fanId, name, value, limit, limit)
	}
	return util.Coerce(value, 0, limit)
}

// durationMillis returns the given duration in milliseconds (rounded up), nil if it is nil.
func durationMillis(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	millis := d.Milliseconds()
	if time.Duration(millis)*time.Millisecond < *d {
		millis++
	}
	return &millis
}

func ceilDiv(a int, b int) int {
	return (a + b - 1) / b
}
