package controller

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/control_loop"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file drive the RPM monitor (measureRpm) and the update loop (UpdateFanSpeed)
// of a fan that should never stop by hand, with a fake clock, the way Run interleaves them.

const stallTestRpmPollingRate = time.Second

// stallTestFan is a file-backed fan whose RPM value can be changed by the test.
type stallTestFan struct {
	fan     fans.Fan
	rpmPath string
	pwmPath string
}

func (s stallTestFan) setRpm(t *testing.T, rpm string) {
	t.Helper()
	require.NoError(t, os.WriteFile(s.rpmPath, []byte(rpm), 0644))
}

func (s stallTestFan) pwm(t *testing.T) int {
	t.Helper()
	pwm, err := util.ReadIntFromFile(s.pwmPath)
	require.NoError(t, err)
	return pwm
}

// newStallTestHwMonFan creates a file-backed, analyzed hwmon fan with neverStop: its RPM curve has a spinning point,
// so its tach is credible (see tachIsCredible), even if it reads 0 RPM now. The kick start is off, so the stall
// detection alone handles a fan at standstill.
func newStallTestHwMonFan(t *testing.T, minPwm int, maxPwm int) stallTestFan {
	t.Helper()
	s := newStallTestHwMonFanWithConfig(t, minPwm, maxPwm, func(config *configuration.FanConfig) {
		config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	})
	require.NoError(t, s.fan.AttachFanRpmCurveData(&map[int]float64{0: 0, minPwm: 300, maxPwm: 1000}))
	return s
}

// newStallTestHwMonFanWithConfig creates a file-backed hwmon fan with neverStop, whose config can be changed
// by modify (if not nil) before the fan is created.
func newStallTestHwMonFanWithConfig(t *testing.T, minPwm int, maxPwm int, modify func(config *configuration.FanConfig)) stallTestFan {
	t.Helper()
	dir := t.TempDir()
	s := stallTestFan{
		rpmPath: filepath.Join(dir, "fan1_input"),
		pwmPath: filepath.Join(dir, "pwm1"),
	}
	s.setRpm(t, "0")
	require.NoError(t, os.WriteFile(s.pwmPath, []byte("0"), 0644))
	config := configuration.FanConfig{
		ID:        "hwmon",
		NeverStop: true,
		MinPwm:    &minPwm,
		MaxPwm:    &maxPwm,
		HwMon: &configuration.HwMonFanConfig{
			Index:         1,
			RpmInputPath:  s.rpmPath,
			PwmPath:       s.pwmPath,
			PwmEnablePath: filepath.Join(dir, "pwm1_enable_missing"),
		},
	}
	if modify != nil {
		modify(&config)
	}
	fan, err := fans.NewFan(config)
	require.NoError(t, err)
	s.fan = fan
	return s
}

func newStallTestFileFan(t *testing.T) stallTestFan {
	t.Helper()
	dir := t.TempDir()
	s := stallTestFan{
		rpmPath: filepath.Join(dir, "rpm"),
		pwmPath: filepath.Join(dir, "pwm"),
	}
	s.setRpm(t, "0")
	require.NoError(t, os.WriteFile(s.pwmPath, []byte("0"), 0644))
	fan, err := fans.NewFan(configuration.FanConfig{
		ID:        "file",
		NeverStop: true,
		File: &configuration.FileFanConfig{
			Path:    s.pwmPath,
			RpmPath: s.rpmPath,
		},
	})
	require.NoError(t, err)
	s.fan = fan
	return s
}

func setupStallTestConfig(t *testing.T) {
	t.Helper()
	originalConfig := configuration.CurrentConfig
	t.Cleanup(func() {
		configuration.CurrentConfig = originalConfig
	})
	configuration.CurrentConfig.RpmRollingWindowSize = 10
	configuration.CurrentConfig.RpmPollingRate = stallTestRpmPollingRate
}

func newStallTestController(t *testing.T, fan fans.Fan) (*DefaultFanController, *util.FakeClock) {
	t.Helper()
	controller := newIdentityMappedController(fan, 0)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller.SetClock(clock)
	return controller, clock
}

// pollAndUpdate simulates one RPM polling period: the RPM monitor reads the fan, then the update loop runs.
func pollAndUpdate(t *testing.T, controller *DefaultFanController, clock *util.FakeClock) error {
	t.Helper()
	clock.Advance(stallTestRpmPollingRate)
	controller.measureRpm(controller.fan)
	return controller.UpdateFanSpeed()
}

func pollAndUpdateN(t *testing.T, controller *DefaultFanController, clock *util.FakeClock, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		require.NoError(t, pollAndUpdate(t, controller, clock))
	}
}

