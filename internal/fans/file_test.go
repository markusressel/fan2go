package fans

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileFan_NewFan(t *testing.T) {
	// GIVEN
	id := "test"
	config := configuration.FanConfig{
		ID: id,
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	// WHEN
	fan, err := NewFan(config)

	// THEN
	assert.NoError(t, err)
	assert.NotNil(t, fan)
}

func TestFileFan_GetId(t *testing.T) {
	// GIVEN
	id := "test"
	config := configuration.FanConfig{
		ID: id,
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetId()

	assert.Equal(t, id, result)
}

func TestFileFan_GetStartPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetStartPwm()

	// THEN
	assert.Equal(t, 1, result)
}

func TestFileFan_SetStartPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	fan.SetStartPwm(100, false)

	// THEN
	// NOTE: file fan does not support setting start pwm
	assert.Equal(t, 1, fan.GetStartPwm())
}

func TestFileFan_GetMinPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetMinPwm()

	// THEN
	assert.Equal(t, 0, result)
}

// File and cmd fans use a configured minPwm and startPwm. Without them, they keep the defaults (minPwm 0,
// startPwm 1). A configured startPwm without a configured minPwm also becomes the minPwm (like for hwmon fans), a
// configured minPwm always wins. Nothing is derived from an analysis.
func TestFileAndCmdFan_ConfiguredMinAndStartPwm(t *testing.T) {
	tests := []struct {
		name               string
		minPwm, startPwm   *int
		wantMin, wantStart int
	}{
		{name: "not configured", wantMin: 0, wantStart: 1},
		{name: "minPwm only", minPwm: intPtr(30), wantMin: 30, wantStart: 30},
		{name: "startPwm only", startPwm: intPtr(40), wantMin: 40, wantStart: 40},
		{name: "startPwm 0 only", startPwm: intPtr(0), wantMin: 0, wantStart: 0},
		{name: "minPwm and startPwm", minPwm: intPtr(30), startPwm: intPtr(40), wantMin: 30, wantStart: 40},
		{name: "minPwm above startPwm", minPwm: intPtr(50), startPwm: intPtr(40), wantMin: 50, wantStart: 40},
		{name: "minPwm 0", minPwm: intPtr(0), wantMin: 0, wantStart: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, config := range []configuration.FanConfig{
				{ID: "file", File: &configuration.FileFanConfig{Path: "../../test/file_fan_pwm"}},
				{ID: "cmd", Cmd: &configuration.CmdFanConfig{}},
			} {
				config.MinPwm = tt.minPwm
				config.StartPwm = tt.startPwm
				fan, err := NewFan(config)
				assert.NoError(t, err)

				// values derived from an analysis are ignored
				fan.SetMinPwm(100, false)
				fan.SetStartPwm(100, false)

				assert.Equal(t, tt.wantMin, fan.GetMinPwm(), "%s: minPwm", config.ID)
				assert.Equal(t, tt.wantStart, fan.GetStartPwm(), "%s: startPwm", config.ID)
			}
		})
	}
}

// File and cmd fans use a configured maxPwm as the top of the curve scaling, like every other fan type. Without
// one, it is 255. Nothing is derived from an analysis.
func TestFileAndCmdFan_ConfiguredMaxPwm(t *testing.T) {
	tests := []struct {
		name    string
		maxPwm  *int
		wantMax int
	}{
		{name: "not configured", wantMax: MaxPwmValue},
		{name: "configured", maxPwm: intPtr(150), wantMax: 150},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, config := range []configuration.FanConfig{
				{ID: "file", File: &configuration.FileFanConfig{Path: "../../test/file_fan_pwm"}},
				{ID: "cmd", Cmd: &configuration.CmdFanConfig{}},
			} {
				config.MaxPwm = tt.maxPwm
				fan, err := NewFan(config)
				assert.NoError(t, err)

				// values derived from an analysis are ignored
				fan.SetMaxPwm(100, false)

				assert.Equal(t, tt.wantMax, fan.GetMaxPwm(), "%s: maxPwm", config.ID)
			}
		})
	}
}

func TestFileFan_SetMinPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	fan.SetMinPwm(100, false)

	// THEN
	// NOTE: file fan does not support setting start pwm
	assert.Equal(t, 0, fan.GetMinPwm())
}

func TestFileFan_GetMaxPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetMaxPwm()

	// THEN
	assert.Equal(t, 255, result)
}

func TestFileFan_SetMaxPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	fan.SetMaxPwm(100, false)

	// THEN
	// NOTE: file fan does not support setting max pwm
	assert.Equal(t, 255, fan.GetMaxPwm())
}

func TestFileFan_GetRpm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 2150, result)
}

func TestFileFan_GetRpm_DoesNotChangeRpmAvg(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}
	fan, _ := NewFan(config)
	fan.SetRpmAvg(1234.5)

	// WHEN
	rpm, err := fan.GetRpm()

	// THEN
	// reading the raw RPM value doesn't change the average, which is kept by the fan controller
	assert.NoError(t, err)
	assert.Equal(t, 2150, rpm)
	assert.Equal(t, 1234.5, fan.GetRpmAvg())
}

func TestFileFan_GetRpm_InvalidPath(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/non_existent_file",
			RpmPath: "../../test/non_existent_file",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetRpm()

	// THEN
	assert.Error(t, err)
	assert.Equal(t, 0, result)
}

func TestFileFan_SetRpmAvg(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/non_existent_file",
			RpmPath: "../../test/non_existent_file",
		},
	}

	fan, _ := NewFan(config)

	rpmAvg := 1000.5

	// WHEN
	fan.SetRpmAvg(rpmAvg)

	// THEN
	assert.Equal(t, rpmAvg, fan.GetRpmAvg())
}

