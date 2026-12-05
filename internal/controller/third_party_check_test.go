package controller

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// glitchTestCacheFor is the time the glitchTestFan caches its readings, like the it87 driver
const glitchTestCacheFor = 1500 * time.Millisecond

// glitchTestFan is a MockFan whose PWM readings are cached like by the it87 driver (glitchTestCacheFor), and whose
// next driver updates can return garbage (pwmGlitches) instead of the real value. Its control mode reads return
// modeGlitches first. It records the PWM and control mode writes. Only for single goroutine tests.
type glitchTestFan struct {
	MockFan
	clock util.Clock

	// values returned by the next driver updates of the PWM value instead of the real one
	pwmGlitches []int
	// noCache makes every PWM read a driver update, like a driver that doesn't cache its readings
	noCache     bool
	cacheValid  bool
	cachedPwm   int
	refreshedAt time.Time

	// lagReads makes every PWM read return the real value of the read before (a readback that lags one read)
	lagReads bool
	lagged   int
	// pwmReadErr is returned by every PWM read, if set
	pwmReadErr error
	// readOffset is added to every PWM read (e.g. -2: an outdated setPwmToGetPwmMap, or firmware that caps the value)
	readOffset int
	// readOffsets are added to the PWM reads in turn, if set (a readback that jitters)
	readOffsets []int
	reads       int
	// settleRate makes the readback move towards the real value at this rate (per second), if > 0
	settleRate float64
	settled    float64
	settledAt  time.Time

	// values returned by the next control mode reads instead of the real one
	modeGlitches []fans.ControlMode
	// modeReadErr is returned by every control mode read, modeWriteErr by every control mode write, if set
	modeReadErr  error
	modeWriteErr error
	// modeWriteSetsPwm is the PWM value a control mode write sets too, if set (like nvidia sets its startPwm)
	modeWriteSetsPwm *int

	// pwmWritesNeedManualMode makes PWM writes fail with EBUSY while the fan isn't in manual PWM mode (like it87 in
	// automatic mode)
	pwmWritesNeedManualMode bool
	// modeCheckThrottle is the throttleDuration of the fanModeChangedByThirdParty check
	modeCheckThrottle time.Duration

	writes     []int
	modeWrites []fans.ControlMode
}

func (fan *glitchTestFan) GetConfig() configuration.FanConfig {
	config := fan.MockFan.GetConfig()
	config.SanityCheck.FanModeChangedByThirdParty.ThrottleDuration = fan.modeCheckThrottle
	return config
}

func (fan *glitchTestFan) GetPwm() (int, error) {
	if fan.pwmReadErr != nil {
		return 0, fan.pwmReadErr
	}
	if fan.lagReads {
		value := fan.lagged
		fan.lagged, _ = fan.MockFan.GetPwm()
		return value, nil
	}
	if len(fan.readOffsets) > 0 {
		real, _ := fan.MockFan.GetPwm()
		offset := fan.readOffsets[fan.reads%len(fan.readOffsets)]
		fan.reads++
		return real + offset, nil
	}
	if fan.settleRate > 0 {
		now := fan.clock.Now()
		real, _ := fan.MockFan.GetPwm()
		step := fan.settleRate * now.Sub(fan.settledAt).Seconds()
		if float64(real) > fan.settled {
			fan.settled = math.Min(float64(real), fan.settled+step)
		} else {
			fan.settled = math.Max(float64(real), fan.settled-step)
		}
		fan.settledAt = now
		if len(fan.pwmGlitches) > 0 {
			glitch := fan.pwmGlitches[0]
			fan.pwmGlitches = fan.pwmGlitches[1:]
			return glitch, nil
		}
		return int(fan.settled), nil
	}
	if fan.readOffset != 0 {
		real, _ := fan.MockFan.GetPwm()
		return real + fan.readOffset, nil
	}
	now := fan.clock.Now()
	if fan.noCache || !fan.cacheValid || now.Sub(fan.refreshedAt) >= glitchTestCacheFor {
		if len(fan.pwmGlitches) > 0 {
			fan.cachedPwm = fan.pwmGlitches[0]
			fan.pwmGlitches = fan.pwmGlitches[1:]
		} else {
			fan.cachedPwm, _ = fan.MockFan.GetPwm()
		}
		fan.refreshedAt = now
		fan.cacheValid = true
	}
	return fan.cachedPwm, nil
}

func (fan *glitchTestFan) SetPwm(pwm int) error {
	if fan.pwmWritesNeedManualMode && fan.ControlMode != fans.ControlModePWM {
		return fmt.Errorf("write /sys/class/hwmon/hwmon3/pwm1: %w", syscall.EBUSY)
	}
	fan.writes = append(fan.writes, pwm)
	// the driver updates its cache on a write
	fan.cacheValid = false
	return fan.MockFan.SetPwm(pwm)
}

func (fan *glitchTestFan) GetControlMode() (fans.ControlMode, error) {
	if fan.modeReadErr != nil {
		return 0, fan.modeReadErr
	}
	if len(fan.modeGlitches) > 0 {
		mode := fan.modeGlitches[0]
		fan.modeGlitches = fan.modeGlitches[1:]
		return mode, nil
	}
	return fan.MockFan.GetControlMode()
}

func (fan *glitchTestFan) SetControlMode(value fans.ControlMode) error {
	fan.modeWrites = append(fan.modeWrites, value)
	if fan.modeWriteErr != nil {
		return fan.modeWriteErr
	}
	if fan.modeWriteSetsPwm != nil {
		fan.setThirdPartyPwm(*fan.modeWriteSetsPwm)
	}
	return fan.MockFan.SetControlMode(value)
}

// setThirdPartyPwm sets the PWM value of the fan like a third party would (no write recorded)
func (fan *glitchTestFan) setThirdPartyPwm(pwm int) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.PWM = pwm
}

type glitchTest struct {
	fan        *glitchTestFan
	controller *DefaultFanController
	clock      *util.FakeClock
	curveValue *float64
}

// newGlitchTest returns a controller (identity pwmMap, unscaled curve values) that set its glitchTestFan to 100,
// with a fake clock.
func newGlitchTest(t *testing.T) *glitchTest {
	t.Helper()
	clock := util.NewFakeClock(time.Unix(1000, 0))
	fan := &glitchTestFan{
		MockFan: MockFan{
			ID:                     "fan",
			ControlMode:            fans.ControlModePWM,
			MaxPWM:                 255,
			useUnscaledCurveValues: true,
			sanityCheckFanModeChangedByThirdPartyEnabled: true,
		},
		clock: clock,
	}
	curveValue := 100.0
	controller := newIdentityMappedController(fan, 0)
	controller.curve = MockCurve{ID: "curve", Value: &curveValue}
	controller.SetClock(clock)
	g := &glitchTest{fan: fan, controller: controller, clock: clock, curveValue: &curveValue}
	g.update(t)
	require.Equal(t, []int{100}, fan.writes)
	// the readback of the write has settled
	clock.Advance(2 * time.Second)
	return g
}

