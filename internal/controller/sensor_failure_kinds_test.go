package controller

import (
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file run a fan with the default onSensorFailure (restore) on real curves, driven by the
// curve evaluator, through every kind of failure that makes a curve fail.

const (
	failureKindsStaleTimeout = time.Second
	// sensorFailureRecoveryHold with failureKindsStaleTimeout
	failureKindsRecoveryHold = 2 * failureKindsStaleTimeout
	failureKindsTick         = 100 * time.Millisecond
)

type failureKindsTest struct {
	t          *testing.T
	clock      *util.FakeClock
	reg        *registry.Registry
	sensor     *sensors.HwmonSensor
	evaluator  *curves.CurveEvaluator
	controller *DefaultFanController
	fan        *panickingFan
	notified   []string
}

// newFailureKindsTest creates the sensor "sensor" (with a reading of 50°C, unless unread), the given curves
// and a fan (automatic mode before fan2go takes it over, PWM 100, default onSensorFailure) that uses fanCurve.
// fan2go has taken manual control of the fan, like Run does.
func newFailureKindsTest(t *testing.T, unread bool, fanCurve string, configs ...configuration.CurveConfig) *failureKindsTest {
	fan := newPanickingFan()
	return newFailureKindsTestFor(t, fan, fan, unread, fanCurve, configs...)
}

// newFailureKindsTestFor is newFailureKindsTest for the given fan; controlled is the fan the controller
// controls (fan, or a wrapper of it).
func newFailureKindsTestFor(t *testing.T, fan *panickingFan, controlled fans.Fan, unread bool, fanCurve string, configs ...configuration.CurveConfig) *failureKindsTest {
	t.Cleanup(setUpRunTestConfig(time.Hour))
	staleTimeout := configuration.UnitDuration(failureKindsStaleTimeout)
	configuration.CurrentConfig.SensorStaleTimeout = &staleTimeout

	test := &failureKindsTest{t: t, clock: util.NewFakeClock(time.Unix(1000, 0)), reg: registry.NewRegistry()}
	test.sensor = &sensors.HwmonSensor{Config: configuration.SensorConfig{ID: "sensor"}}
	if !unread {
		test.recordTemp(50)
	}
	test.reg.RegisterSensor(test.sensor)
	var all []curves.SpeedCurve
	for _, config := range configs {
		curve, err := curves.NewSpeedCurve(config)
		require.NoError(t, err)
		test.reg.RegisterCurve(curve)
		all = append(all, curve)
	}
	evaluator, err := curves.NewCurveEvaluator(all, failureKindsTick)
	require.NoError(t, err)
	evaluator.SetClock(test.clock)
	test.evaluator = evaluator

	curve, ok := test.reg.GetCurve(fanCurve)
	require.True(t, ok)
	test.fan = fan
	test.controller = newRunTestController(controlled, curve, failureKindsTick, test.clock)
	test.controller.pwmMapping = createOneToOnePwmMap()
	test.controller.setPwmToGetPwmMap, _ = util.InterpolateLinearlyInt(&map[int]int{0: 0, 255: 255}, 0, 255)
	test.controller.errorNotifier = func(title, format string, a ...any) {
		test.notified = append(test.notified, fmt.Sprintf(format, a...))
	}
	// like Run
	require.NoError(t, test.controller.storeCurrentFanState())
	require.NoError(t, takeManualControl(controlled))
	test.controller.restoreOnce = &sync.Once{}
	return test
}

// recordTemp records a new reading of the sensor at the current time, like the sensor monitor.
func (test *failureKindsTest) recordTemp(celsius float64) {
	test.sensor.SetMovingAvg(celsius * 1000)
	test.sensor.RecordReading(sensors.Reading{Value: celsius * 1000, Time: test.clock.Now()})
}

// cycle runs one evaluator cycle and one fan update, and advances the time by one tick afterwards.
// With fresh, the sensor gets a new reading of 50°C first.
func (test *failureKindsTest) cycle(fresh bool) error {
	if fresh {
		test.recordTemp(50)
	}
	test.evaluator.RunCycle()
	err := test.controller.UpdateFanSpeed()
	test.clock.Advance(failureKindsTick)
	return err
}

// assertHandedBack asserts that the fan was handed back to automatic control once, and nothing else was
// written to it since then.
func (test *failureKindsTest) assertHandedBack(errorPart string) {
	test.t.Helper()
	assert.Equal(test.t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, test.fan.getControlModeWrites())
	assert.Equal(test.t, fans.ControlModeAutomatic, test.fan.ControlMode)
	assertState(test.t, test.controller, status.StateSensorFailureRestored, errorPart)
	require.Len(test.t, test.notified, 1)
	assert.Contains(test.t, test.notified[0], "handed the fan back (onSensorFailure: restore)")
}

// assertResumesAfterHold lets the sensor deliver fresh readings, and asserts that fan2go takes manual control
// again only after sensorFailureRecoveryHold, and controls the fan by its curve then.
func (test *failureKindsTest) assertResumesAfterHold() {
	test.t.Helper()
	writes := test.fan.getWrites()
	for elapsed := time.Duration(0); elapsed < failureKindsRecoveryHold; elapsed += failureKindsTick {
		require.NoError(test.t, test.cycle(true))
		require.Equal(test.t, writes, test.fan.getWrites(), "fan2go doesn't write to the fan during the hold time")
		assertState(test.t, test.controller, status.StateSensorFailureRestored, "once it stays evaluable")
	}
	require.NoError(test.t, test.cycle(true))
	assert.Equal(test.t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic, fans.ControlModePWM}, test.fan.getControlModeWrites())
	assertState(test.t, test.controller, status.StateRunning, "")
	pwm, _ := test.fan.GetPwm()
	assert.Equal(test.t, int(math.Round(test.controller.getCurve().CurrentValue())), pwm)
	assert.Len(test.t, test.notified, 1, "the recovery is not notified")
}