// A running fan stops: once the RPM average drops below the spin threshold, the minPwm offset is increased.
// Same behaviour for all fan types: the average is kept separately from the raw RPM value.
func TestFanController_NeverStop_StalledFanIncreasesMinPwm(t *testing.T) {
	tests := []struct {
		name   string
		newFan func(t *testing.T) stallTestFan
		minPwm int
	}{
		{"hwmon", func(t *testing.T) stallTestFan { return newStallTestHwMonFan(t, 20, 255) }, 20},
		{"file", newStallTestFileFan, fans.MinPwmValue},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			setupStallTestConfig(t)
			s := tt.newFan(t)
			controller, clock := newStallTestController(t, s.fan)
			s.setRpm(t, "1000")
			pollAndUpdateN(t, controller, clock, 20)
			assert.Equal(t, 1000.0, s.fan.GetRpmAvg())
			assert.Equal(t, tt.minPwm, s.pwm(t))

			// WHEN the fan stops
			s.setRpm(t, "0")
			// 1000 * 0.9^28 = 52.3 RPM: still above the spin threshold (50 RPM)
			pollAndUpdateN(t, controller, clock, 28)
			assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)
			// 1000 * 0.9^29 = 47.1 RPM: below the spin threshold
			pollAndUpdateN(t, controller, clock, 1)

			// THEN
			stats := controller.GetStatistics()
			assert.Equal(t, 1, stats.IncreasedMinPwmCount)
			assert.Equal(t, 1, stats.MinPwmOffset)
			assert.Equal(t, tt.minPwm+1, s.pwm(t))
		})
	}
}

// After an increase, the fan gets a few RPM polling periods to react before the next one.
func TestFanController_NeverStop_MinPwmIncreasesAreRateLimited(t *testing.T) {
	// GIVEN a fan that doesn't spin
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	controller, clock := newStallTestController(t, s.fan)
	// the first update sets minPwm, the stall is detected once the fan had time to spin up
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	assert.Equal(t, 1, controller.GetStatistics().IncreasedMinPwmCount)

	// WHEN the update loop runs more often than the RPM monitor
	for i := 0; i < 10; i++ {
		require.NoError(t, controller.UpdateFanSpeed())
	}
	// THEN
	assert.Equal(t, 1, controller.GetStatistics().IncreasedMinPwmCount)

	// WHEN less than minPwmIncreaseRpmPollingPeriods polling periods have passed
	pollAndUpdateN(t, controller, clock, minPwmIncreaseRpmPollingPeriods-1)
	// THEN
	assert.Equal(t, 1, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 21, s.pwm(t))

	// WHEN minPwmIncreaseRpmPollingPeriods polling periods have passed
	pollAndUpdateN(t, controller, clock, 1)
	// THEN
	assert.Equal(t, 2, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 22, s.pwm(t))

	// and so on
	pollAndUpdateN(t, controller, clock, 2*minPwmIncreaseRpmPollingPeriods)
	assert.Equal(t, 4, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 24, s.pwm(t))
}

// A fan that doesn't spin even at maxPwm stops the controller (after it had time to react to maxPwm).
func TestFanController_NeverStop_StalledAtMaxPwm(t *testing.T) {
	// GIVEN a fan that doesn't spin
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 22)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	pollAndUpdateN(t, controller, clock, minPwmIncreaseRpmPollingPeriods)
	assert.Equal(t, 2, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 22, s.pwm(t))

	// WHEN the fan had less than minPwmIncreaseRpmPollingPeriods polling periods to react to maxPwm
	pollAndUpdateN(t, controller, clock, minPwmIncreaseRpmPollingPeriods-1)

	// THEN
	err := pollAndUpdate(t, controller, clock)
	assert.ErrorIs(t, err, ErrFanStalledAtMaxPwm)
	assert.Equal(t, 2, controller.GetStatistics().IncreasedMinPwmCount)
}

// A stall of a fan with neverStop is counted once, however often its minPwm is raised, until the fan spins again.
func TestFanController_NeverStop_StallIsCountedOncePerStall(t *testing.T) {
	// GIVEN a running fan
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	controller, clock := newStallTestController(t, s.fan)
	s.setRpm(t, "1000")
	pollAndUpdateN(t, controller, clock, 20)
	require.Equal(t, 0, controller.GetStatistics().StallCount)

	// WHEN it stops, and its minPwm is raised several times
	s.setRpm(t, "0")
	pollAndUpdateN(t, controller, clock, 29+2*minPwmIncreaseRpmPollingPeriods)

	// THEN
	stats := controller.GetStatistics()
	require.Equal(t, 3, stats.IncreasedMinPwmCount)
	assert.Equal(t, 1, stats.StallCount)

	// WHEN it spins again, and stops again
	s.setRpm(t, "1000")
	pollAndUpdateN(t, controller, clock, 20)
	assert.Equal(t, 1, controller.GetStatistics().StallCount)
	s.setRpm(t, "0")
	pollAndUpdateN(t, controller, clock, 29)

	// THEN the second stall is counted as well
	stats = controller.GetStatistics()
	require.Equal(t, 4, stats.IncreasedMinPwmCount)
	assert.Equal(t, 2, stats.StallCount)
}

// A new Run (e.g. after a reload) counts a lasting stall of a fan with neverStop again.
func TestFanController_NeverStop_NewRunCountsALastingStallAgain(t *testing.T) {
	// GIVEN a fan that doesn't spin, whose stall was counted
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	require.Equal(t, 1, controller.GetStatistics().IncreasedMinPwmCount)
	require.Equal(t, 1, controller.GetStatistics().StallCount)

	// WHEN the controller runs again, and the fan still doesn't spin
	controller.resetRuntimeState()
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)

	// THEN
	stats := controller.GetStatistics()
	require.Equal(t, 2, stats.IncreasedMinPwmCount)
	assert.Equal(t, 2, stats.StallCount)
}