// update runs one update of the controller, and returns what it logged. The update must not wait on the
// (fake) clock: it would never return.
func (g *glitchTest) update(t *testing.T) string {
	t.Helper()
	return captureLog(t, func() {
		require.NoError(t, g.controller.UpdateFanSpeed())
	})
}

// updateEvery runs n updates, one every interval, and returns what they logged.
func (g *glitchTest) updateEvery(t *testing.T, interval time.Duration, n int) string {
	t.Helper()
	var log strings.Builder
	for i := 0; i < n; i++ {
		g.clock.Advance(interval)
		log.WriteString(g.update(t))
	}
	return log.String()
}

const thirdPartyWarning = "was changed by third party"

// A single garbage read, lower or higher, is restored like any other unexpected value (one write of the same
// value), but not reported.
func TestThirdPartyPwmCheck_SingleGlitch_RestoredAtOnce_NotReported(t *testing.T) {
	for _, noCache := range []bool{false, true} {
		for _, glitch := range []int{46, 146} {
			t.Run(fmt.Sprintf("noCache=%v/%d", noCache, glitch), func(t *testing.T) {
				// GIVEN
				g := newGlitchTest(t)
				g.fan.noCache = noCache

				// WHEN one driver update returns a garbage value, and the controller keeps updating every 500ms
				g.fan.pwmGlitches = []int{glitch}
				log := g.updateEvery(t, 500*time.Millisecond, 8)

				// THEN the value is written once more, but nothing is reported or counted as a third party change
				assert.NotContains(t, log, thirdPartyWarning)
				assert.Equal(t, []int{100, 100}, g.fan.writes)
				stats := g.controller.GetStatistics()
				assert.Equal(t, 1, stats.PwmRestoredBeforeConfirmationCount)
				assert.Equal(t, 0, stats.UnexpectedPwmValueCount)
				// fan2go wrote in between: it can't tell a glitch from a third party change that the write undid
				assert.Equal(t, 0, stats.PwmReadGlitchCount)
				assert.Equal(t, 0, g.controller.thirdPartyPwmChanges.count)
				assert.False(t, g.controller.pendingPwmMismatch.pending())
				assert.Len(t, g.controller.pwmRestoreEpisodes, 1)
			})
		}
	}
}

func TestThirdPartyPwmCheck_Glitch_IsResolvedAfterTheConfirmationDelay(t *testing.T) {
	// GIVEN a glitch found by the check, which fan2go restored at once
	g := newGlitchTest(t)
	g.fan.pwmGlitches = []int{146}
	g.updateEvery(t, 500*time.Millisecond, 1)
	require.True(t, g.controller.pendingPwmMismatch.pending())
	require.Equal(t, []int{100, 100}, g.fan.writes)

	// WHEN the controller updates until just before the confirmation delay
	g.updateEvery(t, minThirdPartyConfirmationDelay/4, 3)
	g.clock.Advance(minThirdPartyConfirmationDelay/4 - time.Millisecond)
	g.update(t)

	// THEN it is still pending, and nothing else was written
	assert.True(t, g.controller.pendingPwmMismatch.pending())
	assert.Equal(t, []int{100, 100}, g.fan.writes)
	assert.Empty(t, g.controller.pwmRestoreEpisodes)

	// WHEN the delay has passed
	g.clock.Advance(time.Millisecond)
	g.update(t)

	// THEN it is resolved as a restore that no read confirmed
	assert.False(t, g.controller.pendingPwmMismatch.pending())
	assert.Len(t, g.controller.pwmRestoreEpisodes, 1)
	assert.Equal(t, 0, g.controller.GetStatistics().PwmReadGlitchCount)
}

// fan2go writes its value again on the update that reads another one, in both directions; the report waits for a
// confirmation.
func TestThirdPartyPwmCheck_OneOffChange_IsRestoredAtOnce_NotReported(t *testing.T) {
	for _, value := range []int{80, 180} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			// GIVEN
			g := newGlitchTest(t)

			// WHEN a third party sets another value once, which the next update reads
			g.fan.setThirdPartyPwm(value)
			log := g.updateEvery(t, 500*time.Millisecond, 1)

			// THEN it is restored on the same update, but not reported yet
			assert.NotContains(t, log, thirdPartyWarning)
			assert.Equal(t, []int{100, 100}, g.fan.writes)
			assert.Equal(t, 100, g.fan.PWM)

			// WHEN the confirmation delay has passed
			log = g.updateEvery(t, 500*time.Millisecond, 4)

			// THEN the restored value is read: it can't tell a glitch from a change that the write undid
			assert.NotContains(t, log, thirdPartyWarning)
			assert.Equal(t, []int{100, 100}, g.fan.writes)
			stats := g.controller.GetStatistics()
			assert.Equal(t, 1, stats.PwmRestoredBeforeConfirmationCount)
			assert.Equal(t, 0, stats.UnexpectedPwmValueCount)
			assert.Equal(t, 0, stats.PwmReadGlitchCount)
			assert.False(t, g.controller.pendingPwmMismatch.pending())
			assert.Len(t, g.controller.pwmRestoreEpisodes, 1)
		})
	}
}

// A third party that keeps setting its value: fan2go restores it on every update, and reports it once a read after
// the confirmation delay still shows it.
func TestThirdPartyPwmCheck_PersistentChange_IsRestoredAtOnce_WarnsAfterTheDelay(t *testing.T) {
	for _, value := range []int{80, 180} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			// GIVEN
			g := newGlitchTest(t)

			// WHEN a third party sets its value before every update
			var log strings.Builder
			for i := 0; i < 5; i++ {
				g.fan.setThirdPartyPwm(value)
				log.WriteString(g.updateEvery(t, 500*time.Millisecond, 1))

				// THEN fan2go restores it on every update
				require.Equal(t, 100, g.fan.PWM, "after update %d", i)
				if i < 3 {
					// and reports it only after the confirmation delay
					require.NotContains(t, log.String(), thirdPartyWarning)
				}
			}

			// THEN it is reported once the confirmation delay has passed
			assert.Equal(t, 1, strings.Count(log.String(), thirdPartyWarning), log.String())
			assert.Contains(t, log.String(), fmt.Sprintf("expected reported pwm '100' but was '%d'", value))
			assert.Equal(t, []int{100, 100, 100, 100, 100, 100}, g.fan.writes)
			stats := g.controller.GetStatistics()
			assert.Equal(t, 1, stats.UnexpectedPwmValueCount)
			assert.Equal(t, 0, stats.PwmReadGlitchCount)

			// WHEN the next check reads the restored value
			logAfter := g.updateEvery(t, 2*time.Second, 1)

			// THEN the recovery is logged
			assert.Contains(t, logAfter, "PWM of fan matches the value set by fan2go again, after 1 unexpected values in a row")
		})
	}
}

