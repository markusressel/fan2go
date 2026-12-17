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

func TestHwMonFan_GetId(t *testing.T) {
	// GIVEN
	id := "test"
	config := configuration.FanConfig{
		ID:    id,
		HwMon: &configuration.HwMonFanConfig{},
	}
	fan, _ := NewFan(config)

	// WHEN
	result := fan.GetId()

	assert.Equal(t, id, result)
}

func TestHwMonFan_GetStartPwm(t *testing.T) {
	// GIVEN
	expected := 30
	fan := HwMonFan{
		StartPwm: &expected,
	}

	// WHEN
	startPwm := fan.GetStartPwm()

	// THEN
	assert.Equal(t, expected, startPwm)
}

func TestHwMonFan_GetStartPwm_Default(t *testing.T) {
	// GIVEN
	expected := MaxPwmValue
	fan := HwMonFan{}

	// WHEN
	startPwm := fan.GetStartPwm()

	// THEN
	assert.Equal(t, expected, startPwm)
}

func TestHwMonFan_SetStartPwm(t *testing.T) {
	// GIVEN
	expected := 30
	fan := HwMonFan{}

	// WHEN
	fan.SetStartPwm(expected, false)
	startPwm := fan.GetStartPwm()

	// THEN
	assert.Equal(t, expected, startPwm)
}

func TestHwMonFan_GetMinPwm_ShouldNeverStop(t *testing.T) {
	// GIVEN
	expected := 30
	fan := HwMonFan{
		MinPwm: &expected,
		Config: configuration.FanConfig{
			NeverStop: true,
			MinPwm:    &expected,
			HwMon:     &configuration.HwMonFanConfig{},
		},
	}

	// WHEN
	minPwm := fan.GetMinPwm()

	// THEN
	assert.Equal(t, expected, minPwm)
}

func TestHwMonFan_GetMinPwm_ShouldNeverStop_Default(t *testing.T) {
	// GIVEN
	expected := MinPwmValue
	fan := HwMonFan{
		Config: configuration.FanConfig{
			NeverStop: true,
			HwMon:     &configuration.HwMonFanConfig{},
		},
	}

	// WHEN
	minPwm := fan.GetMinPwm()

	// THEN
	assert.Equal(t, expected, minPwm)
}

// Without a minPwm of its own (e.g. no curve data attached), the fan uses the configured one
func TestHwMonFan_GetMinPwm(t *testing.T) {
	// GIVEN
	expected := 30
	minPwm := 30
	fan := HwMonFan{
		Config: configuration.FanConfig{
			NeverStop: false,
			MinPwm:    &minPwm,
		},
	}

	// WHEN
	result := fan.GetMinPwm()

	// THEN
	assert.Equal(t, expected, result)
}

// minPwmWithoutCurveDataTests: a configured startPwm without a configured minPwm is also the minPwm of an hwmon or
// nvidia fan without curve data (e.g. without an RPM sensor), like for fans with curve data and for file and cmd
// fans. A configured minPwm and a minPwm derived from the curve data win.
var minPwmWithoutCurveDataTests = []struct {
	name             string
	minPwm, startPwm *int
	derivedMinPwm    *int
	wantMin          int
}{
	{name: "not configured", wantMin: MinPwmValue},
	{name: "startPwm only", startPwm: intPtr(40), wantMin: 40},
	{name: "minPwm and startPwm", minPwm: intPtr(30), startPwm: intPtr(40), wantMin: 30},
	{name: "derived minPwm", startPwm: intPtr(40), derivedMinPwm: intPtr(50), wantMin: 50},
}

func TestHwMonFan_GetMinPwm_WithoutCurveData(t *testing.T) {
	for _, tt := range minPwmWithoutCurveDataTests {
		t.Run(tt.name, func(t *testing.T) {
			fan, err := NewFan(configuration.FanConfig{ID: "hwmon", HwMon: &configuration.HwMonFanConfig{},
				MinPwm: tt.minPwm, StartPwm: tt.startPwm})
			assert.NoError(t, err)
			if tt.derivedMinPwm != nil {
				fan.SetMinPwm(*tt.derivedMinPwm, false)
			}
			assert.Equal(t, tt.wantMin, fan.GetMinPwm())
		})
	}
}

func TestHwMonFan_SetMinPwm(t *testing.T) {
	// GIVEN
	expected := 0
	minPwm := 30
	fan := HwMonFan{
		Config: configuration.FanConfig{
			NeverStop: false,
			MinPwm:    &minPwm,
		},
	}

	// WHEN
	fan.SetMinPwm(expected, true)

	// THEN
	result := fan.GetMinPwm()
	assert.Equal(t, expected, result)
}

func TestHwMonFan_GetMaxPwm(t *testing.T) {
	// GIVEN
	expected := 240
	fan := HwMonFan{
		MaxPwm: &expected,
		Config: configuration.FanConfig{
			MaxPwm: &expected,
		},
	}

	// WHEN
	maxPwm := fan.GetMaxPwm()

	// THEN
	assert.Equal(t, expected, maxPwm)
}