var (
	failureKindsLinear = configuration.CurveConfig{ID: "linear", Linear: &configuration.LinearCurveConfig{
		Sensor: "sensor", Steps: map[int]float64{40: 60, 80: 200},
	}}
	failureKindsPid = configuration.CurveConfig{ID: "pid", PID: &configuration.PidCurveConfig{
		Sensor: "sensor", SetPoint: 40, P: -5, I: 0, D: 0,
	}}
)

func TestSensorFailure_Default_StaleSensor_RestoresAndResumes(t *testing.T) {
	test := newFailureKindsTest(t, false, "linear", failureKindsLinear)
	require.NoError(t, test.cycle(true))
	require.Equal(t, 95, test.fan.PWM)

	// WHEN: the sensor delivers no reading for longer than sensorStaleTimeout
	var err error
	for elapsed := time.Duration(0); elapsed <= failureKindsStaleTimeout+failureKindsTick; elapsed += failureKindsTick {
		err = test.cycle(false)
	}

	// THEN
	assert.ErrorIs(t, err, sensors.ErrSensorStale)
	test.assertHandedBack("sensor value is stale")
	test.assertResumesAfterHold()
}

func TestSensorFailure_Default_SensorUnreadAtStartup_RestoresAndResumes(t *testing.T) {
	test := newFailureKindsTest(t, true, "linear", failureKindsLinear)

	// WHEN: the first update finds no reading of the sensor
	err := test.cycle(false)

	// THEN
	assert.ErrorIs(t, err, sensors.ErrSensorStale)
	test.assertHandedBack("sensor value is stale")
	test.assertResumesAfterHold()
}

