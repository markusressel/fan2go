package controller

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/control_loop"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newNonFiniteTestController returns a controller for a fan with minPwm 20 and maxPwm 200 (the fail-safe speed),
// whose curve returns *value, with the given direct control loop options and a fake clock.
func newNonFiniteTestController(t *testing.T, value *float64, unscaled bool, options control_loop.DirectControlLoopOptions) (*DefaultFanController, *MockFan, *util.FakeClock) {
	t.Helper()
	fan := &MockFan{ID: "fan", PWM: 0, RPM: 100, MinPWM: 20, MaxPWM: 200, useUnscaledCurveValues: unscaled}
	clock := util.NewFakeClock(time.Unix(1000, 0))
	c := &DefaultFanController{
		persistence:   mockPersistence{},
		fan:           fan,
		updateRate:    time.Duration(100),
		curve:         MockCurve{ID: "curve", Value: value},
		controlLoop:   control_loop.NewDirectControlLoopWithOptions(options),
		clock:         clock,
		errorNotifier: func(title, format string, a ...any) {},
	}
	require.NoError(t, c.computeFanSpecificMappings(context.Background()))
	return c, fan, clock
}

// defaultDirectOptions are the options of the default direct control algorithm (timeConstant 2s, deadband 1%).
var defaultDirectOptions = control_loop.DirectControlLoopOptions{TimeConstant: 2 * time.Second, Deadband: 2.55}

// A NaN curve value is a curve failure: the fan goes to its fail-safe speed. Before, it froze the filter state
// of the default direct control loop, so the PWM stayed at its last value forever, even after the curve
// returned 255.
func TestUpdateFanSpeed_NaNCurveValue_FailsSafeAndDoesNotFreezeTheDirectLoop(t *testing.T) {
	value := 50.0
	c, fan, clock := newNonFiniteTestController(t, &value, false, defaultDirectOptions)
	require.NoError(t, c.UpdateFanSpeed())
	pwmAt50 := fan.PWM
	require.Less(t, pwmAt50, 200)

	// WHEN: the curve returns NaN
	value = math.NaN()
	err := c.UpdateFanSpeed()

	// THEN: it is a curve failure, the fan runs at its fail-safe speed
	assert.ErrorIs(t, err, ErrCurveEvaluation)
	assert.ErrorIs(t, err, util.ErrNotFinite)
	assert.Equal(t, 200, fan.PWM)
	assert.Equal(t, status.StateSensorFailureMax, c.GetStatus().State)

	// WHEN: the curve returns 255
	value = 255
	for i := 0; i < 50; i++ {
		clock.Advance(300 * time.Millisecond)
		require.NoError(t, c.UpdateFanSpeed())
	}
	// THEN: the fan stays at its max speed
	assert.Equal(t, 200, fan.PWM)

	// WHEN: the curve returns 50 again
	value = 50
	for i := 0; i < 100; i++ {
		clock.Advance(300 * time.Millisecond)
		require.NoError(t, c.UpdateFanSpeed())
	}
	// THEN: the loop is not frozen, the fan follows the curve again
	assert.Equal(t, pwmAt50, fan.PWM)
}

// With useUnscaledCurveValues, NaN and -Inf became int(math.Round(x)) = math.MinInt64, which the pwmMap
// mapped to PWM 0: the fan stopped. Now every non-finite value is a curve failure, the fan goes to its
// fail-safe speed.
func TestUpdateFanSpeed_NonFiniteCurveValue_Unscaled_NeverStopsTheFan(t *testing.T) {
	for name, nonFinite := range map[string]float64{"NaN": math.NaN(), "-Inf": math.Inf(-1), "+Inf": math.Inf(1)} {
		for optionsName, options := range map[string]control_loop.DirectControlLoopOptions{
			"default":     defaultDirectOptions,
			"passthrough": {},
		} {
			t.Run(name+"/"+optionsName, func(t *testing.T) {
				value := 150.0
				c, fan, _ := newNonFiniteTestController(t, &value, true, options)
				require.NoError(t, c.UpdateFanSpeed())
				require.Equal(t, 150, fan.PWM)

				// WHEN
				value = nonFinite
				err := c.UpdateFanSpeed()

				// THEN
				assert.ErrorIs(t, err, ErrCurveEvaluation)
				assert.Equal(t, 200, fan.PWM)
			})
		}
	}
}

// nanControlLoop is a control loop that returns NaN, to test the safety net of calculateTargetSpeed.
type nanControlLoop struct {
	resets int
}

func (l *nanControlLoop) Cycle(now time.Time, target float64) float64 { return math.NaN() }
func (l *nanControlLoop) Reset()                                      { l.resets++ }
func (l *nanControlLoop) Preset(value float64)                        {}

// A non-finite output of the control loop is a failure too: the fan goes to its fail-safe speed, and the loop
// is reset.
func TestUpdateFanSpeed_NaNControlLoopOutput_FailsSafe(t *testing.T) {
	for _, unscaled := range []bool{false, true} {
		value := 50.0
		c, fan, _ := newNonFiniteTestController(t, &value, unscaled, control_loop.DirectControlLoopOptions{})
		require.NoError(t, c.UpdateFanSpeed())
		loop := &nanControlLoop{}
		c.controlLoop = loop

		// WHEN
		err := c.UpdateFanSpeed()

		// THEN
		assert.ErrorIs(t, err, ErrCurveEvaluation, "unscaled: %v", unscaled)
		assert.ErrorIs(t, err, util.ErrNotFinite, "unscaled: %v", unscaled)
		assert.Equal(t, 200, fan.PWM, "unscaled: %v", unscaled)
		assert.Equal(t, 1, loop.resets, "unscaled: %v", unscaled)
	}
}