// A fan with neverStop that doesn't spin even at maxPwm counts as one stall.
func TestFanController_NeverStop_StallAtMaxPwmIsCounted(t *testing.T) {
	// GIVEN a fan that doesn't spin, with minPwm = maxPwm
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 22, 22)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, minPwmIncreaseRpmPollingPeriods)

	// WHEN
	err := pollAndUpdate(t, controller, clock)

	// THEN
	require.ErrorIs(t, err, ErrFanStalledAtMaxPwm)
	stats := controller.GetStatistics()
	assert.Equal(t, 0, stats.IncreasedMinPwmCount)
	assert.Equal(t, 1, stats.StallCount)
}

// A fan at standstill before fan2go takes control (e.g. a zero RPM mode) gets time to spin up at minPwm.
func TestFanController_NeverStop_FanStoppedAtStartGetsTimeToSpinUp(t *testing.T) {
	// GIVEN a fan at standstill, the first reading seeds the RPM average with 0
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	controller, clock := newStallTestController(t, s.fan)
	controller.measureRpm(s.fan)
	require.NoError(t, controller.UpdateFanSpeed())
	assert.Equal(t, 20, s.pwm(t))

	// WHEN the fan spins up within a few RPM polling periods
	pollAndUpdateN(t, controller, clock, 1)
	s.setRpm(t, "300")
	// 0 -> 30 -> 57 RPM average
	pollAndUpdateN(t, controller, clock, 2)
	assert.Equal(t, 57.0, s.fan.GetRpmAvg())
	pollAndUpdateN(t, controller, clock, 20)

	// THEN
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 20, s.pwm(t))
}

// A fan with neverStop whose RPM input reads 0 and was never seen working (e.g. no tach connected) is checked once:
// it gets the highest PWM value for a kick timeout. If it still reads 0, its minPwm isn't raised: no ramp to full
// speed and no hand-back of the fan.
func TestFanController_NeverStop_TachNeverSeenWorking_NoRaise(t *testing.T) {
	// GIVEN a file fan with neverStop whose RPM input always reads 0
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, minPwmIncreaseRpmPollingPeriods)
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))

	// WHEN it had time to react to its floor
	pollAndUpdateN(t, controller, clock, 1)

	// THEN it gets full speed for a kick timeout, then its floor again
	assert.Equal(t, 255, s.pwm(t))
	pollAndUpdateN(t, controller, clock, int(controller.kickStartTimeout()/stallTestRpmPollingRate)-1)
	assert.Equal(t, 255, s.pwm(t))
	pollAndUpdateN(t, controller, clock, 1)
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))

	// WHEN it runs on for long, still reading 0
	for i := 0; i < 1000; i++ {
		require.NoError(t, pollAndUpdate(t, controller, clock))
	}

	// THEN neither its minPwm is raised, nor is it checked again, nor counted as stalled
	stats := controller.GetStatistics()
	assert.Equal(t, 0, stats.IncreasedMinPwmCount)
	assert.Equal(t, 0, stats.StallCount)
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))
	assert.True(t, controller.neverStopNoTach)

	// WHEN the controller restarts after an error
	controller.resetRuntimeState()
	pollAndUpdateN(t, controller, clock, 20)

	// THEN it isn't checked at full speed again
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))
}

// A fan with neverStop that stands still and whose tach was never seen working, but works: the check at the highest
// PWM value starts the fan, and it gets its floor again. Its minPwm isn't raised.
func TestFanController_NeverStop_TachNeverSeenWorking_CheckStartsTheFan(t *testing.T) {
	// GIVEN a file fan with neverStop that stands still at its floor
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	require.Equal(t, 255, s.pwm(t))

	// WHEN it starts at full speed
	s.setRpm(t, "1500")
	pollAndUpdateN(t, controller, clock, 1)

	// THEN it gets its floor again
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))
	assert.False(t, controller.neverStopNoTach)
	assert.True(t, controller.tachIsCredible())

	// WHEN it keeps spinning at its floor
	s.setRpm(t, "600")
	pollAndUpdateN(t, controller, clock, 50)

	// THEN
	assert.Equal(t, fans.MinPwmValue, s.pwm(t))
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)
}

// With kickStart.mode: off (e.g. a pump), a fan with neverStop whose tach was never seen working gets no burst at the
// highest PWM value: its floor is raised step by step, as for a fan whose tach works, so a fan that doesn't start at
// its floor isn't left stopped.
func TestFanController_NeverStop_TachNeverSeenWorking_KickStartOff_RaisesTheFloor(t *testing.T) {
	// GIVEN a file fan with neverStop and kickStart.mode: off that stands still at its floor
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	config := s.fan.GetConfig()
	config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	s.fan.SetConfig(config)
	controller, clock := newStallTestController(t, s.fan)

	// WHEN it had time to react to its floor, and to two raises
	for i := 0; i < 1+3*minPwmIncreaseRpmPollingPeriods; i++ {
		require.NoError(t, pollAndUpdate(t, controller, clock))
		// THEN no burst
		require.Less(t, s.pwm(t), 255)
	}

	// THEN its floor was raised by 1 each time
	assert.Equal(t, fans.MinPwmValue+3, s.pwm(t))
	assert.Equal(t, 3, controller.GetStatistics().IncreasedMinPwmCount)
	assert.False(t, controller.neverStopNoTach)

	// WHEN it starts spinning
	s.setRpm(t, "800")
	pollAndUpdateN(t, controller, clock, 30)

	// THEN the floor isn't raised anymore
	assert.Equal(t, 3, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, fans.MinPwmValue+3, s.pwm(t))
}

