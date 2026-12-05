package controller

import (
	"context"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/control_loop"
	"github.com/stretchr/testify/assert"
)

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

func newUnscaledTestController(t *testing.T, fan *MockFan, curveValue *float64, modify func(config *configuration.FanConfig)) *DefaultFanController {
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

// An unscaled curve value between 1 and minPwm - 1 is raised to minPwm for every fan type, only 0 stops the fan
// (unless neverStop is set).
func TestFanController_UnscaledValueBelowMinPwm_IsRaisedToMinPwm(t *testing.T) {
	fanTypes := []struct {
		name   string
		modify func(config *configuration.FanConfig)
	}{
		{name: "hwmon fan", modify: func(config *configuration.FanConfig) {
			config.HwMon = &configuration.HwMonFanConfig{}
		}},
		{name: "nvidia fan", modify: func(config *configuration.FanConfig) {
			config.Nvidia = &configuration.NvidiaFanConfig{}
		}},
		{name: "file fan", modify: func(config *configuration.FanConfig) {
			config.File = &configuration.FileFanConfig{}
		}},
		{name: "cmd fan", modify: func(config *configuration.FanConfig) {
			config.Cmd = &configuration.CmdFanConfig{}
		}},
	}
	cases := []struct {
		name       string
		neverStop  bool
		unscaled   bool
		curveValue float64
		expected   int
	}{
		{name: "curve value 0", unscaled: true, curveValue: 0, expected: 0},
		{name: "curve value 1", unscaled: true, curveValue: 1, expected: 30},
		{name: "curve value below minPwm", unscaled: true, curveValue: 20, expected: 30},
		{name: "curve value at minPwm", unscaled: true, curveValue: 30, expected: 30},
		{name: "curve value above minPwm", unscaled: true, curveValue: 31, expected: 31},
		{name: "neverStop", neverStop: true, unscaled: true, curveValue: 20, expected: 30},
		{name: "neverStop, curve value 0", neverStop: true, unscaled: true, curveValue: 0, expected: 30},
		{name: "scaled", curveValue: 20, expected: 30 + 17},
	}
	for _, fanType := range fanTypes {
		for _, tc := range cases {
			t.Run(fanType.name+"/"+tc.name, func(t *testing.T) {
				// GIVEN
				fan := &MockFan{
					ID:                     "fan",
					PWM:                    0,
					RPM:                    100,
					MinPWM:                 30,
					MaxPWM:                 255,
					shouldNeverStop:        tc.neverStop,
					useUnscaledCurveValues: tc.unscaled,
				}
				curveValue := tc.curveValue
				controller := newUnscaledTestController(t, fan, &curveValue, fanType.modify)

				// WHEN
				tryUpdateFanSpeed(t, controller)
				tryUpdateFanSpeed(t, controller)

				// THEN
				assertPwm(t, tc.expected, fan)
			})
		}
	}
}
