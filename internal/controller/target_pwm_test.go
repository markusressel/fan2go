package controller

import (
	"context"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTargetPwmTestController(t *testing.T, fan *MockFan) *DefaultFanController {
	t.Helper()
	controller := &DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}
	require.NoError(t, controller.computeFanSpecificMappings(context.Background()))
	return controller
}

func TestFanController_GetTargetPwm_UnknownUntilSet(t *testing.T) {
	controller := newTargetPwmTestController(t, &MockFan{ID: "fan", speedCurve: &LinearFan})

	_, ok := controller.GetTargetPwm()

	assert.False(t, ok)
}

func TestFanController_GetTargetPwm_IsTargetBeforePwmMap(t *testing.T) {
	// GIVEN a fan with a pwmMap that maps target 100 to raw value 39
	fan := &MockFan{
		ID:         "fan",
		speedCurve: &LinearFan,
		PwmMap: func() *configuration.PwmMapConfig {
			pts := configuration.PwmMapValuesConfig(PwmMapForFanWithLimitedRange)
			return &configuration.PwmMapConfig{Values: &pts}
		}(),
	}
	controller := newTargetPwmTestController(t, fan)

	// WHEN
	require.NoError(t, controller.setTargetPwm(100))

	// THEN
	target, ok := controller.GetTargetPwm()
	assert.True(t, ok)
	assert.Equal(t, 100, target)
	assert.Equal(t, 39, fan.PWM)
}

func TestFanController_GetTargetPwm_FanAlreadyAtTarget(t *testing.T) {
	// GIVEN a fan that already runs at the target, so setTargetPwm doesn't write it again
	fan := &MockFan{ID: "fan", PWM: 0, speedCurve: &LinearFan}
	controller := newTargetPwmTestController(t, fan)
	fan.PWM = 100

	// WHEN
	require.NoError(t, controller.setTargetPwm(100))

	// THEN
	target, ok := controller.GetTargetPwm()
	assert.True(t, ok)
	assert.Equal(t, 100, target)
}

func TestFanController_GetTargetPwm_NotUpdatedWhenWriteFails(t *testing.T) {
	// GIVEN a fan that was set to 100 successfully
	fan := &MockFan{ID: "fan", speedCurve: &LinearFan}
	controller := newTargetPwmTestController(t, fan)
	require.NoError(t, controller.setTargetPwm(100))

	// WHEN writing the next value fails
	fan.setPwmAlwaysFails = true
	err := controller.setTargetPwm(200)

	// THEN the last successfully set value is kept
	assert.Error(t, err)
	target, ok := controller.GetTargetPwm()
	assert.True(t, ok)
	assert.Equal(t, 100, target)
}