// A curve that fails for another reason than its own sensor: a function curve whose sub-curve uses a
// sensor that doesn't exist (e.g. one that was skipped at startup).
func TestSensorFailure_Default_CurveEvaluationError_RestoresAndStaysHandedBack(t *testing.T) {
	test := newFailureKindsTest(t, false, "function",
		failureKindsLinear,
		configuration.CurveConfig{ID: "missing", Linear: &configuration.LinearCurveConfig{
			Sensor: "missing", Steps: map[int]float64{40: 60, 80: 200},
		}},
		configuration.CurveConfig{ID: "function", Function: &configuration.FunctionCurveConfig{
			Type: configuration.FunctionMaximum, Curves: []string{"linear", "missing"},
		}},
	)

	err := test.cycle(true)

	assert.ErrorIs(t, err, ErrCurveEvaluation)
	test.assertHandedBack("sensor not found with id 'missing'")
	// the failure lasts: the fan stays handed back, without further writes or notifications
	for i := 0; i < 50; i++ {
		assert.ErrorIs(t, test.cycle(true), ErrCurveEvaluation)
	}
	test.assertHandedBack("sensor not found with id 'missing'")

	// WHEN: the sensor exists again
	missing := &sensors.HwmonSensor{Config: configuration.SensorConfig{ID: "missing"}}
	test.reg.RegisterSensor(missing)
	missing.SetMovingAvg(50000)
	missing.RecordReading(sensors.Reading{Value: 50000, Time: test.clock.Now().Add(time.Hour)})

	// THEN
	test.assertResumesAfterHold()
}

func TestSensorFailure_Default_NonFiniteSensorValue_RestoresAndResumes(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			test := newFailureKindsTest(t, false, "linear", failureKindsLinear)
			require.NoError(t, test.cycle(true))

			// WHEN: the sensor records a non-finite value (the sensor monitor never does, this is the safety net)
			test.sensor.RecordReading(sensors.Reading{Value: value, Time: test.clock.Now()})
			err := test.cycle(false)

			// THEN
			assert.ErrorIs(t, err, util.ErrNotFinite)
			test.assertHandedBack("not a finite number")
			test.assertResumesAfterHold()
		})
	}
}

func TestSensorFailure_Default_PidCurveError_RestoresAndResumes(t *testing.T) {
	test := newFailureKindsTest(t, false, "pid", failureKindsPid)
	require.NoError(t, test.cycle(true))
	require.NoError(t, test.cycle(true))

	// WHEN: the sensor of the PID curve becomes stale
	var err error
	for elapsed := time.Duration(0); elapsed <= failureKindsStaleTimeout+failureKindsTick; elapsed += failureKindsTick {
		err = test.cycle(false)
	}

	// THEN
	assert.ErrorIs(t, err, sensors.ErrSensorStale)
	test.assertHandedBack("curve pid")
	test.assertResumesAfterHold()
}

// A sensor that only delivers a reading now and then is fresh for sensorStaleTimeout after each reading.
// The fan stays handed back instead of switching its control mode back and forth on every reading.
func TestSensorFailure_Default_FlappingSensor_StaysHandedBack(t *testing.T) {
	test := newFailureKindsTest(t, false, "linear", failureKindsLinear)
	require.NoError(t, test.cycle(true))

	// WHEN: the sensor delivers a single reading every 1.5 x sensorStaleTimeout
	readingInterval := failureKindsStaleTimeout * 3 / 2
	var lastReading time.Time
	for elapsed := time.Duration(0); elapsed < 20*readingInterval; elapsed += failureKindsTick {
		fresh := test.clock.Now().Sub(lastReading) >= readingInterval
		if fresh {
			lastReading = test.clock.Now()
		}
		_ = test.cycle(fresh)
	}

	// THEN: the fan was handed back once, and fan2go never took it over again
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, test.fan.getControlModeWrites())
	assert.Equal(t, status.StateSensorFailureRestored, test.controller.GetStatus().State)
	assert.Len(t, test.notified, 1)

	// WHEN: the sensor delivers readings regularly again
	// THEN: control resumes after the hold time
	test.assertResumesAfterHold()
}