func TestHwMonFan_GetMaxPwm_Default(t *testing.T) {
	// GIVEN
	expected := MaxPwmValue
	fan := HwMonFan{
		Config: configuration.FanConfig{},
	}

	// WHEN
	maxPwm := fan.GetMaxPwm()

	// THEN
	assert.Equal(t, expected, maxPwm)
}

func TestHwMonFan_SetMaxPwm(t *testing.T) {
	// GIVEN
	expected := 240
	fan := HwMonFan{}

	// WHEN
	fan.SetMaxPwm(expected, false)
	maxPwm := fan.GetMaxPwm()

	// THEN
	assert.Equal(t, expected, maxPwm)
}

func TestHwMonFan_GetRpm(t *testing.T) {
	// GIVEN
	expected := 2150
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				RpmInputPath: "../../test/file_fan_rpm",
			},
		},
	}

	// WHEN
	rpm, err := fan.GetRpm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, &expected, fan.Rpm)
	assert.Equal(t, expected, rpm)
}

func TestHwMonFan_GetRpm_InvalidPath(t *testing.T) {
	// GIVEN
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				RpmInputPath: "../../not exists",
			},
		},
	}

	// WHEN
	rpm, err := fan.GetRpm()

	// THEN
	assert.Error(t, err)
	assert.Equal(t, 0, rpm)
}

func TestHwMonFan_GetRpmAvg(t *testing.T) {
	// GIVEN
	expected := 2150.0
	fan := HwMonFan{
		RpmMovingAvg: &expected,
	}

	// WHEN
	rpm := fan.GetRpmAvg()

	// THEN
	assert.Equal(t, expected, rpm)
}

func TestHwMonFan_SetRpmAvg(t *testing.T) {
	// GIVEN
	expected := 2150.0
	fan := HwMonFan{}

	// WHEN
	fan.SetRpmAvg(expected)
	rpm := fan.GetRpmAvg()

	// THEN
	assert.Equal(t, expected, rpm)
}

func TestHwMonFan_GetPwm(t *testing.T) {
	// GIVEN
	expected := 152
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmPath: "../../test/file_fan_pwm",
			},
		},
	}

	// WHEN
	pwm, err := fan.GetPwm()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, expected, pwm)
}

func TestHwMonFan_SetPwm(t *testing.T) {
	// GIVEN
	pwmFilePath := "./file_fan_pwm"
	defer func(name string) {
		_ = os.Remove(name)
	}(pwmFilePath)

	expected := 152
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmPath: "../../test/file_fan_pwm",
			},
		},
	}

	// WHEN
	err := fan.SetPwm(expected)

	// THEN
	assert.NoError(t, err)

	result, err := fan.GetPwm()
	assert.NoError(t, err)
	assert.Equal(t, expected, result)
}

func TestHwMonFan_AttachFanCurveData(t *testing.T) {
	// GIVEN
	curveData := map[int]float64{
		0:   0,
		200: 200,
	}
	interpolated, err := util.InterpolateLinearly(&curveData, 10, 200)
	assert.NoError(t, err)

	fan := HwMonFan{
		Config: configuration.FanConfig{
			NeverStop:  true,
			HwMon:      &configuration.HwMonFanConfig{},
			MaxPwmRule: configuration.MaxPwmSaturation,
		},
	}

	// WHEN
	err = fan.AttachFanRpmCurveData(&interpolated)

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, &interpolated, fan.GetFanRpmCurveData())
	// startPwm: first PWM where RPM >= rpmNoiseThreshold (50.0).
	// Interpolated data starts at PWM 10 with RPM=10, first qualifying point is PWM 50 (RPM=50).
	assert.Equal(t, 50, fan.GetMinPwm())
	assert.Equal(t, 50, fan.GetStartPwm())
	// maxPwm: lowest PWM where RPM >= 98% of peak (200*0.98=196).
	assert.Equal(t, 196, fan.GetMaxPwm())
}

func TestHwMonFan_GetCurveId(t *testing.T) {
	// GIVEN
	expected := "test"
	fan := HwMonFan{
		Config: configuration.FanConfig{
			Curve: expected,
		},
	}

	// WHEN
	result := fan.GetCurveId()

	// THEN
	assert.Equal(t, expected, result)
}

func TestHwMonFan_GetControlMode(t *testing.T) {
	// GIVEN
	expected := ControlModePWM
	pwmEnabledPath := "./file_fan_pwm_enabled"
	defer func(name string) {
		_ = os.Remove(name)
	}(pwmEnabledPath)

	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmEnablePath: pwmEnabledPath,
			},
		},
	}
	err := fan.SetControlMode(ControlModePWM)
	assert.NoError(t, err)

	// WHEN
	result, err := fan.GetControlMode()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, expected, ControlMode(result))
}

func TestHwMonFan_Supports_ControlModeWrite(t *testing.T) {
	// GIVEN
	pwmEnabledPath := "./file_fan_pwm_enabled"
	defer func(name string) {
		_ = os.Remove(name)
	}(pwmEnabledPath)
	err := util.WriteIntToFile(1, pwmEnabledPath)
	assert.NoError(t, err)

	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmEnablePath: pwmEnabledPath,
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureControlModeWrite)

	// THEN
	assert.True(t, result)
}