// A third party (e.g. firmware or an embedded controller) that writes PWM 0 every second must not hold the fan at
// 0: fan2go restores its value on the update that reads the 0, and reports the change once a later read confirms it.
func TestThirdPartyPwmCheck_ThirdPartyWritesZeroEverySecond(t *testing.T) {
	// GIVEN a driver that doesn't cache its readings, updated every 200ms
	g := newGlitchTest(t)
	g.fan.noCache = true
	tick := 200 * time.Millisecond

	// WHEN a third party writes 0 every second, for 10 seconds
	var log strings.Builder
	for i := 0; i < 50; i++ {
		g.clock.Advance(tick)
		if i%5 == 0 {
			g.fan.setThirdPartyPwm(0)
		}
		log.WriteString(g.update(t))

		// THEN the update that read it restored the value: the fan ran at 0 for at most one tick
		require.Equal(t, 100, g.fan.PWM, "after update %d", i)
	}

	// THEN every overwrite was restored once
	assert.Len(t, g.fan.writes, 1+10)
	// and the changes are reported: every second one starts a mismatch, the next one confirms it
	stats := g.controller.GetStatistics()
	assert.Equal(t, 5, stats.UnexpectedPwmValueCount)
	assert.Contains(t, log.String(), thirdPartyWarning)
	assert.Contains(t, log.String(), "expected reported pwm '100' but was '0'")
	assert.Equal(t, 0, stats.PwmReadGlitchCount)
}

// Like TestThirdPartyPwmCheck_ThirdPartyWritesZeroEverySecond, but the driver caches its readings like it87: fan2go
// can only see (and restore) the 0 once the driver reads it, but then on the same update.
func TestThirdPartyPwmCheck_ThirdPartyWritesZeroEverySecond_CachingDriver(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)
	tick := 200 * time.Millisecond

	// WHEN a third party writes 0 every second, for 10 seconds
	var log strings.Builder
	for i := 0; i < 50; i++ {
		g.clock.Advance(tick)
		if i%5 == 0 {
			g.fan.setThirdPartyPwm(0)
		}
		log.WriteString(g.update(t))

		// THEN a 0 that the driver reports is restored on the same update
		pwm, _ := g.fan.GetPwm()
		require.Equal(t, 100, pwm, "after update %d", i)
	}

	// THEN the changes are reported
	assert.Positive(t, g.controller.GetStatistics().UnexpectedPwmValueCount)
	assert.Contains(t, log.String(), thirdPartyWarning)
}

func TestThirdPartyPwmCheck_GlitchThenTargetChange(t *testing.T) {
	// GIVEN a glitch found by the check, which fan2go restored at once
	g := newGlitchTest(t)
	g.fan.pwmGlitches = []int{146}
	g.updateEvery(t, 500*time.Millisecond, 1)
	require.True(t, g.controller.pendingPwmMismatch.pending())

	// WHEN the target changes while the mismatch is pending
	*g.curveValue = 150
	log := g.updateEvery(t, 500*time.Millisecond, 6)

	// THEN the new target is written as usual, and the pending mismatch is not reported
	assert.Equal(t, []int{100, 100, 150}, g.fan.writes)
	assert.NotContains(t, log, thirdPartyWarning)
	stats := g.controller.GetStatistics()
	assert.Equal(t, 0, stats.PwmReadGlitchCount)
	assert.Equal(t, 0, stats.UnexpectedPwmValueCount)
	assert.False(t, g.controller.pendingPwmMismatch.pending())
}

func TestThirdPartyPwmCheck_ChangeThatPersistsAfterATargetChange_IsReported(t *testing.T) {
	// GIVEN a third party change found by the check
	g := newGlitchTest(t)
	g.fan.setThirdPartyPwm(180)
	g.updateEvery(t, 500*time.Millisecond, 1)
	require.Equal(t, []int{100, 100}, g.fan.writes)

	// WHEN the target changes while it is pending, and the third party sets its value again before every update
	*g.curveValue = 150
	g.updateEvery(t, 500*time.Millisecond, 1)
	require.Equal(t, []int{100, 100, 150}, g.fan.writes)
	var log strings.Builder
	for i := 0; i < 4; i++ {
		g.fan.setThirdPartyPwm(180)
		log.WriteString(g.updateEvery(t, 500*time.Millisecond, 1))
	}

	// THEN the confirming read is compared with the new target: a third party change
	assert.Equal(t, 1, strings.Count(log.String(), thirdPartyWarning), log.String())
	assert.Contains(t, log.String(), "expected reported pwm '150' but was '180'")
	assert.Equal(t, []int{100, 100, 150, 150, 150, 150, 150}, g.fan.writes)
}

func TestThirdPartyModeCheck_SingleDisabledGlitch_NoWarningNoWrite(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)

	// WHEN one control mode read returns disabled (full speed)
	g.fan.modeGlitches = []fans.ControlMode{fans.ControlModeDisabled}
	log := g.updateEvery(t, 500*time.Millisecond, 8)

	// THEN it is counted as a glitch, and the mode isn't written
	assert.NotContains(t, log, "Fan mode of fan")
	assert.Empty(t, g.fan.modeWrites)
	assert.Equal(t, 1, g.controller.GetStatistics().ControlModeReadGlitchCount)
	assert.False(t, g.controller.pendingModeMismatch.pending())
}

func TestThirdPartyModeCheck_SingleAutomaticGlitch_NoWrite(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)

	// WHEN one control mode read returns automatic
	g.fan.modeGlitches = []fans.ControlMode{fans.ControlModeAutomatic}
	log := g.updateEvery(t, 500*time.Millisecond, 8)

	// THEN a single read doesn't write the mode: it is counted as a glitch
	assert.NotContains(t, log, "Fan mode of fan")
	assert.Empty(t, g.fan.modeWrites)
	assert.Equal(t, 1, g.controller.GetStatistics().ControlModeReadGlitchCount)
	assert.False(t, g.controller.pendingModeMismatch.pending())
}

func TestThirdPartyModeCheck_AutomaticMode_IsRestoredAfterTheDriverCachePeriod(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)

	// WHEN a third party switches the fan to automatic mode
	require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeAutomatic))
	g.updateEvery(t, 500*time.Millisecond, 1)

	// THEN a single read doesn't write the mode, and neither do reads that may come from the driver's cache
	assert.Empty(t, g.fan.modeWrites)
	g.clock.Advance(defaultModeRecheckDelay - time.Millisecond)
	g.update(t)
	assert.Empty(t, g.fan.modeWrites)

	// WHEN a read after the driver's cache period shows it again
	g.clock.Advance(time.Millisecond)
	g.update(t)

	// THEN it is restored, before the confirmation delay
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM}, g.fan.modeWrites)
	assert.Equal(t, fans.ControlModePWM, g.fan.ControlMode)

	// WHEN the delay has passed
	g.updateEvery(t, 500*time.Millisecond, 2)

	// THEN it is resolved, and not counted as a glitch
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM}, g.fan.modeWrites)
	assert.Equal(t, 0, g.controller.GetStatistics().ControlModeReadGlitchCount)
	assert.False(t, g.controller.pendingModeMismatch.pending())
}