// The fan gets its reaction period again when the probe ends: the stall detection doesn't act on the RPM average of
// the probe.
func TestFanController_NeverStop_TachProbeEndRestartsTheReactionPeriod(t *testing.T) {
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	require.Equal(t, 255, s.pwm(t))
	probeStart := controller.pwmFloorSetAt

	// WHEN the probe ends without a spinning reading
	pollAndUpdateN(t, controller, clock, int(controller.kickStartTimeout()/stallTestRpmPollingRate))
	require.Equal(t, fans.MinPwmValue, s.pwm(t))

	// THEN the reaction period starts at the end of the probe
	assert.Equal(t, clock.Now(), controller.pwmFloorSetAt)
	assert.True(t, controller.pwmFloorSetAt.After(probeStart))
}

// startTachProbe creates a file fan with neverStop whose RPM input reads 0 and was never seen working, and runs it
// until fan2go checks it at full speed (see startNeverStopTachProbe).
func startTachProbe(t *testing.T) (stallTestFan, *DefaultFanController, *util.FakeClock) {
	t.Helper()
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	controller, clock := newStallTestController(t, s.fan)
	pollAndUpdateN(t, controller, clock, 1+minPwmIncreaseRpmPollingPeriods)
	require.Equal(t, 255, s.pwm(t))
	require.False(t, controller.neverStopProbeUntil.IsZero())
	return s, controller, clock
}

// failCurve makes the curve of the controller fail for n RPM polling periods, then recover.
func failCurve(t *testing.T, controller *DefaultFanController, clock *util.FakeClock, n int) {
	t.Helper()
	curve := controller.getCurve().(MockCurve)
	curve.Err = errors.New("sensor stale")
	controller.UpdateCurve(curve)
	for i := 0; i < n; i++ {
		clock.Advance(stallTestRpmPollingRate)
		controller.measureRpm(controller.fan)
		require.Error(t, controller.UpdateFanSpeed())
	}
	curve.Err = nil
	controller.UpdateCurve(curve)
}

// A probe interrupted by a curve failure ends without a verdict: the fan gets its reaction period, and the probe runs
// again afterwards.
func TestFanController_NeverStop_TachProbeInterruptedByCurveFailure_RunsAgain(t *testing.T) {
	// GIVEN a probe at full speed
	s, controller, clock := startTachProbe(t)

	// WHEN the curve fails
	failCurve(t, controller, clock, 1)

	// THEN the probe ended without a verdict, and the reaction period starts at the failure
	assert.True(t, controller.neverStopProbeUntil.IsZero())
	assert.Equal(t, clock.Now(), controller.pwmFloorSetAt)
	assert.False(t, controller.neverStopNoTach)

	// WHEN the curve keeps failing until the probe would have ended, then recovers
	failCurve(t, controller, clock, 10)

	// THEN still no verdict, and the probe runs again after the reaction period
	assert.False(t, controller.neverStopNoTach)
	pollAndUpdateN(t, controller, clock, 2+minPwmIncreaseRpmPollingPeriods)
	assert.Equal(t, 255, s.pwm(t))
}

// A kick start supervision that sets the PWM value ends a probe without a verdict.
func TestFanController_NeverStop_TachProbeInterruptedBySupervision(t *testing.T) {
	// GIVEN a probe at full speed
	s, controller, clock := startTachProbe(t)

	// WHEN a kick start supervises the fan (at a target that spins it: its floor is 0)
	*controller.getCurve().(MockCurve).Value = 50
	controller.kick.phase = kickPhaseKicking
	controller.kick.since = clock.Now()
	controller.kick.kickLevel = 200
	clock.Advance(stallTestRpmPollingRate)
	require.NoError(t, controller.UpdateFanSpeed())
	require.Equal(t, 200, s.pwm(t))

	// THEN the probe ended without a verdict, and the fan gets its reaction period
	assert.True(t, controller.neverStopProbeUntil.IsZero())
	assert.Equal(t, clock.Now(), controller.pwmFloorSetAt)
	assert.False(t, controller.neverStopNoTach)
	assert.Equal(t, 1, controller.neverStopProbeAborts)
}

// A third party (here: a readback that lags behind the jump to full speed) doesn't abort the probe: it reaches a
// verdict.
func TestFanController_NeverStop_TachProbeWithLaggingReadback_ReachesAVerdict(t *testing.T) {
	// GIVEN a file fan with neverStop whose RPM input reads 0 and was never seen working, whose PWM reads 0 again after
	// each write of 255
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	controller, clock := newStallTestController(t, s.fan)

	// WHEN it runs
	for i := 0; i < 300 && !controller.neverStopNoTach; i++ {
		require.NoError(t, pollAndUpdate(t, controller, clock))
		if s.pwm(t) == 255 {
			require.NoError(t, os.WriteFile(s.pwmPath, []byte("0"), 0644))
		}
	}

	// THEN the probe ran to its end once
	assert.True(t, controller.neverStopNoTach)
	assert.Equal(t, 0, controller.neverStopProbeAborts)
}

// After maxNeverStopProbeAborts interrupted probes, the fan gets the step-by-step floor raise instead of another probe.
func TestFanController_NeverStop_TachProbeInterruptedTwice_RaisesTheFloor(t *testing.T) {
	// GIVEN a probe that was interrupted once, and runs again
	s, controller, clock := startTachProbe(t)
	failCurve(t, controller, clock, 1)
	pollAndUpdateN(t, controller, clock, 2+minPwmIncreaseRpmPollingPeriods)
	require.Equal(t, 255, s.pwm(t))

	// WHEN it is interrupted again
	failCurve(t, controller, clock, 1)

	// THEN no more probes: the floor is raised step by step
	assert.True(t, controller.neverStopProbeGaveUp)
	for i := 0; i < 2+3*minPwmIncreaseRpmPollingPeriods; i++ {
		require.NoError(t, pollAndUpdate(t, controller, clock))
		require.Less(t, s.pwm(t), 255)
	}
	assert.Positive(t, controller.GetStatistics().IncreasedMinPwmCount)
	assert.False(t, controller.neverStopNoTach)
}

