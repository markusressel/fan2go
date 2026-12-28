package fans

import (
	"math"
	"os/exec"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
)

// The commands of these tests set RunAsRoot, so that they run as the user running the tests, also as root, where the
// user fan2go may not exist.
func getEchoPath() string {
	// unlikely to fail
	p, _ := exec.LookPath("echo")
	return p
}

func TestCmdFan_NewFan(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}

	// WHEN
	fan, err := NewFan(config)

	// THEN
	assert.NoError(t, err)
	assert.NotNil(t, fan)
}

func TestCmdFan_GetId(t *testing.T) {
	// GIVEN
	id := "test"
	config := configuration.FanConfig{
		ID:  id,
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetId()

	// THEN
	assert.Equal(t, id, result)
}

func TestCmdFan_GetStartPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetStartPwm()

	// THEN
	assert.Equal(t, 1, result)
}

func TestCmdFan_SetStartPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	fan.SetStartPwm(1, false)

	// THEN
	result := fan.GetStartPwm()
	// Note: CmdFan does not support setting the start PWM value
	assert.Equal(t, 1, result)
}

func TestCmdFan_GetMinPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetMinPwm()

	// THEN
	assert.Equal(t, MinPwmValue, result)
}

func TestCmdFan_SetMinPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	fan.SetMinPwm(0, false)

	// THEN
	result := fan.GetMinPwm()
	// Note: CmdFan does not support setting the min PWM value
	assert.Equal(t, MinPwmValue, result)
}

func TestCmdFan_GetMaxPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetMaxPwm()

	// THEN
	assert.Equal(t, MaxPwmValue, result)
}

func TestCmdFan_SetMaxPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	fan.SetMaxPwm(100, false)

	// THEN
	result := fan.GetMaxPwm()
	// Note: CmdFan does not support setting the max PWM value
	assert.Equal(t, MaxPwmValue, result)
}

func TestCmdFan_GetRpm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"1000"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 1000, result)
}

func TestCmdFan_GetRpm_CommandError(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      "/usr/bin/does_not_exist",
				RunAsRoot: true,
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN
	assert.Error(t, err)
	assert.Equal(t, 0, result)
}

func TestCmdFan_GetRpm_ParseError(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"not_a_number"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN
	assert.Error(t, err)
	assert.Equal(t, 0, result)
}

func TestCmdFan_GetRpm_NoSupport(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN: an error, not 0 (a stopped fan)
	assert.Error(t, err)
	assert.Equal(t, 0, result)
	assert.Nil(t, LastReadingsOf(fan).Rpm, "unknown")
}

func TestCmdFan_GetRpm_Timeout(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      "/usr/bin/sleep",
				RunAsRoot: true,
				Args:      []string{"5"},
				Timeout:   configuration.UnitDuration(50 * time.Millisecond),
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	start := time.Now()
	result, err := fan.GetRpm()

	// THEN: the configured timeout is used instead of the 2 s default
	assert.Error(t, err)
	assert.Equal(t, 0, result)
	assert.Less(t, time.Since(start), 1*time.Second)
}

func TestCmdFan_GetPwm_Timeout(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetPwm: &configuration.ExecConfig{
				Exec:      "/usr/bin/sleep",
				RunAsRoot: true,
				Args:      []string{"5"},
				Timeout:   configuration.UnitDuration(50 * time.Millisecond),
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	start := time.Now()
	result, err := fan.GetPwm()

	// THEN: the configured timeout is used instead of the 2 s default
	assert.Error(t, err)
	assert.Equal(t, 0, result)
	assert.Less(t, time.Since(start), 1*time.Second)
}

func TestCmdFan_GetRpmAvg(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"1000"},
			},
		},
	}
	fan, _ := NewFan(config)
	fan.SetRpmAvg(1234.5)

	// WHEN
	rpm, err := fan.GetRpm()
	result := fan.GetRpmAvg()

	// THEN
	// reading the raw RPM value doesn't change the average, which is kept by the fan controller
	assert.NoError(t, err)
	assert.Equal(t, 1000, rpm)
	assert.Equal(t, 1234.5, result)
}

func TestCmdFan_SetRpmAvg(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	fan.SetRpmAvg(1000.5)

	// THEN
	result := fan.GetRpmAvg()
	assert.Equal(t, 1000.5, result)
}

func TestCmdFan_GetPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetPwm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"255"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetPwm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 255, result)
}

func TestCmdFan_SetPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			SetPwm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"%pwm%"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	err := fan.SetPwm(255)

	// THEN
	assert.NoError(t, err)
}