func TestThirdPartyModeCheck_DisabledMode_IsRestoredAfterTheDelay(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)

	// WHEN a third party switches the fan to full speed
	require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeDisabled))
	g.updateEvery(t, 500*time.Millisecond, 4)

	// THEN it is not restored before the confirmation delay
	assert.Empty(t, g.fan.modeWrites)

	// WHEN the delay has passed
	g.updateEvery(t, 500*time.Millisecond, 1)

	// THEN
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM}, g.fan.modeWrites)
	assert.Equal(t, 0, g.controller.GetStatistics().ControlModeReadGlitchCount)
}

func TestThirdPartyModeCheck_ThirdPartySwitchesToAutomaticEverySecond(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)
	tick := 200 * time.Millisecond

	// WHEN a third party switches the fan to automatic mode every second, for 10 seconds
	inAutomatic := 0
	for i := 0; i < 50; i++ {
		g.clock.Advance(tick)
		if i%5 == 0 {
			require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeAutomatic))
		}
		g.update(t)

		// THEN the fan stays in automatic mode for at most the driver's cache period (plus one update):
		// a read after that restores manual mode
		if g.fan.ControlMode != fans.ControlModePWM {
			inAutomatic++
		} else {
			inAutomatic = 0
		}
		require.LessOrEqual(t, time.Duration(inAutomatic)*tick, defaultModeRecheckDelay+tick, "after update %d", i)
	}
	assert.NotEmpty(t, g.fan.modeWrites)
}

// pwm_enable 0 at pwm 255 is manual mode on it87 chips without fan on/off control: no mismatch to confirm.
func TestThirdPartyModeCheck_FullDutyQuirk_IsNoMismatch(t *testing.T) {
	// GIVEN
	fan, pwmEnablePath := newFullDutyHwMonFan(t, "it8665", true)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller := DefaultFanController{fan: fan, clock: clock}

	// WHEN
	controller.ensureFanModeIsSetToExpectedMode()

	// THEN
	assert.False(t, controller.pendingModeMismatch.pending())
	assert.Equal(t, 0, controller.GetStatistics().ControlModeReadGlitchCount)
	assert.Equal(t, "0", readPwmEnableFile(t, pwmEnablePath))
}

func TestPendingConfirmation_Observe(t *testing.T) {
	now := time.Unix(1000, 0)
	delay := 2 * time.Second
	tests := []struct {
		name     string
		first    bool
		write    bool
		restore  bool
		second   bool
		expected confirmationResult
	}{
		{"glitch", false, false, false, true, confirmationGlitch},
		{"overwritten", false, true, false, true, confirmationOverwritten},
		{"restored", false, true, true, true, confirmationRestored},
		{"confirmed", false, false, false, false, confirmationConfirmed},
		{"confirmed after a write", false, true, false, false, confirmationConfirmed},
		{"confirmed after a restore", false, true, true, false, confirmationConfirmed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var p pendingConfirmation
			assert.Equal(t, confirmationStarted, p.observe(now, delay, tt.first, false))
			if tt.write {
				p.noteWrite(tt.restore)
			}
			assert.Equal(t, tt.expected, p.observe(now.Add(delay), delay, tt.second, false))
			assert.False(t, p.pending())
		})
	}

	// a match without a pending mismatch, and a write without one
	var p pendingConfirmation
	p.noteWrite(false)
	assert.Equal(t, confirmationMatch, p.observe(now, delay, true, false))
	assert.False(t, p.pending())
}

func TestPendingConfirmation_ReadsBeforeTheDelay(t *testing.T) {
	now := time.Unix(1000, 0)
	delay := 2 * time.Second

	t.Run("the same unexpected value again waits", func(t *testing.T) {
		var p pendingConfirmation
		p.observe(now, delay, false, false)
		assert.Equal(t, confirmationWaiting, p.observe(now.Add(delay/2), delay, false, false))
		assert.True(t, p.pending())
	})

	t.Run("the expected value waits", func(t *testing.T) {
		var p pendingConfirmation
		p.observe(now, delay, false, false)
		assert.Equal(t, confirmationWaiting, p.observe(now.Add(delay/2), delay, true, false))
		assert.True(t, p.pending())
		assert.Equal(t, confirmationGlitch, p.observe(now.Add(delay), delay, true, false))
	})

	t.Run("an unexpected value after the expected one confirms", func(t *testing.T) {
		var p pendingConfirmation
		p.observe(now, delay, false, true)
		p.noteWrite(false)
		assert.Equal(t, confirmationWaiting, p.observe(now.Add(delay/4), delay, true, false))
		assert.Equal(t, confirmationConfirmed, p.observe(now.Add(delay/2), delay, false, true))
		assert.False(t, p.pending())
	})

	t.Run("a non-urgent unexpected value after the expected one waits for the delay", func(t *testing.T) {
		var p pendingConfirmation
		p.observe(now, delay, false, false)
		assert.Equal(t, confirmationWaiting, p.observe(now.Add(delay/4), delay, true, false))
		assert.Equal(t, confirmationWaiting, p.observe(now.Add(delay/2), delay, false, false))
		assert.True(t, p.pending())
		assert.Equal(t, confirmationConfirmed, p.observe(now.Add(delay), delay, false, false))
	})
}

// A readback that lags behind shows an older value of fan2go after a write: during a ramp, that is no third party
// change, even if a read of the expected value came before the write.
func TestThirdPartyPwmCheck_LaggingReadbackDuringARamp_IsNoThirdPartyChange(t *testing.T) {
	// GIVEN a readback that lags one read behind, without a measured readback delay
	g := newGlitchTest(t)
	g.fan.lagReads = true
	g.fan.lagged = 100

	// WHEN the target ramps up from 100 to 125 in steps of 5, one every 400ms, with an update every 200ms
	var log strings.Builder
	for target := 105.0; target <= 125; target += 5 {
		*g.curveValue = target
		log.WriteString(g.updateEvery(t, 200*time.Millisecond, 2))
	}
	log.WriteString(g.updateEvery(t, 200*time.Millisecond, 20))

	// THEN
	assert.NotContains(t, log.String(), thirdPartyWarning)
	assert.Equal(t, 0, g.controller.GetStatistics().UnexpectedPwmValueCount)
	assert.Equal(t, 125, g.fan.PWM)
}