func TestFileFan_GetRpmAvg(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/non_existent_file",
			RpmPath: "../../test/non_existent_file",
		},
	}

	fan, _ := NewFan(config)

	rpmAvg := 1234.5
	fan.SetRpmAvg(rpmAvg)

	// WHEN
	result := fan.GetRpmAvg()

	// THEN
	assert.Equal(t, rpmAvg, result)
}

func TestFileFan_GetPwm(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetPwm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 152, result)
}

func TestFileFan_GetPwm_InvalidPath(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/non_existent_file",
			RpmPath: "../../test/non_existent_file",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetPwm()

	// THEN
	assert.Error(t, err)
	assert.Equal(t, 0, result)
}

func TestFileFan_SetPwm(t *testing.T) {
	// GIVEN
	defer func() {
		_ = os.Remove("./file_fan_pwm")
	}()

	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "./file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)
	targetPwm := 100

	// WHEN
	err := fan.SetPwm(targetPwm)

	// THEN
	assert.NoError(t, err)

	result, err := fan.GetPwm()

	assert.NoError(t, err)
	assert.Equal(t, targetPwm, result)
}

func TestFileFan_SetPwm_InvalidPath(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../..////",
			RpmPath: "../../test/non_existent_file",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	err := fan.SetPwm(100)

	// THEN
	assert.Error(t, err)
}

func TestFileFan_GetFanCurveData(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	expectedFanCurve, err := util.InterpolateLinearly(
		&map[int]float64{
			0:   0.0,
			255: 255.0,
		},
		0, 255,
	)
	assert.NoError(t, err)

	// WHEN
	result := fan.GetFanRpmCurveData()

	// THEN
	assert.Equal(t, expectedFanCurve, *result)
}

func TestFileFan_GetCurveId(t *testing.T) {
	// GIVEN
	curveId := "curveId"
	config := configuration.FanConfig{
		Curve: curveId,
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetCurveId()

	// THEN
	assert.Equal(t, curveId, result)
}

func TestFileFan_ShouldNeverStop(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		NeverStop: true,
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.ShouldNeverStop()

	// THEN
	assert.Equal(t, true, result)
}

func TestFileFan_GetControlMode(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result, err := fan.GetControlMode()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, ControlModePWM, result)
}

func TestFileFan_SetPwmEnabled(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	err := fan.SetControlMode(ControlModeDisabled)

	// THEN
	assert.NoError(t, err)

	result, err := fan.GetControlMode()
	assert.NoError(t, err)
	// NOTE: file fan does not support setting the ControlMode (yet)
	assert.Equal(t, ControlModePWM, result)
}

func TestFileFan_Supports_ControlModeWrite(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureControlModeWrite)

	// THEN
	assert.Equal(t, false, result)
}

func TestFileFan_Supports_RpmSensor_True(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path:    "../../test/file_fan_pwm",
			RpmPath: "../../test/file_fan_rpm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.Equal(t, true, result)
}

func TestFileFan_Supports_RpmSensor_False(t *testing.T) {
	// GIVEN
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path: "../../test/file_fan_pwm",
		},
	}

	fan, _ := NewFan(config)

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.Equal(t, false, result)
}

// useTempHomeDir makes "~" expand to a temporary directory for the duration of the test.
func useTempHomeDir(t *testing.T) string {
	t.Helper()
	homeDir := t.TempDir()
	original := util.CurrentUserHomeDir
	util.CurrentUserHomeDir = func() (string, error) { return homeDir, nil }
	t.Cleanup(func() { util.CurrentUserHomeDir = original })
	return homeDir
}

func TestFileFan_HomeDirPath(t *testing.T) {
	// GIVEN a file fan whose path starts with "~"
	homeDir := useTempHomeDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(homeDir, "pwm"), []byte("42"), 0644))
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path: "~/pwm",
		},
	}
	fan, err := NewFan(config)
	require.NoError(t, err)

	// THEN its PWM is readable, also for Supports, which decides whether the original PWM is known
	assert.True(t, fan.Supports(FeaturePwmSensor))
	pwm, err := fan.GetPwm()
	require.NoError(t, err)
	assert.Equal(t, 42, pwm)

	// WHEN a PWM is written
	require.NoError(t, fan.SetPwm(100))

	// THEN it ends up in the expanded path
	pwm, err = fan.GetPwm()
	require.NoError(t, err)
	assert.Equal(t, 100, pwm)
}

func TestFileFan_Supports_PwmSensor_MissingHomeDirFile(t *testing.T) {
	// GIVEN a file fan whose "~" path doesn't exist
	useTempHomeDir(t)
	config := configuration.FanConfig{
		File: &configuration.FileFanConfig{
			Path: "~/missing",
		},
	}
	fan, err := NewFan(config)
	require.NoError(t, err)

	// THEN
	assert.False(t, fan.Supports(FeaturePwmSensor))
}

func TestFileFan_GetFanRpmCurveData_ReturnsACopy(t *testing.T) {
	// GIVEN
	fan := &FileFan{}
	data := fan.GetFanRpmCurveData()

	// WHEN
	(*data)[0] = 1234

	// THEN: the shared curve data of file and cmd fans is unchanged
	assert.NotEqual(t, 1234.0, (*fan.GetFanRpmCurveData())[0])
	assert.NotEqual(t, 1234.0, (*(&CmdFan{}).GetFanRpmCurveData())[0])
}