// A failed RPM reading isn't a 0 RPM reading.
func TestFanController_NeverStop_RpmReadErrorsDontCauseAnIncrease(t *testing.T) {
	// GIVEN
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	controller, clock := newStallTestController(t, s.fan)
	s.setRpm(t, "1000")
	pollAndUpdateN(t, controller, clock, 5)

	// WHEN reading the RPM value fails, once and repeatedly
	s.setRpm(t, "not a number")
	pollAndUpdateN(t, controller, clock, 100)

	// THEN
	assert.Equal(t, 1000.0, s.fan.GetRpmAvg())
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 20, s.pwm(t))
}

// The RPM average starts with the first successful reading, and stall detection waits for it.
func TestFanController_NeverStop_RpmAvgIsSeededByFirstReading(t *testing.T) {
	// GIVEN a running fan, whose RPM average is 0 since it hasn't been measured yet
	setupStallTestConfig(t)
	s := newStallTestHwMonFan(t, 20, 255)
	s.setRpm(t, "1000")
	controller, clock := newStallTestController(t, s.fan)
	assert.Equal(t, 0.0, s.fan.GetRpmAvg())

	// WHEN the update loop runs before the RPM monitor
	for i := 0; i < 5; i++ {
		clock.Advance(stallTestRpmPollingRate)
		require.NoError(t, controller.UpdateFanSpeed())
	}
	// THEN
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)

	// WHEN the first reading fails
	s.setRpm(t, "not a number")
	controller.measureRpm(s.fan)
	require.NoError(t, controller.UpdateFanSpeed())
	// THEN
	assert.Equal(t, 0.0, s.fan.GetRpmAvg())
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)

	// WHEN the first successful reading arrives
	s.setRpm(t, "1000")
	controller.measureRpm(s.fan)
	// THEN it replaces the average instead of being blended into it
	assert.Equal(t, 1000.0, s.fan.GetRpmAvg())
	require.NoError(t, controller.UpdateFanSpeed())
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)

	// WHEN the next readings arrive
	s.setRpm(t, "0")
	controller.measureRpm(s.fan)
	// THEN they are blended into the average
	assert.Equal(t, 900.0, s.fan.GetRpmAvg())
}

// The RPM monitor seeds the RPM average while the update loop checks whether it has been seeded.
// Run with -race: each iteration uses a fresh controller, so the first measurement and an update overlap.
func TestFanController_NeverStop_RpmAvgSeedingIsSynchronized(t *testing.T) {
	setupStallTestConfig(t)
	for i := 0; i < 200; i++ {
		fan := &MockFan{
			ID:                     "fan",
			MinPWM:                 20,
			MaxPWM:                 255,
			RPM:                    0,
			shouldNeverStop:        true,
			useUnscaledCurveValues: true,
		}
		controller := newIdentityMappedController(fan, 0)
		lastTarget := 20
		controller.lastTarget = &lastTarget

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			controller.measureRpm(fan)
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = controller.UpdateFanSpeed()
		}()
		close(start)
		wg.Wait()
	}
}

// The stall check of fans without neverStop: warn and notify once when the fan doesn't spin although its target
// is at least its minPwm, log the recovery, and change neither the PWM value nor the state.

const stallCheckTestMinPwm = 20

// stallCheckTest is a hwmon fan without neverStop (minPwm 20, maxPwm 255) whose curve value can be changed,
// with a controller that records its notifications.
type stallCheckTest struct {
	stallTestFan
	controller    *DefaultFanController
	clock         *util.FakeClock
	curveValue    *float64
	notifications []string
}

func newStallCheckTest(t *testing.T, modify func(config *configuration.FanConfig)) *stallCheckTest {
	t.Helper()
	setupStallTestConfig(t)
	s := newStallTestHwMonFanWithConfig(t, stallCheckTestMinPwm, 255, func(config *configuration.FanConfig) {
		config.NeverStop = false
		if modify != nil {
			modify(config)
		}
	})
	return newStallCheckTestForFan(t, s)
}

func newStallCheckTestForFan(t *testing.T, s stallTestFan) *stallCheckTest {
	t.Helper()
	curveValue := 255.0
	controller := NewFanController(
		mockPersistence{hasSavedPwmData: true},
		s.fan,
		MockCurve{ID: "curve", Value: &curveValue},
		control_loop.NewDirectControlLoop(nil),
		time.Millisecond,
		false,
	)
	controller.pwmMapping = createOneToOnePwmMap()
	controller.setPwmToGetPwmMap, _ = util.InterpolateLinearlyInt(&map[int]int{0: 0, 255: 255}, 0, 255)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller.SetClock(clock)
	result := &stallCheckTest{stallTestFan: s, controller: controller, clock: clock, curveValue: &curveValue}
	controller.errorNotifier = func(title, format string, a ...any) {
		result.notifications = append(result.notifications, title+": "+fmt.Sprintf(format, a...))
	}
	return result
}