// While the readback may lag behind after a write (a measured readback delay), a value lower than every value it may
// still report is restored at once, too.
func TestThirdPartyPwmCheck_ThirdPartyWritesZeroEverySecond_WithAReadbackDelay(t *testing.T) {
	// GIVEN a measured readback delay of 2s, updates every 200ms
	g := newGlitchTest(t)
	g.fan.noCache = true
	g.controller.readbackDelay = 2 * time.Second
	tick := 200 * time.Millisecond

	// WHEN a third party writes 0 every second, for 20 seconds
	var log strings.Builder
	atZero := 0
	for i := 0; i < 100; i++ {
		g.clock.Advance(tick)
		if i%5 == 0 {
			g.fan.setThirdPartyPwm(0)
		}
		log.WriteString(g.update(t))
		if g.fan.PWM == 0 {
			atZero++
		}
	}

	// THEN no update ends with the fan at 0
	assert.Equal(t, 0, atZero)
	// and the third party is still reported
	stats := g.controller.GetStatistics()
	assert.Positive(t, stats.UnexpectedPwmValueCount)
	assert.Contains(t, log.String(), thirdPartyWarning)
	assert.Positive(t, stats.PwmRestoredBeforeConfirmationCount)
}

func TestThirdPartyPwmCheck_RampWithAReadbackDelay_NoExtraWrites(t *testing.T) {
	// GIVEN a readback that lags one read behind, and a measured readback delay of 2s
	g := newGlitchTest(t)
	g.fan.lagReads = true
	g.fan.lagged = 100
	g.controller.readbackDelay = 2 * time.Second

	// WHEN the target ramps up and down, one step every 400ms
	var log strings.Builder
	for _, target := range []float64{105, 110, 115, 120, 125, 120, 115, 110, 105, 100} {
		*g.curveValue = target
		log.WriteString(g.updateEvery(t, 400*time.Millisecond, 1))
	}
	log.WriteString(g.updateEvery(t, 400*time.Millisecond, 10))

	// THEN only the targets are written: the older values of the readback are no reason to write
	assert.Equal(t, []int{100, 105, 110, 115, 120, 125, 120, 115, 110, 105, 100}, g.fan.writes)
	assert.NotContains(t, log.String(), thirdPartyWarning)
	assert.Equal(t, 0, g.controller.GetStatistics().PwmRestoredBeforeConfirmationCount)
}

func TestThirdPartyPwmCheck_UnreadablePwm_NeverHoldsWrites(t *testing.T) {
	// GIVEN a higher third party value that waits for its confirmation
	g := newGlitchTest(t)
	g.fan.setThirdPartyPwm(180)
	g.updateEvery(t, 500*time.Millisecond, 1)
	require.True(t, g.controller.pendingPwmMismatch.pending())

	// WHEN the PWM value can't be read anymore, and a third party sets 0
	g.fan.pwmReadErr = errors.New("read failed")
	g.fan.setThirdPartyPwm(0)
	g.updateEvery(t, 500*time.Millisecond, 1)

	// THEN the target is written
	assert.Equal(t, 100, g.fan.PWM)
	assert.False(t, g.controller.pendingPwmMismatch.pending())
}

// The automatic mode read from pwm_enable is the one fan2go writes to hand the fan back: a glitched read must not
// replace it.
func TestThirdPartyModeCheck_GlitchedAutomaticMode_IsNotKeptForTheHandBack(t *testing.T) {
	// GIVEN a hwmon fan in automatic mode 5, which fan2go switched to manual mode
	fan, pwmEnablePath := newFileBackedHwMonFan(t, "5", nil)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller := DefaultFanController{fan: fan, clock: clock}
	require.NoError(t, controller.storeCurrentFanState())
	require.NoError(t, trySetManualPwm(fan))

	// WHEN a single read returns garbage that looks like an automatic mode
	require.NoError(t, os.WriteFile(pwmEnablePath, []byte("130"), 0o644))
	controller.ensureFanModeIsSetToExpectedMode()
	require.NoError(t, os.WriteFile(pwmEnablePath, []byte("1"), 0o644))
	clock.Advance(minThirdPartyConfirmationDelay)
	controller.ensureFanModeIsSetToExpectedMode()

	// THEN the original automatic mode is still the one to hand the fan back with
	require.False(t, controller.pendingModeMismatch.pending())
	assert.Equal(t, 5, *fan.GetLastKnownAutomaticControlMode())
	controller.restoreControlMode()
	assert.Equal(t, "5", readPwmEnableFile(t, pwmEnablePath))

	// WHEN a third party switches the fan to automatic mode 4, confirmed after the delay
	require.NoError(t, os.WriteFile(pwmEnablePath, []byte("4"), 0o644))
	clock.Advance(time.Hour)
	controller.ensureFanModeIsSetToExpectedMode()
	clock.Advance(minThirdPartyConfirmationDelay)
	controller.ensureFanModeIsSetToExpectedMode()

	// THEN that one is kept
	assert.Equal(t, 4, *fan.GetLastKnownAutomaticControlMode())
}

func TestThirdPartyModeCheck_ActiveAutomaticMode_IsNoMismatch(t *testing.T) {
	// GIVEN a fan whose active control mode is automatic
	g := newGlitchTest(t)
	active := configuration.ControlModeValue("auto")
	g.fan.ControlModeConfig = &configuration.ControlModeConfig{Active: &active}
	g.fan.ControlMode = fans.ControlModeAutomatic

	// WHEN
	g.updateEvery(t, 500*time.Millisecond, 8)

	// THEN
	assert.Empty(t, g.fan.modeWrites)
	assert.False(t, g.controller.pendingModeMismatch.pending())
}

// A control mode write may change the PWM value too (nvidia sets its startPwm): the target is written right after it.
func TestThirdPartyModeCheck_ModeWriteThatChangesThePwm_WritesTheTarget(t *testing.T) {
	// GIVEN
	g := newGlitchTest(t)
	startPwm := 30
	g.fan.modeWriteSetsPwm = &startPwm

	// WHEN a third party switches the fan to automatic mode, and fan2go restores it
	require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeAutomatic))
	log := g.updateEvery(t, 500*time.Millisecond, 4)
	require.Equal(t, []fans.ControlMode{fans.ControlModePWM}, g.fan.modeWrites)

	// THEN the target is written on the same update
	assert.Equal(t, 100, g.fan.PWM)
	log += g.updateEvery(t, 500*time.Millisecond, 8)
	assert.NotContains(t, log, thirdPartyWarning)
	assert.Equal(t, 0, g.controller.GetStatistics().UnexpectedPwmValueCount)
}

// A readback that always reads lower than written (e.g. an outdated setPwmToGetPwmMap, or firmware that caps the
// value) must not cause a write on every update while the readback may be stale.
func TestThirdPartyPwmCheck_ReadbackAlwaysLower_NoWriteOnEveryUpdate(t *testing.T) {
	// GIVEN a readback that reads 2 lower than written, and a measured readback delay of 2s
	g := newGlitchTest(t)
	g.fan.noCache = true
	g.fan.readOffset = -2
	g.controller.readbackDelay = 2 * time.Second

	// WHEN the controller keeps the target for 10s, updating every 200ms
	g.updateEvery(t, 200*time.Millisecond, 50)

	// THEN it writes at most about once per readback window (the check restores the lower value once the window
	// has passed), not on every update
	assert.LessOrEqual(t, len(g.fan.writes), 1+10/2+1, g.fan.writes)
}