// The hold time starts over with every failure: the curve has to be evaluable without interruption.
func TestSensorFailure_Default_FailureDuringHold_StartsTheHoldOver(t *testing.T) {
	test := newFailureKindsTest(t, true, "linear", failureKindsLinear)
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)
	test.assertHandedBack("sensor value is stale")

	// the curve can be evaluated for almost the hold time, then fails once
	for elapsed := time.Duration(0); elapsed < failureKindsRecoveryHold-failureKindsTick; elapsed += failureKindsTick {
		require.NoError(t, test.cycle(true))
	}
	test.sensor.RecordReading(sensors.Reading{Value: math.NaN(), Time: test.clock.Now()})
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)
	test.assertHandedBack("not a finite number")

	// THEN: the full hold time applies again
	test.assertResumesAfterHold()
}

// A fan whose original control mode is manual (e.g. the BIOS left it at 30%) would only get that fixed PWM value
// back, which doesn't cool when the temperature rises. The default sets it to its max PWM instead.
func TestSensorFailure_Default_OriginalModeManual_FallsBackToMax(t *testing.T) {
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	fan.PWM = 77
	fan.MaxPWM = 200
	test := newFailureKindsTestFor(t, fan, fan, false, "linear", failureKindsLinear)
	require.NoError(t, test.cycle(true))

	// WHEN
	test.sensor.RecordReading(sensors.Reading{Value: math.NaN(), Time: test.clock.Now()})
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)

	// THEN: max PWM, not the original 77, and fan2go keeps it there while the failure lasts
	assert.Equal(t, 200, fan.PWM)
	assertState(t, test.controller, status.StateSensorFailureMax, "not a finite number")
	require.Len(t, test.notified, 1)
	assert.Contains(t, test.notified[0], "set it to its max PWM instead (onSensorFailure: restore)")
	fan.PWM = 77
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)
	assert.Equal(t, 200, fan.PWM)
	// the restore writes the original mode and PWM value first, the max PWM follows in the same update
	assert.Equal(t, []string{"mode", "pwm", "mode", "pwm", "pwm", "pwm"}, fan.getWrites())

	// WHEN: the curve recovers, control resumes at once (the control mode didn't change, so there is no hold time)
	require.NoError(t, test.cycle(true))
	assert.Equal(t, 95, fan.PWM)
	assertState(t, test.controller, status.StateRunning, "")
}

// If the original state of the fan was never captured, the fan is set to its max PWM.
func TestSensorFailure_Default_OriginalStateUnknown_FallsBackToMax(t *testing.T) {
	fan := newPanickingFan()
	fan.MaxPWM = 200
	test := newFailureKindsTestFor(t, fan, fan, false, "linear", failureKindsLinear)
	test.controller.originalFanState = nil
	require.NoError(t, test.cycle(true))

	test.sensor.RecordReading(sensors.Reading{Value: math.NaN(), Time: test.clock.Now()})
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)

	assert.Equal(t, 200, fan.PWM)
	assertState(t, test.controller, status.StateSensorFailureMax, "not a finite number")
}

// autoModeFailingFan is a panickingFan that rejects automatic control.
type autoModeFailingFan struct {
	*panickingFan
}

func (fan *autoModeFailingFan) SetControlMode(mode fans.ControlMode) error {
	if mode == fans.ControlModeAutomatic {
		return fmt.Errorf("can't set automatic mode")
	}
	return fan.panickingFan.SetControlMode(mode)
}