func (s *stallCheckTest) pollAndUpdateN(t *testing.T, n int) {
	t.Helper()
	pollAndUpdateN(t, s.controller, s.clock, n)
}

// spinThenStop lets the fan spin at maxPwm (so its tach is credible), then stops it until the average is
// just above the spin threshold: the next poll makes it a stall.
func (s *stallCheckTest) spinThenStop(t *testing.T) {
	t.Helper()
	s.setRpm(t, "1000")
	s.pollAndUpdateN(t, 10)
	s.setRpm(t, "0")
	// 1000 * 0.9^28 = 52.3 RPM: still above the spin threshold (50 RPM)
	s.pollAndUpdateN(t, 28)
	require.Empty(t, s.notifications)
}

func TestFanController_StallCheck_StallIsReportedOnceAndRecoveryIsLogged(t *testing.T) {
	// GIVEN a spinning fan that stops at maxPwm
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)

	// WHEN the average drops below the spin threshold, and the fan stays stopped
	s.pollAndUpdateN(t, 1)
	s.pollAndUpdateN(t, 50)

	// THEN the stall is reported once, and nothing else changes
	require.Len(t, s.notifications, 1)
	assert.Contains(t, s.notifications[0], "Fan Stalled: Fan hwmon doesn't spin: its avg. RPM is 47 at PWM 255 (minPwm 20)")
	assert.Equal(t, 1, s.controller.GetStatistics().StallCount)
	assert.Equal(t, 0, s.controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 255, s.pwm(t))
	assert.Equal(t, status.StateRunning, s.controller.GetStatus().State)

	// WHEN the fan spins again
	s.setRpm(t, "1000")
	recoveryLog := captureLog(t, func() {
		s.pollAndUpdateN(t, 1)
	})
	// THEN the recovery is logged
	assert.Contains(t, recoveryLog, "Fan hwmon is spinning again")

	// WHEN it stalls again: a new stall is reported
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 40)
	assert.Len(t, s.notifications, 2)
	assert.Equal(t, 2, s.controller.GetStatistics().StallCount)
}

func TestFanController_StallCheck_NoReportForATachNeverSeenSpinning(t *testing.T) {
	// GIVEN a fan whose RPM input always reads 0 (e.g. no tach connected) and that has no curve data
	s := newStallCheckTest(t, nil)

	// WHEN
	s.pollAndUpdateN(t, 50)

	// THEN
	assert.Empty(t, s.notifications)
	assert.Equal(t, 0, s.controller.GetStatistics().StallCount)

	// WHEN the curve data shows that the tach works
	require.NoError(t, s.fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 20: 300, 255: 1500}))
	s.pollAndUpdateN(t, 1)

	// THEN
	assert.Len(t, s.notifications, 1)
}

func TestFanController_StallCheck_FileAndCmdCurveDataDoesNotMakeTheTachCredible(t *testing.T) {
	// GIVEN a file fan whose RPM input always reads 0 (e.g. no tach connected). Its curve data is the fixed
	// linear curve of file and cmd fans, not a measurement.
	setupStallTestConfig(t)
	s := newStallTestFileFan(t)
	config := s.fan.GetConfig()
	config.NeverStop = false
	s.fan.SetConfig(config)
	require.NotNil(t, s.fan.GetFanRpmCurveData())
	test := newStallCheckTestForFan(t, s)

	// WHEN
	test.pollAndUpdateN(t, 50)

	// THEN no stall is reported
	assert.Empty(t, test.notifications)
	assert.Equal(t, 0, test.controller.GetStatistics().StallCount)

	// WHEN the RPM monitor reads a spinning fan once, and it stops
	test.setRpm(t, "1000")
	test.pollAndUpdateN(t, 10)
	test.setRpm(t, "0")
	test.pollAndUpdateN(t, 50)

	// THEN the stall is reported
	assert.Len(t, test.notifications, 1)
}

func TestFanController_StallCheck_NoCheckWhileTargetIsZero(t *testing.T) {
	// GIVEN a fan whose curve stops it
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)
	*s.curveValue = 0

	// WHEN
	s.pollAndUpdateN(t, 50)

	// THEN
	assert.Equal(t, 0, s.pwm(t))
	assert.Empty(t, s.notifications)
}

func TestFanController_StallCheck_FanGetsTimeToReactToANewTarget(t *testing.T) {
	// GIVEN a fan that stopped (target 0) and whose RPM average is 0
	s := newStallCheckTest(t, nil)
	s.setRpm(t, "1000")
	s.pollAndUpdateN(t, 5)
	*s.curveValue = 0
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 60)
	require.Empty(t, s.notifications)

	// WHEN the target alternates at minPwm: the fan gets time to react to every change
	for i := 0; i < 20; i++ {
		*s.curveValue = float64(1 + i%2)
		s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods-1)
	}
	// THEN
	assert.Empty(t, s.notifications)

	// WHEN the target stays at minPwm, until the fan had time to react
	*s.curveValue = 1
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods)
	assert.Empty(t, s.notifications)
	s.pollAndUpdateN(t, 1)

	// THEN
	require.Len(t, s.notifications, 1)
	assert.Contains(t, s.notifications[0], "at PWM 20 (minPwm 20)")
}