func TestCmdFan_SetPwm_Error(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			SetPwm: &configuration.ExecConfig{
				Exec:      "/usr/bin/does_not_exist",
				RunAsRoot: true,
				Args:      []string{"%pwm%"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	err := fan.SetPwm(255)

	// THEN
	assert.Error(t, err)
}

func TestCmdFan_SetPwm_Timeout(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			SetPwm: &configuration.ExecConfig{
				Exec:      "/usr/bin/sleep",
				RunAsRoot: true,
				Args:      []string{"5"},
				Timeout:   configuration.UnitDuration(50 * time.Millisecond),
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	start := time.Now()
	err := fan.SetPwm(255)

	// THEN: the configured timeout is used instead of the 2 s default
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 1*time.Second)
}

func TestCmdFan_GetFanCurveData(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	var interpolated, err = util.InterpolateLinearly(&map[int]float64{0: 0, 255: 255}, 0, 255)
	assert.NoError(t, err)

	// WHEN
	result := fan.GetFanRpmCurveData()

	// THEN
	assert.Equal(t, &interpolated, result)
}

func TestCmdFan_AttachFanCurveData(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	err := fan.AttachFanRpmCurveData(nil)

	// THEN
	assert.NoError(t, err)
}

func TestCmdFan_GetCurveId(t *testing.T) {
	// GIVEN
	curveId := "curveId"
	config := configuration.FanConfig{
		Curve: curveId,
		Cmd:   &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetCurveId()

	// THEN
	assert.Equal(t, curveId, result)
}

func TestCmdFan_ShouldNeverStop(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		NeverStop: true,
		Cmd:       &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.ShouldNeverStop()

	// THEN
	assert.True(t, result)
}

func TestCmdFan_GetControlMode(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetControlMode()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, ControlModePWM, result)
}

func TestCmdFan_SetPwmEnabled(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	err := fan.SetControlMode(ControlModeAutomatic)

	// THEN
	assert.NoError(t, err)
	result, err := fan.GetControlMode()
	assert.NoError(t, err)
	// without a setMode command, a cmd fan is always in manual mode
	assert.Equal(t, ControlModePWM, result)
}

func TestCmdFan_Supports_ControlModeWrite(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureControlModeWrite)

	// THEN
	assert.False(t, result)
}

func TestCmdFan_Supports_RpmSensor_False(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.False(t, result)
}

func TestCmdFan_Supports_RpmSensor_True(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{
			GetRpm: &configuration.ExecConfig{
				Exec:      getEchoPath(),
				RunAsRoot: true,
				Args:      []string{"1000"},
			},
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.True(t, result)
}

// "NaN" and "Inf" are not RPM or PWM values: int() would turn them into an arbitrary value
// (e.g. math.MinInt64).
func TestCmdFan_GetRpmAndGetPwm_NonFiniteOutputIsAnError(t *testing.T) {
	for _, output := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity"} {
		// GIVEN
		exec := &configuration.ExecConfig{RunAsRoot: true, Exec: getEchoPath(), Args: []string{output}}
		config := configuration.FanConfig{
			Cmd: &configuration.CmdFanConfig{GetRpm: exec, GetPwm: exec},
		}
		fan, _ := NewFan(config)

		// WHEN
		rpm, rpmErr := fan.GetRpm()
		pwm, pwmErr := fan.GetPwm()

		// THEN
		assert.ErrorIs(t, rpmErr, util.ErrNotFinite, output)
		assert.Equal(t, 0, rpm, output)
		assert.ErrorIs(t, pwmErr, util.ErrNotFinite, output)
		assert.Equal(t, 0, pwm, output)
	}
}

// A value out of range is a failed read: int() of a huge value is arbitrary (e.g. math.MinInt64 for 1e20).
func TestCmdFan_GetRpmAndGetPwm_OutOfRangeOutputIsAnError(t *testing.T) {
	newFan := func(rpmOutput, pwmOutput string) Fan {
		config := configuration.FanConfig{
			Cmd: &configuration.CmdFanConfig{
				GetRpm: &configuration.ExecConfig{RunAsRoot: true, Exec: getEchoPath(), Args: []string{rpmOutput}},
				GetPwm: &configuration.ExecConfig{RunAsRoot: true, Exec: getEchoPath(), Args: []string{pwmOutput}},
			},
		}
		fan, _ := NewFan(config)
		return fan
	}

	for _, output := range []string{"-1", "2147483648", "1e20", "-1e20"} {
		rpm, err := newFan(output, "0").GetRpm()
		assert.Error(t, err, output)
		assert.Equal(t, 0, rpm, output)
	}
	for _, output := range []string{"-1", "256", "1e20", "-1e20"} {
		pwm, err := newFan("0", output).GetPwm()
		assert.Error(t, err, output)
		assert.Equal(t, 0, pwm, output)
	}

	// the bounds are valid
	for output, expected := range map[string]int{"0": 0, "2147483647": math.MaxInt32} {
		rpm, err := newFan(output, "0").GetRpm()
		assert.NoError(t, err, output)
		assert.Equal(t, expected, rpm, output)
	}
	for output, expected := range map[string]int{"0": 0, "255": 255} {
		pwm, err := newFan("0", output).GetPwm()
		assert.NoError(t, err, output)
		assert.Equal(t, expected, pwm, output)
	}
}

func TestCmdFan_GetPwm_WithoutGetPwm(t *testing.T) {
	// GIVEN: a fan without a getPwm command
	fan, err := NewFan(configuration.FanConfig{ID: "cmd", Cmd: &configuration.CmdFanConfig{}})
	assert.NoError(t, err)

	// WHEN
	_, err = fan.GetPwm()

	// THEN: an error, not a nil pointer dereference
	assert.False(t, fan.Supports(FeaturePwmSensor))
	assert.Error(t, err)
}