// If the original control mode can't be written back, the restore sets the fan to full speed, and fan2go keeps
// controlling it like onSensorFailure: max: the control mode didn't change, so nobody else keeps it at a safe speed.
func TestSensorFailure_Default_RestoreFails_SetsFullSpeed(t *testing.T) {
	// failsDuringFailure lets the restore fail, and returns the test in the failure state
	failsDuringFailure := func(t *testing.T) (*failureKindsTest, *panickingFan) {
		fan := newPanickingFan()
		fan.MaxPWM = 200
		test := newFailureKindsTestFor(t, fan, &autoModeFailingFan{fan}, false, "linear", failureKindsLinear)
		require.NoError(t, test.cycle(true))

		test.sensor.RecordReading(sensors.Reading{Value: math.NaN(), Time: test.clock.Now()})
		require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)
		return test, fan
	}

	t.Run("fail-safe speed", func(t *testing.T) {
		test, fan := failsDuringFailure(t)

		// THEN: the restore wrote full speed, then the fail-safe speed (the configured maxPwm) followed
		assert.Equal(t, fans.ControlModePWM, fan.ControlMode)
		assert.Equal(t, 200, fan.PWM)
		assertState(t, test.controller, status.StateSensorFailureMax, "not a finite number")
		require.Len(t, test.notified, 1)
		assert.Contains(t, test.notified[0], "set it to its max PWM instead (onSensorFailure: restore)")
	})

	t.Run("third party lowers PWM after the failed mode write", func(t *testing.T) {
		test, fan := failsDuringFailure(t)

		// WHEN: e.g. the EC or another tool lowers the PWM value while the failure lasts
		fan.PWM = 30
		require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)

		// THEN: fan2go sets the fail-safe speed again
		assert.Equal(t, 200, fan.PWM)
		assertState(t, test.controller, status.StateSensorFailureMax, "not a finite number")
	})

	t.Run("exit after the failed mode write", func(t *testing.T) {
		test, fan := failsDuringFailure(t)
		fan.PWM = 30

		// WHEN: fan2go exits while the failure lasts
		test.controller.restoreControlModeOnce()

		// THEN: the exit restores the fan again (full speed, because automatic mode still can't be set)
		assert.Equal(t, fans.ControlModePWM, fan.ControlMode)
		assert.Equal(t, fans.MaxPwmValue, fan.PWM)
	})
}

// kickStartOffFan is a panickingFan with kickStart off.
type kickStartOffFan struct {
	*panickingFan
}

func (fan *kickStartOffFan) GetConfig() configuration.FanConfig {
	config := fan.panickingFan.GetConfig()
	config.KickStart = &configuration.KickStartConfig{Mode: configuration.KickStartOff}
	return config
}

// The BIOS may stop a neverStop fan while it is handed back. After fan2go takes control again, the fan gets the
// full reaction period to spin up before its minPwm is raised, like at startup.
func TestSensorFailure_Default_NeverStopFanStoppedWhileHandedBack_GetsTimeToSpinUp(t *testing.T) {
	fan := newPanickingFan()
	fan.MinPWM = 20
	fan.shouldNeverStop = true
	test := newFailureKindsTestFor(t, fan, &kickStartOffFan{fan}, false, "linear", failureKindsLinear)
	configuration.CurrentConfig.RpmPollingRate = failureKindsTick
	test.controller.measureRpm(fan)
	// the fan spins under fan2go's control for longer than the reaction period
	for i := 0; i < 2*minPwmIncreaseRpmPollingPeriods; i++ {
		require.NoError(t, test.cycle(true))
	}

	// the curve fails, the fan is handed back, and the BIOS stops it
	test.sensor.RecordReading(sensors.Reading{Value: math.NaN(), Time: test.clock.Now()})
	require.ErrorIs(t, test.cycle(false), ErrCurveEvaluation)
	test.assertHandedBack("not a finite number")
	fan.RPM = 0

	// WHEN: fan2go takes control again after the hold time
	for elapsed := time.Duration(0); elapsed <= failureKindsRecoveryHold; elapsed += failureKindsTick {
		require.NoError(t, test.cycle(true))
	}
	assertState(t, test.controller, status.StateRunning, "")

	// THEN: the fan (still at 0 RPM) gets the reaction period before its minPwm is raised
	for i := 0; i < minPwmIncreaseRpmPollingPeriods-1; i++ {
		require.NoError(t, test.cycle(true))
	}
	assert.Equal(t, 0, test.controller.GetStatistics().IncreasedMinPwmCount)
}