// A readback that settles more slowly than the measured readback delay (which is the time until its first change)
// is no reason to write in the readback window.
func TestThirdPartyPwmCheck_SlowlySettlingReadback_NoWritesInTheReadbackWindow(t *testing.T) {
	// GIVEN a readback that moves towards the written value at 40/s, with a measured readback delay of 300ms
	g := newGlitchTest(t)
	g.fan.settleRate = 40
	g.fan.settled = 100
	g.fan.settledAt = g.clock.Now()
	g.controller.readbackDelay = 300 * time.Millisecond

	// WHEN the target goes from 100 to 200, and stays there for 5s, updating every 100ms
	*g.curveValue = 200
	g.updateEvery(t, 100*time.Millisecond, 50)

	// THEN fan2go only writes when the check reads a lower value after a window, never in a window
	assert.Equal(t, 200, g.fan.PWM)
	assert.LessOrEqual(t, len(g.fan.writes), 1+1+5000/300+1, g.fan.writes)
	assert.LessOrEqual(t, g.controller.pwmWriteCount, uint64(len(g.fan.writes)))
}

// On drivers that cache their readings (it87: 1.5s), the next reads of a garbage control mode return the same
// garbage: they don't count as a second read.
func TestThirdPartyModeCheck_GlitchCachedByTheDriver_NoWrite(t *testing.T) {
	// it87 updates its PWM cache on a write: the measured readback delay is about pwmSetDelay, but pwm_enable reads
	// still come from the cache
	for _, readbackDelay := range []time.Duration{0, 5 * time.Millisecond} {
		t.Run(readbackDelay.String(), func(t *testing.T) {
			// GIVEN
			g := newGlitchTest(t)
			g.controller.readbackDelay = readbackDelay

			// WHEN the control mode reads return automatic for the driver's cache period, with an update every 500ms
			g.fan.modeGlitches = []fans.ControlMode{fans.ControlModeAutomatic, fans.ControlModeAutomatic, fans.ControlModeAutomatic}
			g.updateEvery(t, 500*time.Millisecond, 8)

			// THEN the mode isn't written, and the glitch is counted
			assert.Empty(t, g.fan.modeWrites)
			assert.Equal(t, 1, g.controller.GetStatistics().ControlModeReadGlitchCount)
		})
	}
}

// A readback that jitters below the written value must not cause a write on every few updates in the readback window.
func TestThirdPartyPwmCheck_JitteringReadback_FewWrites(t *testing.T) {
	// GIVEN a readback that reads 1 lower than written on every third read, and a measured readback delay of 2s
	g := newGlitchTest(t)
	g.fan.readOffsets = []int{0, 0, -1}
	g.controller.readbackDelay = 2 * time.Second

	// WHEN the controller keeps the target for 10s, updating every 200ms
	g.updateEvery(t, 200*time.Millisecond, 50)

	// THEN it doesn't write on every update: a readback that alternates in the readback window can't be told apart from
	// a third party, but the writes repeat the same value
	t.Logf("writes: %d", len(g.fan.writes))
	assert.LessOrEqual(t, len(g.fan.writes), 1+50/2, g.fan.writes)
}

// A single high garbage read in the readback window must not make fan2go take the slowly settling readback as lower
// values of a third party.
func TestThirdPartyPwmCheck_HighGlitchWhileTheReadbackSettles_NoWrites(t *testing.T) {
	// GIVEN a readback that moves towards the written value at 40/s, with a measured readback delay of 2s
	g := newGlitchTest(t)
	g.fan.settleRate = 40
	g.fan.settled = 100
	g.fan.settledAt = g.clock.Now()
	g.controller.readbackDelay = 2 * time.Second

	// WHEN the target goes from 100 to 200, and a read in the window returns garbage
	*g.curveValue = 200
	g.updateEvery(t, 200*time.Millisecond, 3)
	require.Equal(t, []int{100, 200}, g.fan.writes)
	g.fan.pwmGlitches = []int{255}
	g.updateEvery(t, 200*time.Millisecond, 6)

	// THEN nothing is written in the window
	assert.Equal(t, []int{100, 200}, g.fan.writes)
}

// A third party that writes a low value periodically, faster than the readback window, must not hold the fan at it:
// fan2go writes the target again on the update that reads the low value, also in the readback window.
func TestThirdPartyPwmCheck_PeriodicLowValue_WithAReadbackDelay(t *testing.T) {
	tests := []struct {
		value  int
		period int // in updates of 200ms
	}{
		{0, 2},  // every 0.4s
		{50, 3}, // every 0.6s
		{0, 4},  // every 0.8s
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d every %dms", tt.value, tt.period*200), func(t *testing.T) {
			// GIVEN a measured readback delay of 2s, updates every 200ms
			g := newGlitchTest(t)
			g.fan.noCache = true
			g.controller.readbackDelay = 2 * time.Second

			// WHEN a third party writes its value periodically, for 20 seconds
			low := 0
			for i := 0; i < 100; i++ {
				g.clock.Advance(200 * time.Millisecond)
				if i%tt.period == 0 {
					g.fan.setThirdPartyPwm(tt.value)
				}
				g.update(t)
				if g.fan.PWM < 100 {
					low++
				}
			}

			// THEN no update ends with the fan below its target: it was low for at most one update each time
			t.Logf("updates that ended low: %d of 100", low)
			assert.Equal(t, 0, low)
		})
	}
}

// Whether the pwmValueChangedByThirdParty check is enabled only decides about the report: fan2go writes the same
// values at the same times either way.
func TestThirdPartyPwmCheck_EnabledOrDisabled_SameWrites(t *testing.T) {
	scenarios := []struct {
		name          string
		noCache       bool
		readbackDelay time.Duration
	}{
		{"caching driver", false, 0},
		{"no cache", true, 0},
		{"readback delay", true, 2 * time.Second},
	}
	run := func(t *testing.T, noCache bool, readbackDelay time.Duration, checkEnabled bool) (writes []int, pwms []int) {
		g := newGlitchTest(t)
		g.fan.noCache = noCache
		g.controller.readbackDelay = readbackDelay
		if !checkEnabled {
			g.fan.disabledSanityChecks = []fans.SanityCheck{fans.SanityCheckPwmValueChangedByThirdParty}
		}
		for i := 0; i < 200; i++ {
			g.clock.Advance(200 * time.Millisecond)
			switch {
			case i%23 == 0:
				g.fan.setThirdPartyPwm(30)
			case i%17 == 0:
				g.fan.setThirdPartyPwm(220)
			case i%31 == 0:
				g.fan.pwmGlitches = []int{46}
			case i%37 == 0:
				g.fan.pwmGlitches = []int{211}
			case i%50 == 0:
				*g.curveValue += 20
			}
			g.update(t)
			pwms = append(pwms, g.fan.PWM)
		}
		return g.fan.writes, pwms
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			enabledWrites, enabledPwms := run(t, sc.noCache, sc.readbackDelay, true)
			disabledWrites, disabledPwms := run(t, sc.noCache, sc.readbackDelay, false)
			assert.Equal(t, enabledWrites, disabledWrites)
			assert.Equal(t, enabledPwms, disabledPwms)
		})
	}
}