func TestFanController_StallCheck_TargetChangesAboveMinPwmDontRestartTheReactionTime(t *testing.T) {
	// GIVEN a fan that stopped at maxPwm
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)

	// WHEN the target changes above minPwm on every update
	for i := 0; i < 2; i++ {
		*s.curveValue = float64(200 + i)
		s.pollAndUpdateN(t, 1)
	}
	// THEN the stall is reported nevertheless
	assert.Len(t, s.notifications, 1)
}

func TestFanController_StallCheck_SlowSpinUpIsNotAStall(t *testing.T) {
	// GIVEN a fan at standstill with a credible tach
	s := newStallCheckTest(t, nil)
	s.setRpm(t, "1000")
	s.pollAndUpdateN(t, 5)
	*s.curveValue = 0
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 60)

	// WHEN it spins up slowly at minPwm: the average stays below 50 RPM after the reaction time
	*s.curveValue = 1
	s.pollAndUpdateN(t, 1)
	s.setRpm(t, "100")
	// 0 -> 10 -> 19 -> 27.1 RPM average
	s.pollAndUpdateN(t, 3)
	assert.Less(t, s.fan.GetRpmAvg(), 50.0)
	s.pollAndUpdateN(t, 10)

	// THEN its last reading shows it spinning, so it is not reported
	assert.Empty(t, s.notifications)
}

func TestFanController_StallCheck_PwmMapToZeroIsNotChecked(t *testing.T) {
	// GIVEN a fan whose pwmMap maps its targets to 0
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)
	for i := range s.controller.pwmMapping {
		s.controller.pwmMapping[i] = 0
	}

	// WHEN
	s.pollAndUpdateN(t, 50)

	// THEN
	assert.Empty(t, s.notifications)
}

func TestFanController_StallCheck_NeverStopFansUseTheirOwnStallHandling(t *testing.T) {
	// GIVEN a fan with neverStop (and the stall check enabled explicitly)
	setupStallTestConfig(t)
	s := newStallTestHwMonFanWithConfig(t, 20, 255, func(config *configuration.FanConfig) {
		config.SanityCheck.FanStalled.Enabled.SetOverride(true)
	})
	test := newStallCheckTestForFan(t, s)
	*test.curveValue = 0
	test.spinThenStop(t)

	// WHEN it stalls
	test.pollAndUpdateN(t, 1)

	// THEN only the minPwm offset is increased, as before, and nothing is notified. The stall is counted once.
	assert.Equal(t, 1, test.controller.GetStatistics().IncreasedMinPwmCount)
	assert.Equal(t, 21, test.pwm(t))
	assert.Equal(t, 1, test.controller.GetStatistics().StallCount)
	assert.Empty(t, test.notifications)
}

func TestFanController_StallCheck_ConfigSwitch(t *testing.T) {
	tests := []struct {
		name       string
		enabled    *bool
		wantReport bool
	}{
		{"default", nil, true},
		{"disabled", boolPtr(false), false},
		{"enabled", boolPtr(true), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			test := newStallCheckTest(t, func(config *configuration.FanConfig) {
				if tt.enabled != nil {
					config.SanityCheck.FanStalled.Enabled = configuration.DefaultTrueBool{
						Optional: configuration.Optional[bool]{Value: *tt.enabled, Present: true},
					}
				}
			})

			// WHEN the fan stalls
			test.spinThenStop(t)
			test.pollAndUpdateN(t, 5)

			// THEN
			if tt.wantReport {
				assert.Len(t, test.notifications, 1)
			} else {
				assert.Empty(t, test.notifications)
			}
		})
	}
}

// Fans without an RPM sensor are never checked.
func TestFanController_StallCheck_FanWithoutRpmSensorIsNotChecked(t *testing.T) {
	setupStallTestConfig(t)
	dir := t.TempDir()
	pwmPath := filepath.Join(dir, "pwm")
	require.NoError(t, os.WriteFile(pwmPath, []byte("0"), 0644))
	fan, err := fans.NewFan(configuration.FanConfig{ID: "file", File: &configuration.FileFanConfig{Path: pwmPath}})
	require.NoError(t, err)
	test := newStallCheckTestForFan(t, stallTestFan{fan: fan, pwmPath: pwmPath})
	require.NoError(t, fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 255: 1500}))

	for i := 0; i < 50; i++ {
		test.clock.Advance(stallTestRpmPollingRate)
		require.NoError(t, test.controller.UpdateFanSpeed())
	}

	assert.Empty(t, test.notifications)
}

func boolPtr(b bool) *bool {
	return &b
}

// A new Run starts over: a lasting stall is reported again, and the tach has to be seen working again.
func TestFanController_StallCheck_ResetRuntimeState(t *testing.T) {
	// GIVEN a reported stall
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)
	s.pollAndUpdateN(t, 1)
	require.Len(t, s.notifications, 1)

	// WHEN the controller runs again (e.g. after a reload), and the fan still doesn't spin
	s.controller.resetRuntimeState()
	s.pollAndUpdateN(t, 20)
	// THEN the tach wasn't seen working in this run (and there is no curve data): no report
	assert.Len(t, s.notifications, 1)
	assert.False(t, s.controller.rpmSpinSeen.Load())

	// WHEN the curve data shows that the tach works: the stall is reported again
	require.NoError(t, s.fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 20: 300, 255: 1500}))
	s.pollAndUpdateN(t, 1)
	assert.Len(t, s.notifications, 2)
}