func TestHwMonFan_Supports_ControlModeWrite_False(t *testing.T) {
	// GIVEN
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmEnablePath: "./file_fan_pwm_enabled",
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureControlModeWrite)

	// THEN
	assert.False(t, result)
}

func TestHwMonFan_ReadOnly(t *testing.T) {
	const missing os.FileMode = 0 // the file doesn't exist
	tests := []struct {
		name       string
		pwmMode    os.FileMode
		enableMode os.FileMode
		expected   bool
	}{
		{"pwm and pwm_enable read-only", 0o444, 0o444, true},
		{"pwm read-only, no pwm_enable", 0o444, missing, true},
		{"pwm writable", 0o644, 0o444, false},
		{"pwm_enable writable", 0o444, 0o644, false},
		{"no pwm", missing, 0o444, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			dir := t.TempDir()
			cfg := &configuration.HwMonFanConfig{
				PwmPath:       filepath.Join(dir, "pwm1"),
				PwmEnablePath: filepath.Join(dir, "pwm1_enable"),
			}
			for path, mode := range map[string]os.FileMode{cfg.PwmPath: tt.pwmMode, cfg.PwmEnablePath: tt.enableMode} {
				if mode != missing {
					require.NoError(t, os.WriteFile(path, []byte("1"), mode))
				}
			}
			fan := HwMonFan{Config: configuration.FanConfig{HwMon: cfg}}

			// WHEN
			result := fan.ReadOnly()

			// THEN
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestHwMonFan_Supports_ControlModeRead(t *testing.T) {
	// GIVEN
	pwmEnabledPath := "./file_fan_pwm_enabled_read"
	defer func(name string) {
		_ = os.Remove(name)
	}(pwmEnabledPath)
	err := util.WriteIntToFile(1, pwmEnabledPath)
	assert.NoError(t, err)

	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmEnablePath: pwmEnabledPath,
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureControlModeRead)

	// THEN
	assert.True(t, result)
}

func TestHwMonFan_Supports_ControlModeRead_False(t *testing.T) {
	// GIVEN
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				PwmEnablePath: "./file_fan_pwm_enabled_missing",
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureControlModeRead)

	// THEN
	assert.False(t, result)
}

func TestHwMonFan_Supports_RpmSensor(t *testing.T) {
	// GIVEN
	rpmPath := "./file_fan_rpm"
	defer func(name string) {
		_ = os.Remove(name)
	}(rpmPath)
	err := util.WriteIntToFile(2000, rpmPath)
	assert.NoError(t, err)

	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				RpmInputPath: "../../test/file_fan_rpm",
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.True(t, result)
}

func TestHwMonFan_Supports_RpmSensor_False(t *testing.T) {
	// GIVEN
	fan := HwMonFan{
		Config: configuration.FanConfig{
			HwMon: &configuration.HwMonFanConfig{
				RpmInputPath: "./file_fan_rpm",
			},
		},
	}

	// WHEN
	result := fan.Supports(FeatureRpmSensor)

	// THEN
	assert.False(t, result)
}

func TestHwMonFan_Supports_RpmSensor_SwitchedOff(t *testing.T) {
	for _, tt := range []struct {
		name      string
		rpmSensor configuration.DefaultTrueBool
		expected  bool
	}{
		{"default", configuration.DefaultTrueBool{}, true},
		{"rpmSensor: true", configuration.DefaultTrueBool{Optional: configuration.Optional[bool]{Value: true, Present: true}}, true},
		{"rpmSensor: false", configuration.DefaultTrueBool{Optional: configuration.Optional[bool]{Value: false, Present: true}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := &configuration.HwMonFanConfig{
				RpmInputPath: filepath.Join(t.TempDir(), "fan3_input"),
				RpmSensor:    tt.rpmSensor,
			}
			require.NoError(t, os.WriteFile(config.RpmInputPath, []byte("0"), 0o644))
			fan := HwMonFan{Config: configuration.FanConfig{HwMon: config}}

			assert.Equal(t, tt.expected, fan.Supports(FeatureRpmSensor))
		})
	}
}

func TestHwMonFan_PwmSensorReadableIsCached(t *testing.T) {
	pwmPath := filepath.Join(t.TempDir(), "pwm")
	require.NoError(t, os.WriteFile(pwmPath, []byte("128"), 0o644))
	fan := &HwMonFan{Config: configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{PwmPath: pwmPath}}}

	assert.True(t, fan.Supports(FeaturePwmSensor))
	require.NoError(t, os.Remove(pwmPath))
	assert.True(t, fan.Supports(FeaturePwmSensor), "a successful probe is cached")
}

func TestHwMonFan_PwmSensorUnreadableIsProbedAgain(t *testing.T) {
	pwmPath := filepath.Join(t.TempDir(), "pwm")
	fan := &HwMonFan{Config: configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{PwmPath: pwmPath}}}

	assert.False(t, fan.Supports(FeaturePwmSensor))
	require.NoError(t, os.WriteFile(pwmPath, []byte("128"), 0o644))
	assert.True(t, fan.Supports(FeaturePwmSensor), "a failed probe isn't cached")
}
