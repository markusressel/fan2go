package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSensorWaitTimeout = 10 * time.Second

// pwmRecordingFan is a panickingFan that records the PWM values written to it
type pwmRecordingFan struct {
	*panickingFan
	mu        sync.Mutex
	pwmValues []int
}

func (fan *pwmRecordingFan) SetPwm(pwm int) error {
	fan.mu.Lock()
	fan.pwmValues = append(fan.pwmValues, pwm)
	fan.mu.Unlock()
	return fan.panickingFan.SetPwm(pwm)
}

func (fan *pwmRecordingFan) getPwmValues() []int {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return append([]int{}, fan.pwmValues...)
}

// sensorWaitTest runs a controller (see sensorFailureTest) whose curve can't be evaluated when Run starts, and waits
// until the controller waits for it.
type sensorWaitTest struct {
	fan        *pwmRecordingFan
	curve      *switchableCurve
	clock      *util.FakeClock
	controller *DefaultFanController
	cancel     context.CancelFunc
	done       <-chan error
}

func startSensorWaitTest(t *testing.T, onSensorFailure configuration.OnSensorFailureAction) *sensorWaitTest {
	t.Cleanup(setUpRunTestConfig(time.Hour))
	configuration.CurrentConfig.FanController.SensorWaitTimeout = configuration.UnitDuration(testSensorWaitTimeout)
	test := &sensorWaitTest{}
	test.fan = &pwmRecordingFan{panickingFan: newPanickingFan()}
	test.fan.MaxPWM = 200
	test.fan.onSensorFailure = onSensorFailure
	test.curve = &switchableCurve{value: 50, err: errStale}
	test.clock = util.NewFakeClock(time.Unix(1000, 0))
	test.controller = newRunTestController(test.fan, test.curve, time.Millisecond, test.clock)
	ctx, cancel := context.WithCancel(context.Background())
	test.cancel = cancel
	runDone := startRun(test.controller, ctx)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- <-runDone
		close(finished)
	}()
	test.done = done
	// before the config is restored (cleanups run in reverse order): Run reads it
	t.Cleanup(func() {
		cancel()
		<-finished
	})

	// sensor warm-up
	test.clock.BlockUntil(1)
	test.clock.Advance(defaultStartupSensorWarmup + configuration.CurrentConfig.TempSensorPollingRate)
	// the ticker and the timeout of the wait
	test.clock.BlockUntil(2)
	assertState(t, test.controller, status.StateWaitingForSensors, "sensor value is stale")
	return test
}

// assertFanUntouched checks that the fan is still in the state it had before Run started
func (test *sensorWaitTest) assertFanUntouched(t *testing.T) {
	t.Helper()
	pwm, err := test.fan.GetPwm()
	require.NoError(t, err)
	assert.Equal(t, 100, pwm)
	mode, err := test.fan.GetControlMode()
	require.NoError(t, err)
	assert.Equal(t, fans.ControlModeAutomatic, mode)
}

// awaitPwm advances the clock until the fan has the given PWM value
func (test *sensorWaitTest) awaitPwm(t *testing.T, pwm int) {
	t.Helper()
	require.Eventually(t, func() bool {
		test.clock.Advance(50 * time.Millisecond)
		current, _ := test.fan.GetPwm()
		return current == pwm
	}, 5*time.Second, time.Millisecond, "fan PWM never became %d", pwm)
}

// The curve can't be evaluated when the controller starts (e.g. a sensor whose device appears late during boot): the
// controller leaves the fan alone, and takes control once the curve gives a value, without applying onSensorFailure.
func TestFanController_SensorWait_CurveRecovers_TakesControlWithoutMaxPwm(t *testing.T) {
	test := startSensorWaitTest(t, configuration.OnSensorFailureMax)
	test.clock.Advance(testSensorWaitTimeout / 2)
	test.assertFanUntouched(t)

	// WHEN
	test.curve.set(50, nil)

	// THEN
	test.awaitPwm(t, 50)
	assertState(t, test.controller, status.StateRunning, "")
	assert.NotContains(t, test.fan.getPwmValues(), 200, "the fan was set to its max PWM")
}

// The curve still can't be evaluated after sensorWaitTimeout: the controller takes control of the fan, and
// onSensorFailure: max applies.
func TestFanController_SensorWait_Timeout_AppliesOnSensorFailureMax(t *testing.T) {
	test := startSensorWaitTest(t, configuration.OnSensorFailureMax)

	// WHEN
	test.clock.Advance(testSensorWaitTimeout)

	// THEN
	test.awaitPwm(t, 200)
	assertState(t, test.controller, status.StateSensorFailureMax, "sensor value is stale")
}

// The curve still can't be evaluated after sensorWaitTimeout, with the default onSensorFailure (restore): the
// controller hands the fan back, without driving it to its max PWM.
func TestFanController_SensorWait_Timeout_DefaultRestoresFan(t *testing.T) {
	test := startSensorWaitTest(t, "")

	// WHEN
	test.clock.Advance(testSensorWaitTimeout)

	// THEN
	require.Eventually(t, func() bool {
		test.clock.Advance(50 * time.Millisecond)
		return test.controller.GetStatus().State == status.StateSensorFailureRestored
	}, 5*time.Second, time.Millisecond, "the fan was never handed back")
	assertState(t, test.controller, status.StateSensorFailureRestored, "sensor value is stale")
	// handed back: in the state it had before Run started
	test.assertFanUntouched(t)
	assert.NotContains(t, test.fan.getPwmValues(), 200, "the fan was set to its max PWM")
}

// The daemon stops while the controller waits: Run returns without touching the fan.
func TestFanController_SensorWait_Cancelled_LeavesFanUntouched(t *testing.T) {
	test := startSensorWaitTest(t, configuration.OnSensorFailureMax)

	// WHEN
	test.cancel()

	// THEN
	assert.ErrorIs(t, awaitRun(t, test.done), context.Canceled)
	test.assertFanUntouched(t)
	assert.Empty(t, test.fan.getWrites())
	assertState(t, test.controller, status.StateStopped, "")
}
