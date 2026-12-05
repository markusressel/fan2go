package controller

import (
	"context"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/control_loop"
	"github.com/stretchr/testify/assert"
)

const unscaledBelowMinPwmWarning = "is below minPwm"

// mockFanWithConfig is a MockFan whose config is changed by modify, e.g. to make it a file or cmd fan
type mockFanWithConfig struct {
	*MockFan
	modify func(config *configuration.FanConfig)
}

func (fan *mockFanWithConfig) GetConfig() configuration.FanConfig {
	config := fan.MockFan.GetConfig()
	fan.modify(&config)
	return config
}

func newUnscaledWarningTestController(t *testing.T, fan *MockFan, curveValue *float64, modify func(config *configuration.FanConfig)) *DefaultFanController {
	t.Helper()
	controller := &DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
		curve:       MockCurve{ID: "MC", Value: curveValue},
		controlLoop: control_loop.NewDirectControlLoop(nil),
	}
	if modify != nil {
		controller.fan = &mockFanWithConfig{MockFan: fan, modify: modify}
	}
	assert.NoError(t, controller.computeFanSpecificMappings(context.Background()))
	return controller
}

func newUnscaledWarningTestFan(neverStop bool, unscaled bool) *MockFan {
	return &MockFan{
		ID:                     "fan",
		PWM:                    0,
		RPM:                    100,
		MinPWM:                 30,
		MaxPWM:                 255,
		shouldNeverStop:        neverStop,
		useUnscaledCurveValues: unscaled,
	}
}

// An unscaled curve value between 1 and minPwm - 1 stops an hwmon fan: this is logged once, and the written PWM
// value stays 0.
func TestFanController_UnscaledValueBelowMinPwm_WarnsOnce(t *testing.T) {
	// GIVEN
	fan := newUnscaledWarningTestFan(false, true)
	curveValue := 20.0
	controller := newUnscaledWarningTestController(t, fan, &curveValue, nil)

	// WHEN
	log := captureLog(t, func() {
		for i := 0; i < 5; i++ {
			tryUpdateFanSpeed(t, controller)
			assertPwm(t, 0, fan)
		}
		curveValue = 25
		tryUpdateFanSpeed(t, controller)
		assertPwm(t, 0, fan)
	})

	// THEN
	assert.Equal(t, 1, countOccurrences(log, unscaledBelowMinPwmWarning), log)
	assert.Contains(t, log, "Fan fan: curve value 20 is below minPwm 30, so the fan is stopped (useUnscaledCurveValues). "+
		"Set neverStop: true to keep it spinning at minPwm, or use curve values of at least 30.")

	// WHEN minPwm changes
	fan.MinPWM = 40
	log = captureLog(t, func() {
		tryUpdateFanSpeed(t, controller)
		tryUpdateFanSpeed(t, controller)
	})

	// THEN it is logged again, once
	assertPwm(t, 0, fan)
	assert.Equal(t, 1, countOccurrences(log, "curve value 25 is below minPwm 40"), log)
}

func TestFanController_UnscaledValueBelowMinPwm_NoWarning(t *testing.T) {
	for _, tc := range []struct {
		name       string
		neverStop  bool
		unscaled   bool
		curveValue float64
		modify     func(config *configuration.FanConfig)
		expected   int
	}{
		{name: "curve value 0", unscaled: true, curveValue: 0, expected: 0},
		{name: "curve value at minPwm", unscaled: true, curveValue: 30, expected: 30},
		{name: "neverStop", neverStop: true, unscaled: true, curveValue: 20, expected: 30},
		{name: "scaled", curveValue: 20, expected: 30 + 17},
		{name: "file fan", unscaled: true, curveValue: 20, expected: 30, modify: func(config *configuration.FanConfig) {
			config.File = &configuration.FileFanConfig{}
		}},
		{name: "cmd fan", unscaled: true, curveValue: 20, expected: 30, modify: func(config *configuration.FanConfig) {
			config.Cmd = &configuration.CmdFanConfig{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// GIVEN
			fan := newUnscaledWarningTestFan(tc.neverStop, tc.unscaled)
			curveValue := tc.curveValue
			controller := newUnscaledWarningTestController(t, fan, &curveValue, tc.modify)

			// WHEN
			log := captureLog(t, func() {
				tryUpdateFanSpeed(t, controller)
				tryUpdateFanSpeed(t, controller)
			})

			// THEN
			assertPwm(t, tc.expected, fan)
			assert.NotContains(t, log, unscaledBelowMinPwmWarning)
		})
	}
}