// After a curve failure, the fan gets the full reaction period again (it may have been handed back and stopped).
func TestFanController_StallCheck_CurveFailureRestartsTheReactionPeriod(t *testing.T) {
	// GIVEN a fan whose RPM average is just above the threshold
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)

	// WHEN the curve fails, then recovers while the fan is still stopped
	failing := s.controller.getCurve().(MockCurve)
	failing.Err = errors.New("sensor stale")
	s.controller.UpdateCurve(failing)
	s.clock.Advance(stallTestRpmPollingRate)
	s.controller.measureRpm(s.fan)
	require.Error(t, s.controller.UpdateFanSpeed())
	failing.Err = nil
	s.controller.UpdateCurve(failing)
	// only the stall notifications count here
	s.notifications = nil

	// THEN it isn't reported before it had time to react: the period starts with the first update after the failure
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods)
	assert.Empty(t, s.notifications)
	s.pollAndUpdateN(t, 1)
	assert.Len(t, s.notifications, 1)
}

// A third party that changes the PWM value may have stopped the fan: it gets the full reaction period again.
func TestFanController_StallCheck_ThirdPartyPwmChangeRestartsTheReactionPeriod(t *testing.T) {
	// GIVEN a fan whose RPM average is just above the threshold
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)

	// WHEN a third party sets PWM 0 (found and restored on the first update)
	require.NoError(t, os.WriteFile(s.pwmPath, []byte("0"), 0644))
	s.pollAndUpdateN(t, 1)

	// THEN
	assert.Empty(t, s.notifications)
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods-1)
	assert.Empty(t, s.notifications)
	s.pollAndUpdateN(t, 1)
	assert.Len(t, s.notifications, 1)
}

// A target that couldn't be written isn't checked, and restarts the reaction period.
func TestFanController_StallCheck_FailedWriteIsNotChecked(t *testing.T) {
	// GIVEN a fan whose RPM average is just above the threshold
	s := newStallCheckTest(t, nil)
	s.spinThenStop(t)
	s.controller.errorNotifier = func(title, format string, a ...any) {
		s.notifications = append(s.notifications, title)
	}

	// WHEN writing the PWM value fails (the pwm file is a directory now)
	require.NoError(t, os.Remove(s.pwmPath))
	require.NoError(t, os.Mkdir(s.pwmPath, 0755))
	for i := 0; i < 5; i++ {
		s.clock.Advance(stallTestRpmPollingRate)
		s.controller.measureRpm(s.fan)
		_ = s.controller.UpdateFanSpeed()
	}

	// THEN
	assert.Empty(t, s.notifications)
	assert.True(t, s.controller.stallCheckSince.IsZero())
}

// A failing RPM sensor freezes the average and the last reading: no report while it fails.
func TestFanController_StallCheck_NoReportWhileReadingTheRpmFails(t *testing.T) {
	// GIVEN a stopped fan (target 0) with a credible tach
	s := newStallCheckTest(t, func(config *configuration.FanConfig) {
		// the stall check itself, without the kick start that supervises the start
		config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	})
	s.setRpm(t, "1000")
	s.pollAndUpdateN(t, 5)
	*s.curveValue = 0
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 60)

	// WHEN reading the RPM fails, and the target rises
	s.setRpm(t, "not a number")
	*s.curveValue = 255
	s.pollAndUpdateN(t, 10)

	// THEN
	assert.Empty(t, s.notifications)

	// WHEN reading works again and shows a stopped fan
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 1)
	assert.Len(t, s.notifications, 1)
}

// With useUnscaledCurveValues, a curve value of 0 stops the fan and isn't checked. One below minPwm is raised to
// minPwm and is checked like one at minPwm.
func TestFanController_StallCheck_UnscaledCurveValues(t *testing.T) {
	// GIVEN
	s := newStallCheckTest(t, func(config *configuration.FanConfig) {
		config.UseUnscaledCurveValues = true
		// the stall check itself, without the kick that would start the fan first
		config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	})
	s.spinThenStop(t)

	// WHEN the curve value is 0
	*s.curveValue = 0
	s.pollAndUpdateN(t, 20)
	// THEN
	assert.Equal(t, 0, s.pwm(t))
	assert.Empty(t, s.notifications)

	// WHEN it is below minPwm
	*s.curveValue = stallCheckTestMinPwm - 1
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods+1)
	// THEN
	assert.Equal(t, stallCheckTestMinPwm, s.pwm(t))
	assert.Len(t, s.notifications, 1)
}

// With minPwm 0, the floor is 1: a change from 1 restarts the reaction period.
func TestFanController_StallCheck_FloorIsAtLeastOne(t *testing.T) {
	// GIVEN a stopped fan with minPwm 0 and target 1, that had time to react
	s := newStallCheckTest(t, func(config *configuration.FanConfig) {
		zero := 0
		config.MinPwm = &zero
		config.UseUnscaledCurveValues = true
		// the stall check itself, without the kick that would start the fan first
		config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	})
	s.setRpm(t, "1000")
	s.pollAndUpdateN(t, 5)
	*s.curveValue = 0
	s.setRpm(t, "0")
	s.pollAndUpdateN(t, 60)
	*s.curveValue = 1
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods-1)

	// WHEN the target changes from 1 to 5
	*s.curveValue = 5
	s.pollAndUpdateN(t, minPwmIncreaseRpmPollingPeriods)
	// THEN the reaction period started again with the change (without the restart, it would be reported by now)
	assert.Empty(t, s.notifications)
	s.pollAndUpdateN(t, 1)
	assert.Len(t, s.notifications, 1)
}