// A third party that changes the value less often than the confirmation delay is never confirmed by a second read,
// because fan2go restores the value at once. Repeated restores are reported instead.
func TestThirdPartyPwmCheck_RepeatedRestores_Warn(t *testing.T) {
	for _, value := range []int{0, 200} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			// GIVEN updates every 200ms
			g := newGlitchTest(t)
			tick := 200 * time.Millisecond

			// WHEN a third party sets its value every 5s, for 60s
			var log strings.Builder
			for i := 1; i <= 300; i++ {
				g.clock.Advance(tick)
				if i%25 == 0 {
					g.fan.setThirdPartyPwm(value)
				}
				log.WriteString(g.update(t))
			}

			// THEN no change is confirmed by a second read, but the restores are reported: every 3rd one counts, only the
			// first series is logged
			assert.NotContains(t, log.String(), "but was")
			assert.Equal(t, 1, strings.Count(log.String(), thirdPartyWarning), log.String())
			assert.Contains(t, log.String(), "fan2go had to restore its PWM value '100' (expected reported pwm '100') 3 times within 1m0s")
			stats := g.controller.GetStatistics()
			assert.Equal(t, 12, stats.PwmRestoredBeforeConfirmationCount)
			// the last restore is resolved after the end
			assert.Equal(t, 3, stats.UnexpectedPwmValueCount)

			// WHEN it stops
			log.Reset()
			log.WriteString(g.updateEvery(t, tick, 400))

			// THEN the end of the series is logged
			assert.Contains(t, log.String(), "PWM of fan didn't have to be restored repeatedly for 1m0s, after 4 series")
			assert.Equal(t, 0, g.controller.repeatedPwmRestores.count)
		})
	}
}

// Single read glitches (on a racy Super I/O bus about once or twice per hour) cause a restore each, but are not
// reported, as long as there are fewer than 3 of them within a minute.
func TestThirdPartyPwmCheck_RestoredGlitches_DontWarn(t *testing.T) {
	tests := []struct {
		every time.Duration
		warns bool
	}{
		{31 * time.Second, false},
		{29 * time.Second, true},
	}
	for _, tt := range tests {
		t.Run(tt.every.String(), func(t *testing.T) {
			// GIVEN a driver that caches its readings (the glitch is restored), updates every second
			g := newGlitchTest(t)

			// WHEN a driver update returns garbage, alternately lower and higher, at the given interval for 10 minutes
			var log strings.Builder
			next := time.Duration(0)
			for elapsed := time.Duration(0); elapsed < 10*time.Minute; elapsed += time.Second {
				if elapsed >= next {
					g.fan.pwmGlitches = []int{46 + int(next/tt.every)%2*100}
					next += tt.every
				}
				log.WriteString(g.updateEvery(t, time.Second, 1))
			}

			// THEN each glitch is restored once, and only 3 of them within a minute are reported
			stats := g.controller.GetStatistics()
			assert.InDelta(t, int(10*time.Minute/tt.every), stats.PwmRestoredBeforeConfirmationCount, 1)
			if tt.warns {
				assert.Contains(t, log.String(), thirdPartyWarning)
				assert.Positive(t, stats.UnexpectedPwmValueCount)
			} else {
				assert.NotContains(t, log.String(), thirdPartyWarning)
				assert.Equal(t, 0, stats.UnexpectedPwmValueCount)
			}
		})
	}
}

// Some drivers reject PWM writes while the fan isn't in manual mode (it87: EBUSY in automatic mode). When a third
// party switches the fan to automatic mode right after a mode check, the next one would only be due after
// throttleDuration (10s), and the write failures would stop the controller (pwmWriteFailureTimeout) before it
// restores the mode. A failed write reads the mode at once instead.
func TestThirdPartyModeCheck_AutomaticModeRejectsPwmWrites_Recovers(t *testing.T) {
	// GIVEN an it87-like fan, a mode check every 10s, updates every 200ms, and a mode check that just happened
	g := newGlitchTest(t)
	g.fan.pwmWritesNeedManualMode = true
	g.fan.modeCheckThrottle = 10 * time.Second
	tick := 200 * time.Millisecond
	for !g.controller.lastFanModeCheckTime.Equal(g.clock.Now()) {
		g.updateEvery(t, tick, 1)
	}

	// WHEN a third party switches the fan to automatic mode, and the firmware sets another PWM value
	require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeAutomatic))
	g.fan.setThirdPartyPwm(200)

	// THEN the controller restores the mode, writes its value again, and doesn't stop (update requires no error)
	switchedAt := g.clock.Now()
	var log strings.Builder
	for i := 0; i < 150; i++ {
		log.WriteString(g.updateEvery(t, tick, 1))
		if g.fan.ControlMode == fans.ControlModePWM {
			break
		}
	}
	require.Equal(t, fans.ControlModePWM, g.fan.ControlMode, log.String())
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM}, g.fan.modeWrites)
	assert.Equal(t, 100, g.fan.PWM)
	assert.Equal(t, 0, g.controller.pwmWriteFailures.count)
	// within the it87 cache period plus one update after the first failed write, not after the next throttled check
	assert.LessOrEqual(t, g.clock.Now().Sub(switchedAt), defaultModeRecheckDelay+2*tick)
	log.WriteString(g.updateEvery(t, tick, 100))
	assert.Equal(t, 100, g.fan.PWM)
	assert.Equal(t, 0, g.controller.pwmWriteFailures.count)
}

// A readback that lags behind after a target change (no measured readback delay, e.g. fans analyzed by an older
// version) is restored, but it is no third party change: target changes must not add up to a repeated-restore
// warning.
func TestThirdPartyPwmCheck_LaggingReadbackAfterTargetChanges_DoesntWarn(t *testing.T) {
	// GIVEN a readback that lags one read behind, without a measured readback delay, updates every 200ms
	g := newGlitchTest(t)
	g.fan.lagReads = true
	g.fan.lagged = 100

	// WHEN the target changes 5 times within 75s
	var log strings.Builder
	for _, target := range []float64{110, 120, 110, 130, 120} {
		*g.curveValue = target
		log.WriteString(g.updateEvery(t, 200*time.Millisecond, 75))
	}

	// THEN nothing is reported
	assert.NotContains(t, log.String(), thirdPartyWarning)
	assert.Equal(t, 0, g.controller.GetStatistics().UnexpectedPwmValueCount)
	assert.Equal(t, 120, g.fan.PWM)
}

