//go:build !disable_nvml

package fans

import (
	"testing"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newMockNvidiaFan returns an nvidia fan whose device is a fake that records the written speeds (percent) and
// reports speed as the current speed (percent).
func newMockNvidiaFan(speed uint32) (*NvidiaFan, *[]int) {
	var written []int
	device := &mock.Device{
		SetFanSpeed_v2Func: func(fan int, speed int) nvml.Return {
			written = append(written, speed)
			return nvml.SUCCESS
		},
		GetFanSpeed_v2Func: func(fan int) (uint32, nvml.Return) {
			return speed, nvml.SUCCESS
		},
		SetFanControlPolicyFunc: func(fan int, policy nvml.FanControlPolicy) nvml.Return {
			return nvml.SUCCESS
		},
	}
	fan := &NvidiaFan{
		Index:  1,
		Config: configuration.FanConfig{ID: "gpu", Nvidia: &configuration.NvidiaFanConfig{Index: 1}},
		device: device,
	}
	return fan, &written
}

func TestNvidiaFan_SetPwm_ConvertsToPercent(t *testing.T) {
	// GIVEN
	fan, written := newMockNvidiaFan(0)

	// WHEN
	for _, pwm := range []int{0, 1, 100, 128, 254, 255} {
		require.NoError(t, fan.SetPwm(pwm))
	}

	// THEN: 255 is 100 %, any value above 0 is at least 1 %
	assert.Equal(t, []int{0, 1, 40, 51, 100, 100}, *written)
}

func TestNvidiaFan_GetPwm_ConvertsFromPercent(t *testing.T) {
	for percent, want := range map[uint32]int{0: 0, 30: 76, 100: 255} {
		fan, _ := newMockNvidiaFan(percent)

		pwm, err := fan.GetPwm()

		require.NoError(t, err)
		assert.Equal(t, want, pwm, "percent %d", percent)
	}
}

func TestNvidiaFan_DefaultPwmBoundaries_AreTheFullRange(t *testing.T) {
	fan, _ := newMockNvidiaFan(0)

	assert.Equal(t, MinPwmValue, fan.GetMinPwm())
	assert.Equal(t, MaxPwmValue, fan.GetStartPwm())
	assert.Equal(t, MaxPwmValue, fan.GetMaxPwm())
	assert.Equal(t, MaxPwmValue, FullRangeMaxPwm(fan))
	assert.Equal(t, MaxPwmValue, FailSafeMaxPwm(fan))
}

func TestNvidiaFan_SetMaxPwm_IsNotLimitedTo100(t *testing.T) {
	fan, _ := newMockNvidiaFan(0)

	fan.SetMaxPwm(200, false)

	assert.Equal(t, 200, fan.GetMaxPwm())
}

func TestNvidiaFan_SetControlModePwm_WritesStartPwmInPercent(t *testing.T) {
	// GIVEN: a fan without a startPwm, so the start is full speed
	fan, written := newMockNvidiaFan(0)

	// WHEN
	require.NoError(t, fan.SetControlMode(ControlModePWM))

	// THEN
	assert.Equal(t, []int{100}, *written)
}

// GetPwm keeps the value it read, so LastReadings (the push API) and the REST API show it without reading NVML.
func TestNvidiaFan_GetPwm_KeepsLastReading(t *testing.T) {
	fan, _ := newMockNvidiaFan(30)
	assert.Equal(t, LastReadings{}, LastReadingsOf(fan))

	pwm, err := fan.GetPwm()

	require.NoError(t, err)
	assert.Equal(t, LastReadings{Pwm: pwm}, LastReadingsOf(fan))
}

func TestNvidiaFan_SetControlMode_PwmAfterDisabled(t *testing.T) {
	for _, mode := range []ControlMode{ControlModePWM, ControlModeAutomatic} {
		// GIVEN: a fan that was set to full speed (ControlModeDisabled) before
		fan, _ := newMockNvidiaFan(100)
		device := fan.device.(*mock.Device)
		device.GetFanControlPolicy_v2Func = func(fan int) (nvml.FanControlPolicy, nvml.Return) {
			return nvml.FAN_POLICY_MANUAL, nvml.SUCCESS
		}
		device.SetDefaultFanSpeed_v2Func = func(fan int) nvml.Return { return nvml.SUCCESS }
		require.NoError(t, fan.SetControlMode(ControlModeDisabled))

		// WHEN
		require.NoError(t, fan.SetControlMode(mode))

		// THEN: a manual policy is PWM control again, not the emulated full speed
		got, err := fan.GetControlMode()
		require.NoError(t, err)
		assert.Equal(t, ControlModePWM, got, "after switching to mode %d", mode)
	}
}