// Like TestThirdPartyPwmCheck_LaggingReadbackAfterTargetChanges_DoesntWarn, for a readback that settles slowly
// towards the written value (like a ramping controller).
func TestThirdPartyPwmCheck_SlowlySettlingReadbackAfterTargetChanges_DoesntWarn(t *testing.T) {
	for _, readbackDelay := range []time.Duration{0, 300 * time.Millisecond} {
		for _, step := range []float64{50, 100} {
			t.Run(fmt.Sprintf("%s/%v", readbackDelay, step), func(t *testing.T) {
				// GIVEN a readback that moves towards the written value at 40/s, updates every 200ms
				g := newGlitchTest(t)
				g.fan.settleRate = 40
				g.fan.settled = 100
				g.fan.settledAt = g.clock.Now()
				g.controller.readbackDelay = readbackDelay

				// WHEN the target changes by step every 15s, 6 times
				var log strings.Builder
				for i := 0; i < 6; i++ {
					*g.curveValue = 100 + float64((i+1)%2)*step
					log.WriteString(g.updateEvery(t, 200*time.Millisecond, 75))
				}

				// THEN nothing is reported
				assert.NotContains(t, log.String(), thirdPartyWarning)
				assert.Equal(t, 0, g.controller.GetStatistics().UnexpectedPwmValueCount)
			})
		}
	}
}

// A confirmed third party change is reported on its own: the restores before it don't count towards a report of
// repeated restores.
func TestThirdPartyPwmCheck_ConfirmedChange_ResetsTheRepeatedRestores(t *testing.T) {
	// GIVEN two one-off third party changes that fan2go restored, updates every 200ms
	g := newGlitchTest(t)
	tick := 200 * time.Millisecond
	oneOff := func() string {
		g.fan.setThirdPartyPwm(30)
		return g.updateEvery(t, tick, 25)
	}
	log := oneOff() + oneOff()
	require.Len(t, g.controller.pwmRestoreEpisodes, 2)

	// WHEN a third party change is confirmed, and another one-off change follows
	for i := 0; i < 15; i++ {
		g.fan.setThirdPartyPwm(30)
		log += g.updateEvery(t, tick, 1)
	}
	log += g.updateEvery(t, tick, 10)
	log += oneOff()

	// THEN only the confirmed change is reported
	assert.Equal(t, 1, strings.Count(log, thirdPartyWarning), log)
	assert.Contains(t, log, "but was '30'")
	assert.NotContains(t, log, "had to restore")
	assert.Equal(t, 1, g.controller.GetStatistics().UnexpectedPwmValueCount)
}

// When the device is gone, every failed PWM write reads the control mode, which fails as well: that is logged
// rate-limited, not on every update.
func TestThirdPartyModeCheck_DeviceGone_ModeReadFailuresAreRateLimited(t *testing.T) {
	// GIVEN a fan whose PWM writes and control mode reads fail, with a new target on every update
	g := newGlitchTest(t)
	g.fan.modeCheckThrottle = 10 * time.Second
	g.fan.modeReadErr = errors.New("no such device")
	setPwmFails(&g.fan.MockFan, true)

	// WHEN the controller updates every 200ms until it gives up
	log := captureLog(t, func() {
		for i := 0; i < 60; i++ {
			g.clock.Advance(200 * time.Millisecond)
			*g.curveValue = float64(101 + i%2)
			_ = g.controller.UpdateFanSpeed()
		}
	})

	// THEN the failed reads are logged rate-limited: the first and every 25th of 60
	assert.Equal(t, 3, strings.Count(log, "Cannot read control mode"), log)
	assert.Contains(t, log, "failed reads in a row: 1;")
}

// A control mode that fan2go can't restore is warned about rate-limited, not on every confirmation.
func TestThirdPartyModeCheck_RestoreFailures_AreRateLimited(t *testing.T) {
	// GIVEN a fan that a third party switched to full speed, whose control mode can't be written
	g := newGlitchTest(t)
	g.fan.modeWriteErr = errors.New("permission denied")
	require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeDisabled))

	// WHEN the controller updates every 500ms for 150s
	log := g.updateEvery(t, 500*time.Millisecond, 300)

	// THEN the failed restores are logged rate-limited
	assert.Greater(t, len(g.fan.modeWrites), 50)
	assert.Equal(t, 3, strings.Count(log, "could not restore"), log)
	assert.Contains(t, log, "failed restores in a row: 1;")
	assert.Contains(t, log, "failed restores in a row: 25;")
}

// A series of failed control mode restores ends with a successful restore, or once the mode reads as expected again:
// the next failure starts a new series and is logged again.
func TestThirdPartyModeCheck_RestoreFailures_SeriesEnds(t *testing.T) {
	tests := []struct {
		name    string
		recover func(g *glitchTest)
		logged  string
	}{
		{"restored before the confirmation", func(g *glitchTest) {
			require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeAutomatic))
		}, "restoring it works again, after 1 failed restores"},
		{"reads as expected again", func(g *glitchTest) {
			require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModePWM))
		}, "it reads as expected again, after 1 failed restores"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN a fan that a third party switched to full speed, whose control mode can't be written
			g := newGlitchTest(t)
			g.fan.modeWriteErr = errors.New("busy")
			require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeDisabled))
			log := g.updateEvery(t, 500*time.Millisecond, 5)
			require.Equal(t, 1, strings.Count(log, "could not restore"), log)

			// WHEN the mode can be written again, and the series ends
			g.fan.modeWriteErr = nil
			tt.recover(g)
			log = g.updateEvery(t, 500*time.Millisecond, 8)

			// THEN the recovery is logged
			assert.Contains(t, log, tt.logged)

			// WHEN a third party switches the fan to full speed again, and the mode can't be written
			g.fan.modeWriteErr = errors.New("busy")
			require.NoError(t, g.fan.MockFan.SetControlMode(fans.ControlModeDisabled))
			log = g.updateEvery(t, 500*time.Millisecond, 5)

			// THEN the failure is logged as the first of a new series
			assert.Contains(t, log, "could not restore (failed restores in a row: 1;")
		})
	}
}

// A third party that holds a value between fan2go's previous and new value is only taken for a settling readback
// within readbackSettleWindow after the new value: after that, it is reported.
func TestThirdPartyPwmCheck_InBetweenValue_IsReportedAfterTheSettleWindow(t *testing.T) {
	// GIVEN a target change from 100 to 200, updates every 200ms
	g := newGlitchTest(t)
	*g.curveValue = 200
	g.updateEvery(t, 200*time.Millisecond, 1)
	require.Equal(t, 200, g.fan.PWM)

	// WHEN a third party holds 150 (sets it before every update)
	var log strings.Builder
	n := int((readbackSettleWindow + 5*time.Second) / (200 * time.Millisecond))
	for i := 0; i < n; i++ {
		g.fan.setThirdPartyPwm(150)
		log.WriteString(g.updateEvery(t, 200*time.Millisecond, 1))
		if i == int(readbackSettleWindow/(200*time.Millisecond))-2 {
			// THEN it is not reported while the readback may still settle
			require.NotContains(t, log.String(), thirdPartyWarning)
		}
	}

	// THEN it is reported once that time has passed
	assert.Contains(t, log.String(), "expected reported pwm '200' but was '150'")
	assert.Positive(t, g.controller.GetStatistics().UnexpectedPwmValueCount)
}
