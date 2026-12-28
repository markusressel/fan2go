package configuration

import (
	"bytes"
	"fmt"
	"github.com/markusressel/fan2go/internal/util"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/nvidia_base"
	"github.com/pterm/pterm"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateDuplicateFanId(t *testing.T) {
	// GIVEN
	fanId := "fan"
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:    fanId,
				Curve: "curve",
				HwMon: nil,
				File: &FileFanConfig{
					Path: "abc",
				},
			},
			{
				ID:    fanId,
				Curve: "curve",
				HwMon: nil,
				File: &FileFanConfig{
					Path: "abc",
				},
			},
		},
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
				Function: nil,
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, fmt.Sprintf("duplicate fan id detected: %s", fanId))
}

func TestValidateFanSubConfigIsMissing(t *testing.T) {
	// GIVEN
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:    "fan",
				Curve: "curve",
				HwMon: nil,
				File:  nil,
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "fan fan: sub-configuration for fan is missing, use one of: hwmon | nvidia | file | cmd")
}

func TestValidateFanCurveWithIdIsNotDefined(t *testing.T) {
	// GIVEN
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:        "fan",
				NeverStop: false,
				Curve:     "curve",
				File: &FileFanConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "fan fan: no curve definition with id 'curve' found")
}

func TestValidateCurveSubConfigSensorIdIsMissing(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID:       "curve",
				Linear:   nil,
				Function: nil,
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve: sub-configuration for curve is missing, use one of: linear | staircase | pid | function")
}

func TestValidateCurveSensorIdIsMissing(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "",
					Min:    0,
					Max:    100,
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve: missing sensorId")
}

func TestValidateCurveSensorWithIdIsNotDefined(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve: no sensor definition with id 'sensor' found")
}

func TestValidateCurveDependencyToSelf(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve0",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
			{
				ID: "curve",
				Function: &FunctionCurveConfig{
					Type: FunctionAverage,
					Curves: []string{
						"curve",
						"curve0",
					},
				},
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					// TODO: path empty validation
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve: a curve cannot reference itself")
}

func TestValidateCurveDependencyCycle(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve0",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
			{
				ID: "curve1",
				Function: &FunctionCurveConfig{
					Type: FunctionAverage,
					Curves: []string{
						"curve2",
						"curve0",
					},
				},
			},
			{
				ID: "curve2",
				Function: &FunctionCurveConfig{
					Type: FunctionAverage,
					Curves: []string{
						"curve1",
						"curve0",
					},
				},
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					// TODO: path empty validation
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.Contains(t, err.Error(), "you have created a curve dependency cycle")
	// the order of these items is sometimes different, so we use this
	// "manual" check to avoid a flaky test
	assert.Contains(t, err.Error(), "curve1")
	assert.Contains(t, err.Error(), "curve2")
}

func TestValidateCurveDependencyWithIdIsNotDefined(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve0",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
			{
				ID: "curve1",
				Function: &FunctionCurveConfig{
					Type: FunctionAverage,
					Curves: []string{
						"curve0",
						"curve2",
					},
				},
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					// TODO: path empty validation
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve1: no curve definition with id 'curve2' found")
}

func TestValidateDuplicateCurveId(t *testing.T) {
	// GIVEN
	curveId := "curve"
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: curveId,
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
			{
				ID: curveId,
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					// TODO: path empty validation
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, fmt.Sprintf("duplicate curve id detected: %s", curveId))
}

func TestValidateCurve(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					// TODO: path empty validation
					Path: "",
				},
			},
		},
	}

	setValidGlobals(&config)

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.NoError(t, err)
}

func TestValidateCurveFunctionTypeUnsupported(t *testing.T) {
	// GIVEN
	config := Configuration{
		Curves: []CurveConfig{
			{
				ID: "curve1",
				Function: &FunctionCurveConfig{
					Type: "unsupported",
					Curves: []string{
						"curve2",
					},
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "curve curve1: unsupported function type 'unsupported', use one of: minimum | average | maximum | delta | sum | difference")
}

func TestValidateSensorSubConfigSensorIdIsMissing(t *testing.T) {
	// GIVEN
	config := Configuration{
		Sensors: []SensorConfig{
			{
				ID: "sensor",
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "sensor sensor: sub-configuration for sensor is missing, use one of: hwmon | nvidia | file | cmd | disk | function")
}

func TestValidateSensor(t *testing.T) {
	// GIVEN
	config := Configuration{
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}
	setValidGlobals(&config)

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.NoError(t, err)
}

func TestValidateDuplicateSensorId(t *testing.T) {
	// GIVEN
	sensorId := "sensor"
	config := Configuration{
		Sensors: []SensorConfig{
			{
				ID: sensorId,
				File: &FileSensorConfig{
					Path: "",
				},
			},
			{
				ID: sensorId,
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, fmt.Sprintf("duplicate sensor id detected: %s", sensorId))
}

func TestValidateFanHasChannel(t *testing.T) {
	// GIVEN
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:    "fan",
				Curve: "curve",
				HwMon: &HwMonFanConfig{},
			},
		},
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
				Function: nil,
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "fan fan: hwMon.rpmChannel is missing (the RPM Channel column of `fan2go detect`). "+
		"For a fan without an RPM sensor, set only hwMon.pwmChannel")
}

func TestValidateFans_HwmonIndexAndChannels(t *testing.T) {
	const removed = "fan fan: hwMon.index was removed in 1.0.0, replace it with hwMon.rpmChannel"
	tests := map[string]struct {
		hwmon   HwMonFanConfig
		wantErr string
	}{
		"rpmChannel":                         {hwmon: HwMonFanConfig{RpmChannel: 1}},
		"rpmChannel, pwmChannel":             {hwmon: HwMonFanConfig{RpmChannel: 1, PwmChannel: 2}},
		"pwmChannel, fan without RPM sensor": {hwmon: HwMonFanConfig{PwmChannel: 2}},
		"negative pwmChannel alone":          {hwmon: HwMonFanConfig{PwmChannel: -1}, wantErr: "fan fan: invalid pwmChannel, must be >= 1"},
		"index":                              {hwmon: HwMonFanConfig{Index: 2}, wantErr: removed},
		"index, pwmChannel":                  {hwmon: HwMonFanConfig{Index: 2, PwmChannel: 3}, wantErr: removed},
		"negative index":                     {hwmon: HwMonFanConfig{Index: -1}, wantErr: removed},
		"index, rpmChannel":                  {hwmon: HwMonFanConfig{Index: 2, RpmChannel: 2}, wantErr: "fan fan: hwMon.index was removed in 1.0.0, remove it (hwMon.rpmChannel replaces it)"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.hwmon.Platform = "nct6798"
			err := validateFans(&Configuration{Curves: []CurveConfig{{ID: "curve"}}, Fans: []FanConfig{{ID: "fan", Curve: "curve", HwMon: &tt.hwmon}}})

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfig_RemovedHwmonFanIndex_IsDecoded(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, "fans:\n  - id: cpu\n    hwMon:\n      platform: nct6798\n      index: 3\n")

	// decoded, so that the validation can reject it
	require.NoError(t, err)
	require.Len(t, cfg.Fans, 1)
	assert.Equal(t, 3, cfg.Fans[0].HwMon.Index)
}

func TestValidateFanChannel(t *testing.T) {
	// GIVEN
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:    "fan",
				Curve: "curve",
				HwMon: &HwMonFanConfig{
					RpmChannel: -1,
				},
			},
		},
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
				Function: nil,
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "fan fan: invalid rpmChannel, must be >= 1")
}

func TestValidateFanPwmChannel(t *testing.T) {
	// GIVEN
	config := Configuration{
		Fans: []FanConfig{
			{
				ID:    "fan",
				Curve: "curve",
				HwMon: &HwMonFanConfig{
					RpmChannel: 1,
					PwmChannel: -1,
				},
			},
		},
		Curves: []CurveConfig{
			{
				ID: "curve",
				Linear: &LinearCurveConfig{
					Sensor: "sensor",
					Min:    0,
					Max:    100,
				},
				Function: nil,
			},
		},
		Sensors: []SensorConfig{
			{
				ID: "sensor",
				File: &FileSensorConfig{
					Path: "",
				},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "fan fan: invalid pwmChannel, must be >= 1")
}

// setValidGlobals sets the global settings to their defaults, so that
// ValidateConfig accepts a config built as a struct literal.
func setValidGlobals(config *Configuration) {
	config.TempSensorPollingRate = 200 * time.Millisecond
	config.TempRollingWindowSize = 10
	config.RpmPollingRate = 1 * time.Second
	config.RpmRollingWindowSize = 10
	config.FanController.AdjustmentTickRate = 200 * time.Millisecond
	config.Analysis.SampleCount = 3
	config.Api.MaxStreamClients = 10
}

// helper: minimal valid config with a file fan for PwmMap validation tests
func minimalFanConfig(pwmMap *PwmMapConfig) Configuration {
	return withValidGlobals(Configuration{
		Fans: []FanConfig{
			{
				ID:     "fan",
				Curve:  "curve",
				File:   &FileFanConfig{Path: "/dev/null"},
				PwmMap: pwmMap,
			},
		},
		Curves: []CurveConfig{
			{
				ID:     "curve",
				Linear: &LinearCurveConfig{Sensor: "sensor", Min: 0, Max: 100},
			},
		},
		Sensors: []SensorConfig{
			{ID: "sensor", File: &FileSensorConfig{Path: ""}},
		},
	})
}

func withValidGlobals(config Configuration) Configuration {
	setValidGlobals(&config)
	return config
}

func TestValidatePwmMap_EmptyStruct(t *testing.T) {
	// PwmMapConfig with no sub-config set should fail
	cfg := minimalFanConfig(&PwmMapConfig{})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': pwmMap is set but no mode is specified")
}

func TestValidatePwmMap_MultipleModesSet(t *testing.T) {
	// More than one sub-config set should fail
	cfg := minimalFanConfig(&PwmMapConfig{
		Autodetect: &PwmMapAutodetectConfig{},
		Identity:   &PwmMapIdentityConfig{},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': only one pwmMap mode can be configured at a time")
}

func TestValidatePwmMap_LinearEmptyPoints(t *testing.T) {
	empty := PwmMapLinearConfig{}
	cfg := minimalFanConfig(&PwmMapConfig{Linear: &empty})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': pwmMap linear requires at least one control point")
}

func TestValidatePwmMap_ValuesEmptyPoints(t *testing.T) {
	empty := PwmMapValuesConfig{}
	cfg := minimalFanConfig(&PwmMapConfig{Values: &empty})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': pwmMap values requires at least one control point")
}

func TestValidatePwmMap_NonMonotonicValues(t *testing.T) {
	pts := PwmMapValuesConfig{0: 0, 128: 200, 255: 100}
	cfg := minimalFanConfig(&PwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "strictly monotonically increasing")
}

func TestValidatePwmMap_KeyOutOfRange(t *testing.T) {
	pts := PwmMapValuesConfig{0: 0, 300: 100}
	cfg := minimalFanConfig(&PwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "out of range")
}

func TestValidatePwmMap_Autodetect(t *testing.T) {
	cfg := minimalFanConfig(&PwmMapConfig{Autodetect: &PwmMapAutodetectConfig{}})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidatePwmMap_Identity(t *testing.T) {
	cfg := minimalFanConfig(&PwmMapConfig{Identity: &PwmMapIdentityConfig{}})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidatePwmMap_ValidLinear(t *testing.T) {
	pts := PwmMapLinearConfig{0: 0, 255: 255}
	cfg := minimalFanConfig(&PwmMapConfig{Linear: &pts})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidatePwmMap_ValidValues(t *testing.T) {
	pts := PwmMapValuesConfig{0: 0, 64: 128, 192: 255}
	cfg := minimalFanConfig(&PwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidatePwmMap_Nil(t *testing.T) {
	// nil PwmMap (autodetect default) should pass validation
	cfg := minimalFanConfig(nil)
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

// helper: minimal valid config with a file fan for SetPwmToGetPwmMap validation tests
func minimalFanConfigWithSetPwm(setPwmToGetPwmMap *SetPwmToGetPwmMapConfig) Configuration {
	return withValidGlobals(Configuration{
		Fans: []FanConfig{
			{
				ID:                "fan",
				Curve:             "curve",
				File:              &FileFanConfig{Path: "/dev/null"},
				SetPwmToGetPwmMap: setPwmToGetPwmMap,
			},
		},
		Curves: []CurveConfig{
			{
				ID:     "curve",
				Linear: &LinearCurveConfig{Sensor: "sensor", Min: 0, Max: 100},
			},
		},
		Sensors: []SensorConfig{
			{ID: "sensor", File: &FileSensorConfig{Path: ""}},
		},
	})
}

func TestValidateSetPwmToGetPwmMap_EmptyStruct(t *testing.T) {
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': setPwmToGetPwmMap is set but no mode is specified")
}

func TestValidateSetPwmToGetPwmMap_MultipleModesSet(t *testing.T) {
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{
		Autodetect: &SetPwmToGetPwmMapAutodetectConfig{},
		Identity:   &SetPwmToGetPwmMapIdentityConfig{},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': only one setPwmToGetPwmMap mode can be configured at a time")
}

func TestValidateSetPwmToGetPwmMap_LinearEmptyPoints(t *testing.T) {
	empty := SetPwmToGetPwmMapLinearConfig{}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Linear: &empty})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': setPwmToGetPwmMap linear requires at least one control point")
}

func TestValidateSetPwmToGetPwmMap_ValuesEmptyPoints(t *testing.T) {
	empty := SetPwmToGetPwmMapValuesConfig{}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Values: &empty})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': setPwmToGetPwmMap values requires at least one control point")
}

func TestValidateSetPwmToGetPwmMap_KeyOutOfRange(t *testing.T) {
	pts := SetPwmToGetPwmMapValuesConfig{0: 0, 300: 100}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "out of range")
}

func TestValidateSetPwmToGetPwmMap_NonMonotonic(t *testing.T) {
	pts := SetPwmToGetPwmMapValuesConfig{0: 0, 128: 200, 255: 100}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "monotonically increasing")
}

func TestValidateSetPwmToGetPwmMap_ValuesEqualAdjacentPointsAreAllowed(t *testing.T) {
	pts := SetPwmToGetPwmMapValuesConfig{0: 0, 128: 100, 255: 100}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateSetPwmToGetPwmMap_Autodetect(t *testing.T) {
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Autodetect: &SetPwmToGetPwmMapAutodetectConfig{}})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateSetPwmToGetPwmMap_Identity(t *testing.T) {
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Identity: &SetPwmToGetPwmMapIdentityConfig{}})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateSetPwmToGetPwmMap_ValidLinear(t *testing.T) {
	pts := SetPwmToGetPwmMapLinearConfig{0: 0, 255: 200}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Linear: &pts})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateSetPwmToGetPwmMap_ValidValues(t *testing.T) {
	pts := SetPwmToGetPwmMapValuesConfig{0: 0, 128: 100, 255: 200}
	cfg := minimalFanConfigWithSetPwm(&SetPwmToGetPwmMapConfig{Values: &pts})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateSetPwmToGetPwmMap_Nil(t *testing.T) {
	// nil SetPwmToGetPwmMap (autodetect default) should pass validation
	cfg := minimalFanConfigWithSetPwm(nil)
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

// helper: build a minimal valid Configuration with a given ControlModeConfig
func minimalFanConfigWithControlMode(cm *ControlModeConfig) Configuration {
	return withValidGlobals(Configuration{
		Fans: []FanConfig{
			{
				ID:          "fan",
				Curve:       "curve",
				File:        &FileFanConfig{Path: "/dev/null"},
				ControlMode: cm,
			},
		},
		Curves: []CurveConfig{
			{ID: "curve", Linear: &LinearCurveConfig{Sensor: "sensor", Min: 0, Max: 100}},
		},
		Sensors: []SensorConfig{
			{ID: "sensor", File: &FileSensorConfig{Path: ""}},
		},
	})
}

func TestValidateControlMode_Nil(t *testing.T) {
	cfg := minimalFanConfigWithControlMode(nil)
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_Active_ValidNames(t *testing.T) {
	for _, name := range []string{"pwm", "manual", "disabled", "auto", "automatic", "PWM", "Auto"} {
		v := ControlModeValue(name)
		cfg := minimalFanConfigWithControlMode(&ControlModeConfig{Active: &v})
		err := ValidateConfig(&cfg, "")
		assert.NoError(t, err, "expected no error for active=%q", name)
	}
}

func TestValidateControlMode_Active_ValidInteger(t *testing.T) {
	for _, s := range []string{"0", "1", "2", "99"} {
		v := ControlModeValue(s)
		cfg := minimalFanConfigWithControlMode(&ControlModeConfig{Active: &v})
		err := ValidateConfig(&cfg, "")
		assert.NoError(t, err, "expected no error for active=%q", s)
	}
}

func TestValidateControlMode_Active_Invalid(t *testing.T) {
	v := ControlModeValue("bogus")
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{Active: &v})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, `fan 'fan': invalid controlMode.active "bogus" (valid: auto, pwm, disabled, or integer)`)
}

func TestValidateControlMode_NegativeInteger_IsRejected(t *testing.T) {
	v := ControlModeValue("-1")
	for _, cm := range []*ControlModeConfig{{Active: &v}, {OnExit: &OnExitConfig{ControlMode: &v}}} {
		cfg := minimalFanConfigWithControlMode(cm)
		err := ValidateConfig(&cfg, "")
		assert.ErrorContains(t, err, "-1: integer control modes must be >= 0")
	}
}

func TestValidateControlModeValue_Nvidia(t *testing.T) {
	nvidiaFan := FanConfig{ID: "gpu", Nvidia: &NvidiaFanConfig{Device: "nvidia-10DE2489-0800", Index: 1}}
	hwmonFan := FanConfig{ID: "cpu", HwMon: &HwMonFanConfig{Platform: "nct6798", RpmChannel: 1}}
	for _, s := range []string{"0", "1", "2", "auto", "pwm", "disabled"} {
		assert.NoError(t, validateControlModeValue(nvidiaFan, "controlMode.active", s), s)
	}
	for _, s := range []string{"3", "5"} {
		assert.EqualError(t, validateControlModeValue(nvidiaFan, "controlMode.onExit.mode", s),
			"fan 'gpu': invalid controlMode.onExit.mode "+s+": nvidia fans support only auto (2), pwm (1) and disabled (0)")
		assert.NoError(t, validateControlModeValue(hwmonFan, "controlMode.onExit.mode", s), "a driver specific mode of an hwmon fan")
	}
}

func TestValidateControlMode_OnExit_Restore(t *testing.T) {
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Restore: &OnExitRestoreConfig{}},
	})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_OnExit_None(t *testing.T) {
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{None: &OnExitNoneConfig{}},
	})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_OnExit_ControlModeOnly(t *testing.T) {
	v := ControlModeValue("auto")
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{ControlMode: &v},
	})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_OnExit_SpeedOnly(t *testing.T) {
	speed := 128
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Speed: &speed},
	})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_OnExit_ControlModeAndSpeed(t *testing.T) {
	v := ControlModeValue("pwm")
	speed := 128
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{ControlMode: &v, Speed: &speed},
	})
	err := ValidateConfig(&cfg, "")
	assert.NoError(t, err)
}

func TestValidateControlMode_OnExit_Empty(t *testing.T) {
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit is set but no option is specified")
}

func TestValidateControlMode_OnExit_RestoreAndSpeed(t *testing.T) {
	speed := 128
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Restore: &OnExitRestoreConfig{}, Speed: &speed},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit restore/none cannot be combined with mode/speed")
}

func TestValidateControlMode_OnExit_NoneAndControlMode(t *testing.T) {
	v := ControlModeValue("auto")
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{None: &OnExitNoneConfig{}, ControlMode: &v},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit restore/none cannot be combined with mode/speed")
}

func TestValidateControlMode_OnExit_RestoreAndNone(t *testing.T) {
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Restore: &OnExitRestoreConfig{}, None: &OnExitNoneConfig{}},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit restore and none cannot be combined")
}

func TestValidateControlMode_OnExit_InvalidControlMode(t *testing.T) {
	v := ControlModeValue("bogus")
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{ControlMode: &v},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, `fan 'fan': invalid controlMode.onExit.mode "bogus" (valid: auto, pwm, disabled, or integer)`)
}

func TestValidateControlMode_OnExit_SpeedBelowZero(t *testing.T) {
	speed := -1
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Speed: &speed},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit.speed must be in [0..255], got -1")
}

func TestValidateControlMode_OnExit_SpeedAbove255(t *testing.T) {
	speed := 256
	cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
		OnExit: &OnExitConfig{Speed: &speed},
	})
	err := ValidateConfig(&cfg, "")
	assert.EqualError(t, err, "fan 'fan': controlMode.onExit.speed must be in [0..255], got 256")
}

func TestValidateControlMode_OnExit_SpeedBoundaryValues(t *testing.T) {
	for _, speed := range []int{0, 128, 255} {
		s := speed
		cfg := minimalFanConfigWithControlMode(&ControlModeConfig{
			OnExit: &OnExitConfig{Speed: &s},
		})
		err := ValidateConfig(&cfg, "")
		assert.NoError(t, err, "expected no error for speed=%d", speed)
	}
}

func TestValidateDiskSensor_Valid(t *testing.T) {
	// GIVEN
	config := Configuration{
		Sensors: []SensorConfig{
			{
				ID:   "disk_temp",
				Disk: &DiskSensorConfig{Device: "/dev/sda"},
			},
		},
	}
	setValidGlobals(&config)

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.NoError(t, err)
}

func TestValidateDiskSensor_MissingDevice(t *testing.T) {
	// GIVEN
	config := Configuration{
		Sensors: []SensorConfig{
			{
				ID:   "disk_temp",
				Disk: &DiskSensorConfig{Device: ""},
			},
		},
	}

	// WHEN
	err := ValidateConfig(&config, "")

	// THEN
	assert.EqualError(t, err, "sensor disk_temp: disk sensor requires a device path")
}

func TestFanConfig_PwmSetDelay_Set(t *testing.T) {
	// GIVEN
	d := 10 * time.Millisecond

	// WHEN
	fanConfig := FanConfig{PwmSetDelay: &d}

	// THEN
	assert.NotNil(t, fanConfig.PwmSetDelay)
	assert.Equal(t, 10*time.Millisecond, *fanConfig.PwmSetDelay)
}

func TestFanConfig_PwmSetDelay_Absent(t *testing.T) {
	// GIVEN / WHEN
	fanConfig := FanConfig{}

	// THEN
	assert.Nil(t, fanConfig.PwmSetDelay)
}

// loadAndValidateYaml loads the given YAML like the daemon does on startup and on reload
// (defaults, LoadConfig, ValidateConfig) and returns the first error.
func loadAndValidateYaml(t *testing.T, yaml string) error {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	setDefaultValues()
	viper.SetConfigType("yaml")
	if err := viper.ReadConfig(strings.NewReader(yaml)); err != nil {
		t.Fatalf("invalid test YAML: %v", err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	return ValidateConfig(&cfg, "")
}

// validationGapsYaml builds a minimal valid config. globals is inserted at the top level,
// fanExtra into the fan entry and curves replaces the curve list.
func validationGapsYaml(globals, fanExtra, curves string) string {
	if curves == "" {
		curves = `
  - id: curve
    linear:
      sensor: sensor
      steps:
        - 40: 0
        - 80: 255
`
	}
	return fmt.Sprintf(`
%s
sensors:
  - id: sensor
    file:
      path: /dev/null
curves:
%s
fans:
  - id: fan
    curve: curve
    file:
      path: /dev/null
%s
`, globals, curves, fanExtra)
}

// TestValidateConfig_ValidationGaps covers values that used to load without error but
// crash the daemon (ticker panics), produce NaN/Inf averages or invert the PWM scaling.
func TestValidateConfig_ValidationGaps(t *testing.T) {
	tests := []struct {
		name     string
		globals  string
		fanExtra string
		curves   string
		// wantErr is a substring of the expected error, empty means no error
		wantErr string
		// wantWarning is a substring of an expected warning
		wantWarning string
	}{
		{name: "valid base config"},
		{name: "adjustmentTickRate zero", globals: "fanController:\n  adjustmentTickRate: 0s", wantErr: "fanController.adjustmentTickRate must be > 0, got 0s"},
		{name: "adjustmentTickRate negative", globals: "fanController:\n  adjustmentTickRate: -1s", wantErr: "fanController.adjustmentTickRate must be > 0, got -1s"},
		{name: "removed controllerAdjustmentTickRate", globals: "controllerAdjustmentTickRate: 500ms", wantErr: "controllerAdjustmentTickRate was removed in 1.0.0, replace it with:\n    fanController:\n      adjustmentTickRate: 500ms\n"},
		{name: "removed controllerAdjustmentTickRate as a plain number", globals: "controllerAdjustmentTickRate: 300\nfanController:\n  adjustmentTickRate: 0s", wantErr: "controllerAdjustmentTickRate was removed in 1.0.0, replace it with:\n    fanController:\n      adjustmentTickRate: 300ms\n"},
		{name: "rpmPollingRate zero", globals: "rpmPollingRate: 0s", wantErr: "rpmPollingRate must be > 0, got 0s"},
		{name: "tempSensorPollingRate zero", globals: "tempSensorPollingRate: 0s", wantErr: "tempSensorPollingRate must be > 0, got 0s"},
		{name: "tempRollingWindowSize zero", globals: "tempRollingWindowSize: 0", wantErr: "tempRollingWindowSize must be >= 1, got 0"},
		{name: "rpmRollingWindowSize zero", globals: "rpmRollingWindowSize: 0", wantErr: "rpmRollingWindowSize must be >= 1, got 0"},
		{name: "fanController.pwmSetDelay negative", globals: "fanController:\n  pwmSetDelay: -1ms", wantErr: "fanController.pwmSetDelay must be >= 0, got -1ms"},
		{name: "fanController.pwmSetDelay zero is allowed", globals: "fanController:\n  pwmSetDelay: 0s"},
		{name: "fan pwmSetDelay negative", fanExtra: "    pwmSetDelay: -1ms", wantErr: "fan fan: pwmSetDelay must be >= 0, got -1ms"},
		{name: "sensorStaleTimeout zero", globals: "sensorStaleTimeout: 0s", wantErr: "sensorStaleTimeout must be > 0, got 0s"},
		{name: "sensorStaleTimeout negative", globals: "sensorStaleTimeout: -1s", wantErr: "sensorStaleTimeout must be > 0, got -1s"},
		{name: "sensorStaleTimeout positive is allowed", globals: "sensorStaleTimeout: 30s"},
		{name: "sensorStaleTimeout below tempSensorPollingRate", globals: "sensorStaleTimeout: 10ms", wantErr: "sensorStaleTimeout (10ms) must be longer than tempSensorPollingRate (200ms), otherwise sensor values are stale between two readings"},
		{name: "sensorStaleTimeout equal to tempSensorPollingRate", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 1s", wantErr: "sensorStaleTimeout (1s) must be longer than tempSensorPollingRate (1s)"},
		{name: "sensorStaleTimeout below 2 x tempSensorPollingRate is only a warning", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 1500ms", wantWarning: "sensorStaleTimeout (1.5s) is shorter than 2 x tempSensorPollingRate (1s): a single late or failed reading makes the sensor values stale"},
		{name: "sensorStaleTimeout of 2 x tempSensorPollingRate is allowed", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 2s"},
		{name: "onSensorFailure max is allowed", fanExtra: "    onSensorFailure: max"},
		{name: "onSensorFailure restore is allowed", fanExtra: "    onSensorFailure: restore"},
		{name: "onSensorFailure invalid", fanExtra: "    onSensorFailure: stop", wantErr: "fan fan: invalid onSensorFailure \"stop\", must be one of: max | restore"},
		{name: "fanResponseDelay negative duration", globals: "fanResponseDelay: -500ms", wantErr: "fanResponseDelay must be >= 0, got -500ms"},
		{name: "api.maxStreamClients zero", globals: "api:\n  maxStreamClients: 0", wantErr: "api.maxStreamClients must be >= 1, got 0"},
		{name: "api.maxStreamClients 1 is allowed", globals: "api:\n  maxStreamClients: 1"},
		{name: "analysis.sampleCount zero", globals: "analysis:\n  sampleCount: 0", wantErr: "analysis.sampleCount must be >= 1, got 0"},
		{name: "analysis.sampleDelay negative", globals: "analysis:\n  sampleDelay: -1ms", wantErr: "analysis.sampleDelay must be >= 0, got -1ms"},
		{name: "analysis.settleTimeout negative", globals: "analysis:\n  settleTimeout: -1s", wantErr: "analysis.settleTimeout must be >= 0, got -1s"},
		{name: "maxRpmDiffForSettledFan negative", globals: "maxRpmDiffForSettledFan: -1", wantErr: "maxRpmDiffForSettledFan must be >= 0, got -1"},
		{name: "minPwm out of range", fanExtra: "    minPwm: 256", wantErr: "fan fan: minPwm must be in [0..255], got 256"},
		{name: "startPwm out of range", fanExtra: "    startPwm: 300", wantErr: "fan fan: startPwm must be in [0..255], got 300"},
		{name: "maxPwm out of range", fanExtra: "    maxPwm: -1", wantErr: "fan fan: maxPwm must be in [0..255], got -1"},
		{name: "minPwm, startPwm and maxPwm inconsistent", fanExtra: "    minPwm: 200\n    maxPwm: 100\n    startPwm: 300", wantErr: "fan fan: startPwm must be in [0..255], got 300"},
		{name: "minPwm > maxPwm", fanExtra: "    minPwm: 200\n    maxPwm: 100", wantErr: "fan fan: minPwm (200) must be <= maxPwm (100)"},
		{name: "startPwm > maxPwm", fanExtra: "    startPwm: 200\n    maxPwm: 100", wantErr: "fan fan: startPwm (200) must be <= maxPwm (100)"},
		{name: "minPwm == startPwm == maxPwm is allowed", fanExtra: "    minPwm: 100\n    startPwm: 100\n    maxPwm: 100"},
		{name: "minPwm > startPwm is only a warning", fanExtra: "    minPwm: 100\n    startPwm: 50", wantWarning: "fan fan: suspicious pwm config: minPwm (100) > startPwm (50)"},
		{name: "minPwm < startPwm without neverStop and kickStart off is only a warning", fanExtra: "    minPwm: 50\n    startPwm: 100\n    kickStart:\n      mode: off", wantWarning: "fan fan: minPwm (50) < startPwm (100) without neverStop"},
		{name: "minPwm < startPwm without neverStop is allowed with kickStart (default auto)", fanExtra: "    minPwm: 50\n    startPwm: 100"},
		{name: "minPwm < startPwm with neverStop is allowed", fanExtra: "    minPwm: 50\n    startPwm: 100\n    neverStop: true\n    kickStart:\n      mode: off"},
		{name: "kickStart auto is allowed", fanExtra: "    kickStart:\n      mode: auto\n      duration: 3s"},
		{name: "kickStart off is allowed", fanExtra: "    kickStart:\n      mode: off"},
		{name: "kickStart fixed is allowed", fanExtra: "    kickStart:\n      mode: fixed\n      pwm: 120\n      duration: 2s"},
		{name: "kickStart invalid mode", fanExtra: "    kickStart:\n      mode: always", wantErr: "fan fan: invalid kickStart.mode \"always\", must be one of: auto | fixed | off"},
		{name: "kickStart fixed without pwm", fanExtra: "    kickStart:\n      mode: fixed", wantErr: "fan fan: kickStart.mode: fixed requires kickStart.pwm"},
		{name: "kickStart pwm out of range", fanExtra: "    kickStart:\n      mode: fixed\n      pwm: 0", wantErr: "fan fan: kickStart.pwm must be in [1..255], got 0"},
		{name: "kickStart pwm above maxPwm", fanExtra: "    maxPwm: 100\n    kickStart:\n      mode: fixed\n      pwm: 120", wantErr: "fan fan: kickStart.pwm (120) must be <= maxPwm (100)"},
		{name: "kickStart pwm with mode auto is allowed", fanExtra: "    kickStart:\n      pwm: 120"},
		{name: "kickStart pwm with mode off is only a warning", fanExtra: "    kickStart:\n      mode: off\n      pwm: 120", wantWarning: "fan fan: kickStart.pwm has no effect with kickStart.mode: off"},
		{name: "kickStart pwm not above minPwm is only a warning", fanExtra: "    minPwm: 130\n    kickStart:\n      mode: fixed\n      pwm: 120", wantWarning: "fan fan: kickStart.pwm (120) is not above minPwm (130): with kickStart.mode: fixed or without a working RPM sensor, the fan is never kicked"},
		{name: "kickStart duration below the minimum is only a warning", fanExtra: "    kickStart:\n      duration: 200ms", wantWarning: "fan fan: kickStart.duration (200ms) is shorter than 1s, a kick is held for 1s"},
		{name: "kickStart duration negative", fanExtra: "    kickStart:\n      duration: -1s", wantErr: "fan fan: kickStart.duration must be >= 0, got -1s"},
		{name: "kickStart duration too long", fanExtra: "    kickStart:\n      duration: 2m", wantErr: "fan fan: kickStart.duration must be <= 1m0s, got 2m0s"},
		{name: "pwmMap linear value out of range", fanExtra: "    pwmMap:\n      linear:\n        0: 0\n        128: 999", wantErr: "fan 'fan': pwmMap linear value 999 (key 128) is out of range [0..255]"},
		{name: "pwmMap values value out of range", fanExtra: "    pwmMap:\n      values:\n        0: -1\n        255: 255", wantErr: "fan 'fan': pwmMap values value -1 (key 0) is out of range [0..255]"},
		{name: "setPwmToGetPwmMap linear value out of range", fanExtra: "    setPwmToGetPwmMap:\n      linear:\n        0: 0\n        255: 256", wantErr: "fan 'fan': setPwmToGetPwmMap linear value 256 (key 255) is out of range [0..255]"},
		{name: "linear curve step NaN", curves: "  - id: curve\n    linear:\n      sensor: sensor\n      steps:\n        - 40: NaN\n        - 80: 255", wantErr: "invalid curve step value 'NaN'"},
		{name: "linear curve step nan%", curves: "  - id: curve\n    linear:\n      sensor: sensor\n      steps:\n        - 40: nan%\n        - 80: 255", wantErr: "invalid curve step value 'nan%'"},
		{name: "linear curve step Inf", curves: "  - id: curve\n    linear:\n      sensor: sensor\n      steps:\n        - 40: 0\n        - 80: Inf", wantErr: "invalid curve step value 'Inf'"},
		{name: "staircase curve step NaN", curves: "  - id: curve\n    staircase:\n      sensor: sensor\n      steps:\n        - 40: NaN\n        - 80: 255", wantErr: "invalid curve step value 'NaN'"},
		{name: "pid curve setPoint NaN", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: .nan\n      p: -0.05\n      i: -0.005\n      d: -0.005", wantErr: "curve curve: setPoint must be a finite number, got NaN"},
		{name: "pid curve setPoint Inf", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: .inf\n      p: -0.05\n      i: -0.005\n      d: -0.005", wantErr: "curve curve: setPoint must be a finite number, got +Inf"},
		{name: "pid curve p NaN", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: 60\n      p: .nan\n      i: -0.005\n      d: -0.005", wantErr: "curve curve: pid.p must be a finite number, got NaN"},
		{name: "pid curve p -Inf", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: 60\n      p: -.inf\n      i: -0.005\n      d: -0.005", wantErr: "curve curve: pid.p must be a finite number, got -Inf"},
		{name: "pid curve i Inf", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: 60\n      p: -0.05\n      i: .inf\n      d: -0.005", wantErr: "curve curve: pid.i must be a finite number, got +Inf"},
		{name: "pid curve d NaN", curves: "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: 60\n      p: -0.05\n      i: -0.005\n      d: .nan", wantErr: "curve curve: pid.d must be a finite number, got NaN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })

			err := loadAndValidateYaml(t, validationGapsYaml(tt.globals, tt.fanExtra, tt.curves))

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.NotContains(t, warnings.String(), "suspicious pwm config")
				assert.NotContains(t, warnings.String(), "without neverStop")
			}
		})
	}
}

// A configured startPwm without minPwm becomes the minPwm of every fan type (hwmon and nvidia fans derive it from
// the analysis, file and cmd fans from the config), so a kickStart.pwm not above it never kicks them. A configured
// minPwm below startPwm keeps the kick.
func TestValidateKickStart_PwmNotAboveStartPwm(t *testing.T) {
	tests := []struct {
		name        string
		fanConfig   FanConfig
		minPwm      *int
		wantWarning bool
	}{
		{name: "hwmon", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}}, wantWarning: true},
		{name: "file", fanConfig: FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}}, wantWarning: true},
		{name: "cmd", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}}, wantWarning: true},
		{name: "file with minPwm below startPwm", fanConfig: FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}}, minPwm: new(50)},
		{name: "cmd with minPwm below startPwm", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}}, minPwm: new(50)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })

			startPwm, kickPwm := 120, 120
			tt.fanConfig.StartPwm = &startPwm
			tt.fanConfig.MinPwm = tt.minPwm
			tt.fanConfig.KickStart = &KickStartConfig{Mode: KickStartFixed, Pwm: &kickPwm}

			assert.NoError(t, validateKickStart(tt.fanConfig))
			if tt.wantWarning {
				assert.Contains(t, warnings.String(),
					"fan fan: kickStart.pwm (120) is not above startPwm (120), which is also minPwm: with kickStart.mode: fixed "+
						"or without a working RPM sensor, the fan is never kicked")
			} else {
				assert.NotContains(t, warnings.String(), "never kicked")
			}
		})
	}
}

// A configured maxPwm is the top of the curve scaling for every fan type, so no fan type gets a warning for it as
// such. File and cmd fans get a warning if their configured pwmMap changes maxPwm (up to 0.16 their maxPwm didn't
// limit the scaling, so it may be meant in device units). Other fans get one if maxPwm looks like a raw value of the
// configured pwmMap (at least its highest value, but mapped to a lower one). Every fan type gets one if the fan
// never spins (maxPwm 0, or mapped to 0).
func TestValidateFanPwmLimits_MaxPwm(t *testing.T) {
	percentMap := &PwmMapConfig{Linear: &PwmMapLinearConfig{0: 0, 255: 100}}
	limitingMap := &PwmMapConfig{Linear: &PwmMapLinearConfig{0: 0, 200: 200, 255: 200}}
	zeroMap := &PwmMapConfig{Values: &PwmMapValuesConfig{0: 0, 100: 100}}
	tests := []struct {
		name        string
		fanConfig   FanConfig
		maxPwm      int
		wantWarning string
	}{
		{name: "hwmon", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}}, maxPwm: 200},
		{name: "nvidia", fanConfig: FanConfig{ID: "fan", Nvidia: &NvidiaFanConfig{}}, maxPwm: 200},
		{name: "file", fanConfig: FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}}, maxPwm: 200},
		{name: "cmd", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}}, maxPwm: 200},
		{name: "cmd, identity pwmMap", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{},
			PwmMap: &PwmMapConfig{Identity: &PwmMapIdentityConfig{}}}, maxPwm: 200},
		// 100 is the highest value of the pwmMap, but the pwmMap maps 100 to 39
		// file and cmd fans: every maxPwm that the pwmMap changes (it may be meant in device units)
		{name: "cmd, percent pwmMap, maxPwm 100", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}, PwmMap: percentMap},
			maxPwm: 100, wantWarning: "fan fan: maxPwm (100) is a value before the pwmMap, which maps it to 39, so the " +
				"fan never gets faster than 39. If maxPwm is meant in the units of the device (after the pwmMap), " +
				"convert it to a value before the pwmMap, or remove it"},
		{name: "file, percent pwmMap, maxPwm 80", fanConfig: FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}, PwmMap: percentMap},
			maxPwm: 80, wantWarning: "fan fan: maxPwm (80) is a value before the pwmMap, which maps it to 31, so the fan never gets faster than 31"},
		{name: "cmd, percent pwmMap, maxPwm 50", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}, PwmMap: percentMap},
			maxPwm: 50, wantWarning: "fan fan: maxPwm (50) is a value before the pwmMap, which maps it to 19"},
		// the pwmMap doesn't change maxPwm
		{name: "cmd, limiting pwmMap, maxPwm 200", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}, PwmMap: limitingMap},
			maxPwm: 200},
		// other fans: only a maxPwm that looks like the highest raw value of the pwmMap
		{name: "hwmon, percent pwmMap, maxPwm 100", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}, PwmMap: percentMap},
			maxPwm: 100, wantWarning: "fan fan: maxPwm (100) is a value before the pwmMap, which maps it to 39, below " +
				"the highest value the pwmMap writes (100), so the fan never gets faster than 39"},
		{name: "hwmon, percent pwmMap, maxPwm 50", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}, PwmMap: percentMap},
			maxPwm: 50},
		// the fan never spins
		{name: "hwmon, maxPwm 0", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}},
			maxPwm: 0, wantWarning: "fan fan: maxPwm is 0, so the fan never spins while fan2go controls it"},
		{name: "cmd, maxPwm 0", fanConfig: FanConfig{ID: "fan", Cmd: &CmdFanConfig{}},
			maxPwm: 0, wantWarning: "fan fan: maxPwm is 0, so the fan never spins"},
		{name: "hwmon, pwmMap maps maxPwm to 0", fanConfig: FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}, PwmMap: zeroMap},
			maxPwm: 50, wantWarning: "fan fan: maxPwm (50) is a value before the pwmMap, which maps it to 0, so the fan " +
				"never spins while fan2go controls it"},
		{name: "file, pwmMap maps maxPwm to 0", fanConfig: FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}, PwmMap: zeroMap},
			maxPwm: 50, wantWarning: "fan fan: maxPwm (50) is a value before the pwmMap, which maps it to 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })

			tt.fanConfig.MaxPwm = &tt.maxPwm

			assert.NoError(t, validateFanPwmLimits(tt.fanConfig))
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.NotContains(t, warnings.String(), "maxPwm")
			}
		})
	}
}

func TestValidateConfig_OnExitSpeedWarnings(t *testing.T) {
	onExitSpeed := func(speed int) string {
		return fmt.Sprintf("    controlMode:\n      onExit:\n        speed: %d", speed)
	}
	stepPwmMap := "    pwmMap:\n      values:\n        0: 0\n        128: 3\n        255: 6"
	linearPwmMap := "    pwmMap:\n      linear:\n        0: 0\n        255: 100"
	tests := []struct {
		name     string
		fanExtra string
		// wantWarning is a substring of the expected warning about onExit.speed, empty means none is expected
		wantWarning string
	}{
		{name: "speed 0 with the autodetected pwmMap", fanExtra: onExitSpeed(0), wantWarning: "fan fan: controlMode.onExit.speed is 0, so the fan may stop when fan2go exits"},
		{name: "speed 0 mapped to 0 by the pwmMap", fanExtra: onExitSpeed(0) + "\n" + stepPwmMap,
			wantWarning: "fan fan: controlMode.onExit.speed is 0, so the fan stops when fan2go exits"},
		{name: "speed 0 mapped above 0 by the pwmMap", fanExtra: onExitSpeed(0) + "\n    pwmMap:\n      linear:\n        0: 60\n        255: 255"},
		{name: "speed mapped to 0 by the step pwmMap", fanExtra: onExitSpeed(100) + "\n" + stepPwmMap,
			wantWarning: "fan fan: controlMode.onExit.speed (100) is mapped to 0 by the pwmMap, so the fan stops when fan2go exits"},
		{name: "speed mapped to 0 by the linear pwmMap", fanExtra: onExitSpeed(1) + "\n" + linearPwmMap,
			wantWarning: "fan fan: controlMode.onExit.speed (1) is mapped to 0 by the pwmMap"},
		{name: "speed mapped to 0 with mode auto", fanExtra: "    controlMode:\n      onExit:\n        mode: auto\n        speed: 100\n" + stepPwmMap,
			wantWarning: "fan fan: controlMode.onExit.speed (100) is mapped to 0 by the pwmMap, so the fan may stop (unless it ignores the speed in controlMode.onExit.mode auto) when fan2go exits"},
		{name: "speed mapped to the value of speed 0, which isn't 0", fanExtra: onExitSpeed(100) + "\n    pwmMap:\n      values:\n        0: 2\n        128: 3\n        255: 6"},
		{name: "speed mapped above 0", fanExtra: onExitSpeed(128) + "\n" + stepPwmMap},
		{name: "speed below minPwm", fanExtra: onExitSpeed(50) + "\n    minPwm: 80\n    neverStop: true",
			wantWarning: "fan fan: controlMode.onExit.speed (50) is below minPwm (80), so the fan may stop when fan2go exits"},
		{name: "speed below startPwm", fanExtra: onExitSpeed(90) + "\n    minPwm: 80\n    startPwm: 120",
			wantWarning: "fan fan: controlMode.onExit.speed (90) is below startPwm (120), so a fan that is stopped when fan2go exits may not start again"},
		{name: "speed at minPwm and startPwm", fanExtra: onExitSpeed(120) + "\n    minPwm: 80\n    startPwm: 120"},
		{name: "speed with autodetected pwmMap", fanExtra: onExitSpeed(100)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })

			err := loadAndValidateYaml(t, validationGapsYaml("", tt.fanExtra, ""))

			// only a warning, never an error
			require.NoError(t, err)
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
				assert.Equal(t, 1, strings.Count(warnings.String(), "controlMode.onExit.speed"), warnings.String())
			} else {
				assert.NotContains(t, warnings.String(), "controlMode.onExit.speed")
			}
		})
	}
}

func TestValidateNvidiaDevice(t *testing.T) {
	tests := []struct {
		name    string
		device  string
		wantErr string
	}{
		{name: "identifier", device: "nvidia-10DE2489-0800"},
		{name: "regex", device: "nvidia-10DE.*"},
		{name: "empty", device: "", wantErr: "nvidia.device must not be empty"},
		{name: "whitespace", device: "  ", wantErr: "nvidia.device must not be empty"},
		{name: "invalid regex", device: "nvidia-(", wantErr: "nvidia.device is not a valid regex"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNvidiaDevice(tt.device)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateConfig_NvidiaDeviceIsEmpty(t *testing.T) {
	if !nvidia_base.IsNvmlSupported {
		t.Skip("built without nvml support, nvidia configs are rejected before the device is checked")
	}

	t.Run("fan", func(t *testing.T) {
		config := Configuration{
			Fans: []FanConfig{
				{ID: "gpu_fan", Curve: "curve", Nvidia: &NvidiaFanConfig{Device: "", Index: 1}},
			},
			Curves: []CurveConfig{
				{ID: "curve", Linear: &LinearCurveConfig{Sensor: "sensor", Min: 0, Max: 100}},
			},
			Sensors: []SensorConfig{
				{ID: "sensor", File: &FileSensorConfig{Path: "/tmp/temp"}},
			},
		}

		err := ValidateConfig(&config, "")

		assert.EqualError(t, err, "fan gpu_fan: nvidia.device must not be empty, use the identifier shown by 'fan2go detect', e.g. nvidia-10DE2489-0800")
	})

	t.Run("sensor", func(t *testing.T) {
		config := Configuration{
			Sensors: []SensorConfig{
				{ID: "gpu_temp", Nvidia: &NvidiaSensorConfig{Device: "", Index: 1}},
			},
		}

		err := ValidateConfig(&config, "")

		assert.EqualError(t, err, "sensor gpu_temp: nvidia.device must not be empty, use the identifier shown by 'fan2go detect', e.g. nvidia-10DE2489-0800")
	})
}

// TestValidateConfig_CurveAndControlAlgorithmGaps covers curve and control algorithm configs that used to load
// without error, but make fan2go control the fans wrongly.
func TestValidateConfig_CurveAndControlAlgorithmGaps(t *testing.T) {
	linearCurve := func(body string) string {
		return "  - id: curve\n    linear:\n      sensor: sensor\n" + body
	}
	staircaseCurve := func(body string) string {
		return "  - id: curve\n    staircase:\n      sensor: sensor\n      steps:\n        - 40: 50\n        - 60: 255\n" + body
	}
	pidCurve := func(gains string) string {
		return "  - id: curve\n    pid:\n      sensor: sensor\n      setPoint: 60\n" + gains
	}
	pidAlgorithm := func(gains string) string {
		return "    controlAlgorithm:\n      pid:\n" + gains
	}
	tests := []struct {
		name     string
		globals  string
		fanExtra string
		curves   string
		// wantErr is a substring of the expected error, empty means no error
		wantErr string
		// wantWarning is a substring of an expected warning, empty means no warning is expected
		// (except for unrelated ones, see unrelatedWarnings)
		wantWarning string
	}{
		{name: "valid base config"},

		// linear curves
		{name: "linear curve with min/max", curves: linearCurve("      min: 40\n      max: 80")},
		{name: "linear curve with negative min", curves: linearCurve("      min: -10\n      max: 0")},
		{name: "linear curve without steps and min/max", curves: linearCurve(""), wantErr: "curve curve: linear curve needs either steps or min and max"},
		{name: "linear curve with only min", curves: linearCurve("      min: 40"), wantErr: "curve curve: min (40) must be < max (0)"},
		{name: "linear curve with min == max", curves: linearCurve("      min: 60\n      max: 60"), wantErr: "curve curve: min (60) must be < max (60)"},
		{name: "linear curve with min > max", curves: linearCurve("      min: 80\n      max: 40"), wantErr: "curve curve: min (80) must be < max (40)"},
		{name: "linear curve with empty steps", curves: linearCurve("      steps: {}"), wantErr: "curve curve: linear curve needs either steps or min and max"},
		{name: "linear curve with hysteresis", curves: linearCurve("      min: 40\n      max: 80\n      hysteresis:\n        down: 2.5")},
		{name: "linear curve with negative hysteresis", curves: linearCurve("      min: 40\n      max: 80\n      hysteresis:\n        down: -1"), wantErr: "curve curve: hysteresis.down must be a finite number >= 0, got -1"},
		{name: "linear curve with NaN hysteresis", curves: linearCurve("      min: 40\n      max: 80\n      hysteresis:\n        down: .nan"), wantErr: "curve curve: hysteresis.down must be a finite number >= 0, got NaN"},
		{name: "linear curve with steps and min/max", curves: linearCurve("      min: 40\n      max: 80\n      steps:\n        - 40: 0\n        - 80: 255"), wantWarning: "curve curve: both steps and min/max are set, min/max are ignored"},

		// staircase curves
		{name: "staircase curve with integer hysteresis", curves: staircaseCurve("      hysteresis:\n        down: 6")},
		{name: "staircase curve with fractional hysteresis", curves: staircaseCurve("      hysteresis:\n        down: 2.5")},
		{name: "staircase curve with negative hysteresis", curves: staircaseCurve("      hysteresis:\n        down: -3"), wantErr: "curve curve: hysteresis.down must be a finite number >= 0, got -3"},
		{name: "staircase curve with NaN hysteresis", curves: staircaseCurve("      hysteresis:\n        down: .nan"), wantErr: "curve curve: hysteresis.down must be a finite number >= 0, got NaN"},

		// pid curves
		{name: "pid curve with negative gains", curves: pidCurve("      p: -0.05\n      i: -0.005\n      d: -0.005")},
		{name: "pid curve with mixed gains", curves: pidCurve("      p: -0.05\n      i: 0.005")},
		{name: "pid curve with positive gains", curves: pidCurve("      p: 0.05\n      i: 0.005\n      d: 0.005"), wantWarning: "curve curve: all PID constants are positive"},
		{name: "pid curve with only a positive p", curves: pidCurve("      p: 0.05"), wantWarning: "curve curve: all PID constants are positive"},

		// pid control algorithm
		{name: "pid control algorithm with defaults", fanExtra: "    controlAlgorithm: pid"},
		{name: "pid control algorithm with custom gains", fanExtra: pidAlgorithm("        p: 0.1\n        i: 0.3\n        d: 0")},
		{name: "pid control algorithm with i: 0", fanExtra: pidAlgorithm("        p: 0.1\n        i: 0\n        d: 0.01"), wantErr: "fan fan: controlAlgorithm.pid.i must be > 0, got 0 (the defaults are p: 0.05, i: 0.4, d: 0.01)"},
		// an omitted gain takes its default
		{name: "pid control algorithm with omitted i", fanExtra: pidAlgorithm("        p: 0.1")},
		{name: "pid control algorithm with only i", fanExtra: pidAlgorithm("        i: 0.3")},
		{name: "pid control algorithm with the internal key", fanExtra: pidAlgorithm("        i: 0.3\n        __defaulted_gains: [p]"), wantWarning: "Unknown configuration key in controlAlgorithm.pid: __defaulted_gains (ignored)"},
		// a filled default can make a config unstable that was stable with the gain at 0 (before 1.0.0), the error says so
		{name: "pid control algorithm with omitted d is unstable at 20ms", globals: "fanController:\n  adjustmentTickRate: 20ms", fanExtra: pidAlgorithm("        p: 0.05\n        i: 0.4"), wantErr: "fan fan: controlAlgorithm.pid (p: 0.05, i: 0.4, d: 0.01) is unstable with fanController.adjustmentTickRate 20ms, its output would oscillate between 0 and 255. Lower i (for a slow adjustmentTickRate) or d (for a fast one), change the adjustmentTickRate, or use controlAlgorithm: direct (d was omitted and defaults to 0.01, before 1.0.0 an omitted gain was 0; set d: 0 to keep the old behaviour)"},
		{name: "pid control algorithm with explicit d: 0 is stable at 20ms", globals: "fanController:\n  adjustmentTickRate: 20ms", fanExtra: pidAlgorithm("        p: 0.05\n        i: 0.4\n        d: 0")},
		{name: "pid control algorithm with omitted p and d overshoots", globals: "fanController:\n  adjustmentTickRate: 1s", fanExtra: pidAlgorithm("        i: 0.4"), wantWarning: "(p and d were omitted and default to 0.05 and 0.01, before 1.0.0 an omitted gain was 0; set p: 0 and d: 0 to keep the old behaviour)"},
		{name: "pid control algorithm with negative i", fanExtra: pidAlgorithm("        p: 0.1\n        i: -0.4"), wantErr: "fan fan: controlAlgorithm.pid.i must be > 0, got -0.4"},
		{name: "pid control algorithm with NaN i", fanExtra: pidAlgorithm("        p: 0.1\n        i: .nan"), wantErr: "fan fan: controlAlgorithm.pid.i must be a finite number, got NaN"},
		{name: "pid control algorithm with NaN p", fanExtra: pidAlgorithm("        p: .nan\n        i: 0.4"), wantErr: "fan fan: controlAlgorithm.pid.p must be a finite number, got NaN"},
		{name: "pid control algorithm with Inf d", fanExtra: pidAlgorithm("        i: 0.4\n        d: .inf"), wantErr: "fan fan: controlAlgorithm.pid.d must be a finite number, got +Inf"},
		{name: "pid control algorithm with all gains 0", fanExtra: pidAlgorithm("        p: 0\n        i: 0\n        d: 0"), wantErr: "fan fan: all PID constants are zero"},
		{name: "direct control algorithm", fanExtra: "    controlAlgorithm: direct"},
		{name: "direct and pid control algorithm", fanExtra: "    controlAlgorithm:\n      direct:\n        rampUp: 10\n      pid:\n        p: 0.05\n        i: 0.4", wantErr: "fan fan: controlAlgorithm can only be one of: direct | pid"},

		// removed controlLoop: an error with the replacement (omitted gains were 0)
		{name: "controlLoop", fanExtra: "    controlLoop:\n      p: 0.05\n      i: 0.4\n      d: 0.01", wantErr: "fan fan: controlLoop was removed in 1.0.0, replace it with controlAlgorithm.pid. e.g.:\n    controlAlgorithm:\n      pid:\n        p: 0.05\n        i: 0.4\n        d: 0.01\nor remove it"},
		{name: "controlLoop with omitted gains", fanExtra: "    controlLoop:\n      i: 0.4", wantErr: "      pid:\n        p: 0\n        i: 0.4\n        d: 0\n"},
		{name: "controlLoop without i", fanExtra: "    controlLoop:\n      p: 0.1\n      d: 0.01", wantErr: "controlAlgorithm.pid needs i > 0 (a loop with only P or PD is no longer supported: its output settled at a fraction of the curve value), so the example uses the default i: 0.4. e.g.:\n    controlAlgorithm:\n      pid:\n        p: 0.1\n        i: 0.4\n        d: 0.01\n"},
		{name: "controlLoop with i: 0", fanExtra: "    controlLoop:\n      p: 0.1\n      i: 0", wantErr: "so the example uses the default i: 0.4"},
		{name: "controlLoop and controlAlgorithm", fanExtra: "    controlLoop:\n      p: 0.05\n      i: 0.4\n    controlAlgorithm: direct", wantErr: "fan fan: controlLoop was removed in 1.0.0, remove it and replace your controlAlgorithm with controlAlgorithm.pid. e.g.:"},
		{name: "controlLoop as a string", fanExtra: "    controlLoop: pid", wantErr: "fan fan: controlLoop was removed in 1.0.0, replace it with:\n    controlAlgorithm: pid\nor remove it"},

		// stability of the pid control algorithm
		{name: "pid control algorithm with the default gains overshoots at 1s", globals: "fanController:\n  adjustmentTickRate: 1s", fanExtra: "    controlAlgorithm: pid", wantWarning: "fan fan: controlAlgorithm.pid (p: 0.05, i: 0.4, d: 0.01) overshoots a change of the curve value by about 8% with fanController.adjustmentTickRate 1s"},
		{name: "pid control algorithm with the default gains is unstable at 10ms", globals: "fanController:\n  adjustmentTickRate: 10ms", fanExtra: "    controlAlgorithm: pid", wantErr: "fan fan: controlAlgorithm.pid (p: 0.05, i: 0.4, d: 0.01) is unstable with fanController.adjustmentTickRate 10ms"},
		// without controlAlgorithm, a fan uses direct, which has no stability limit
		{name: "default control algorithm isn't checked for stability at 3s", globals: "fanController:\n  adjustmentTickRate: 3s"},
		{name: "default control algorithm isn't checked for stability at 10ms", globals: "fanController:\n  adjustmentTickRate: 10ms"},
		{name: "explicit pid control algorithm is unstable", globals: "fanController:\n  adjustmentTickRate: 3s", fanExtra: "    controlAlgorithm: pid", wantErr: "fan fan: controlAlgorithm.pid (p: 0.05, i: 0.4, d: 0.01) is unstable"},
		{name: "pid control algorithm with lower i is stable at 3s", globals: "fanController:\n  adjustmentTickRate: 3s", fanExtra: pidAlgorithm("        p: 0.05\n        i: 0.05\n        d: 0.01")},
		{name: "pid control algorithm with a large i overshoots", fanExtra: pidAlgorithm("        p: 0.05\n        i: 4\n        d: 0"), wantWarning: "fan fan: controlAlgorithm.pid (p: 0.05, i: 4, d: 0) overshoots"},
		// a slow fan runs the loop at a step of max(1s, adjustmentTickRate)
		{name: "pid control algorithm unstable at the gap time step", fanExtra: pidAlgorithm("        p: 0.05\n        i: 1.25\n        d: 0"), wantWarning: "fan fan: controlAlgorithm.pid (p: 0.05, i: 1.25, d: 0) is unstable at a time step of 1s"},
		{name: "pid control algorithm with the default gains is stable at the gap time step", globals: "fanController:\n  adjustmentTickRate: 200ms", fanExtra: "    controlAlgorithm: pid"},
		{name: "direct control algorithm isn't checked for stability", globals: "fanController:\n  adjustmentTickRate: 3s", fanExtra: "    controlAlgorithm: direct"},
	}

	// warnings that the configs above may log, unrelated to the tested checks
	unrelatedWarnings := []string{"Unused"}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })

			err := loadAndValidateYaml(t, validationGapsYaml(tt.globals, tt.fanExtra, tt.curves))

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				for _, line := range strings.Split(strings.TrimSpace(warnings.String()), "\n") {
					if line == "" || slices.ContainsFunc(unrelatedWarnings, func(w string) bool { return strings.Contains(line, w) }) {
						continue
					}
					t.Errorf("unexpected warning: %s", line)
				}
			}
		})
	}
}

func TestWarnAboutCmdSensorTimeouts(t *testing.T) {
	staleTimeout := UnitDuration(10 * time.Second)
	tests := []struct {
		name        string
		timeout     UnitDuration
		wantWarning bool
	}{
		{name: "default timeout", timeout: 0},
		{name: "shorter than sensorStaleTimeout", timeout: UnitDuration(9 * time.Second)},
		{name: "equal to sensorStaleTimeout", timeout: UnitDuration(10 * time.Second), wantWarning: true},
		{name: "longer than sensorStaleTimeout", timeout: UnitDuration(30 * time.Second), wantWarning: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnings bytes.Buffer
			oldWarning := pterm.Warning
			pterm.Warning = *pterm.Warning.WithWriter(&warnings)
			t.Cleanup(func() { pterm.Warning = oldWarning })
			config := Configuration{
				SensorStaleTimeout: &staleTimeout,
				Sensors: []SensorConfig{
					{ID: "cmd_sensor", Cmd: &CmdSensorConfig{Exec: "/bin/true", Timeout: tt.timeout}},
					{ID: "file_sensor", File: &FileSensorConfig{Path: "/dev/null"}},
				},
			}

			warnAboutCmdSensorTimeouts(&config)

			if tt.wantWarning {
				assert.Contains(t, warnings.String(), fmt.Sprintf("sensor cmd_sensor: cmd.timeout (%s) is not shorter than sensorStaleTimeout (10s)", tt.timeout))
			} else {
				assert.Empty(t, warnings.String())
			}
		})
	}
}

func TestWarnAboutCmdSensorTimeouts_UsesTheDefaultSensorStaleTimeout(t *testing.T) {
	var warnings bytes.Buffer
	oldWarning := pterm.Warning
	pterm.Warning = *pterm.Warning.WithWriter(&warnings)
	t.Cleanup(func() { pterm.Warning = oldWarning })
	// default sensorStaleTimeout: 10 x tempSensorPollingRate = 20s
	config := Configuration{
		TempSensorPollingRate: 2 * time.Second,
		Sensors: []SensorConfig{
			{ID: "cmd_sensor", Cmd: &CmdSensorConfig{Exec: "/bin/true", Timeout: UnitDuration(15 * time.Second)}},
		},
	}

	warnAboutCmdSensorTimeouts(&config)
	assert.Empty(t, warnings.String())

	config.Sensors[0].Cmd.Timeout = UnitDuration(20 * time.Second)
	warnAboutCmdSensorTimeouts(&config)
	assert.Contains(t, warnings.String(), "sensor cmd_sensor: cmd.timeout (20s) is not shorter than sensorStaleTimeout (20s)")
}

func TestValidateConfig_OvershootWarningOncePerAlgorithm(t *testing.T) {
	var warnings bytes.Buffer
	oldWarning := pterm.Warning
	pterm.Warning = *pterm.Warning.WithWriter(&warnings)
	t.Cleanup(func() { pterm.Warning = oldWarning })

	// GIVEN: two fans with the default pid gains, one with its own gains, all overshooting at 1s,
	// and one with the default control algorithm (direct)
	yaml := validationGapsYaml("fanController:\n  adjustmentTickRate: 1s", "    controlAlgorithm: pid", "") + `
  - id: fan2
    curve: curve
    file:
      path: /dev/null
    controlAlgorithm: pid
  - id: fan4
    curve: curve
    file:
      path: /dev/null
  - id: fan3
    curve: curve
    file:
      path: /dev/null
    controlAlgorithm:
      pid:
        p: 0.05
        i: 0.6
`

	// WHEN
	err := loadAndValidateYaml(t, yaml)

	// THEN: one warning per distinct algorithm, with the ids of its fans
	assert.NoError(t, err)
	assert.Equal(t, 2, strings.Count(warnings.String(), "overshoots"), warnings.String())
	assert.Contains(t, warnings.String(), "fans fan, fan2: controlAlgorithm.pid (p: 0.05, i: 0.4, d: 0.01) overshoots")
	assert.Contains(t, warnings.String(), "fan fan3: controlAlgorithm.pid (p: 0.05, i: 0.6, d: 0.01) overshoots")
}

// staircase hysteresis.down is a float like linear hysteresis.down: a fraction is kept, not truncated,
// and a plain integer still works.
func TestLoadConfig_StaircaseHysteresisDown(t *testing.T) {
	tests := []struct {
		down string
		want float64
	}{
		{down: "6", want: 6},
		{down: "2.5", want: 2.5},
	}
	for _, tt := range tests {
		t.Run(tt.down, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			setDefaultValues()
			viper.SetConfigType("yaml")
			yaml := validationGapsYaml("", "", "  - id: curve\n    staircase:\n      sensor: sensor\n      hysteresis:\n        down: "+tt.down+"\n      steps:\n        - 40: 50\n        - 60: 255\n")
			require.NoError(t, viper.ReadConfig(strings.NewReader(yaml)))

			cfg, err := LoadConfig()

			require.NoError(t, err)
			require.NoError(t, ValidateConfig(&cfg, ""))
			assert.Equal(t, tt.want, cfg.Curves[0].Staircase.Hysteresis.Down)
		})
	}
}

// In the object form of controlAlgorithm.pid, each omitted gain takes its default, not 0. A gain set to 0 stays 0.
func TestLoadConfig_PidControlAlgorithmOmittedGains(t *testing.T) {
	tests := []struct {
		name  string
		gains string
		want  PidControlAlgorithmConfig
	}{
		{name: "only i", gains: "        i: 0.5", want: PidControlAlgorithmConfig{P: 0.05, I: 0.5, D: 0.01, DefaultedGains: []string{"p", "d"}}},
		{name: "only p", gains: "        p: 0.1", want: PidControlAlgorithmConfig{P: 0.1, I: 0.4, D: 0.01, DefaultedGains: []string{"i", "d"}}},
		{name: "explicit 0", gains: "        p: 0\n        i: 0.3\n        d: 0", want: PidControlAlgorithmConfig{P: 0, I: 0.3, D: 0}},
		{name: "all set", gains: "        p: 0.2\n        i: 0.1\n        d: 0.02", want: PidControlAlgorithmConfig{P: 0.2, I: 0.1, D: 0.02}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			setDefaultValues()
			viper.SetConfigType("yaml")
			yaml := validationGapsYaml("", "    controlAlgorithm:\n      pid:\n"+tt.gains, "")
			require.NoError(t, viper.ReadConfig(strings.NewReader(yaml)))

			cfg, err := LoadConfig()

			require.NoError(t, err)
			require.NotNil(t, cfg.Fans[0].ControlAlgorithm)
			require.NotNil(t, cfg.Fans[0].ControlAlgorithm.Pid)
			got := *cfg.Fans[0].ControlAlgorithm.Pid
			if len(got.DefaultedGains) == 0 {
				got.DefaultedGains = nil
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// The string form pid had the default gains before 1.0.0 too, so its stability error has no hint about omitted gains.
func TestValidateConfig_PidStringFormHasNoOmittedGainsHint(t *testing.T) {
	err := loadAndValidateYaml(t, validationGapsYaml("fanController:\n  adjustmentTickRate: 10ms", "    controlAlgorithm: pid", ""))

	require.ErrorContains(t, err, "is unstable with fanController.adjustmentTickRate 10ms")
	assert.NotContains(t, err.Error(), "omitted")
}

// A file or cmd fan isn't analyzed, so its neverStop floor is the configured minPwm, else the configured startPwm,
// else 0. The floor is a value before the pwmMap: validation rejects it if it is written as raw PWM 0 (the floor
// itself without a configured pwmMap, else the value the pwmMap maps it to), because a curve value of 0 then stops
// the fan. hwmon fans get their minPwm from the analysis at runtime and aren't checked.
func TestValidateNeverStopFloor(t *testing.T) {
	const wantErr = "fan fan: neverStop on a file or cmd fan needs a floor (minPwm, else startPwm) that the pwmMap " +
		"doesn't map to 0, otherwise a curve value of 0 writes raw PWM 0 and stops the fan: set minPwm (a value " +
		"before the pwmMap) to the lowest value that keeps the fan spinning"
	file := func() FanConfig { return FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}} }
	cmd := func() FanConfig { return FanConfig{ID: "fan", Cmd: &CmdFanConfig{}} }
	hwmon := func() FanConfig { return FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}} }
	// maps every value below 37 to raw 0
	lowMap := &PwmMapConfig{Linear: &PwmMapLinearConfig{0: 0, 255: 7}}
	// maps 0 to a spinning raw value
	raisedMap := &PwmMapConfig{Linear: &PwmMapLinearConfig{0: 40, 255: 255}}
	stepMap := &PwmMapConfig{Values: &PwmMapValuesConfig{0: 0, 20: 0, 30: 60, 255: 255}}
	identityMap := &PwmMapConfig{Identity: &PwmMapIdentityConfig{}}
	autodetectMap := &PwmMapConfig{Autodetect: &PwmMapAutodetectConfig{}}
	tests := []struct {
		name      string
		fanConfig FanConfig
		neverStop bool
		minPwm    *int
		startPwm  *int
		pwmMap    *PwmMapConfig
		wantError bool
	}{
		{name: "file, neverStop, no minPwm or startPwm", fanConfig: file(), neverStop: true, wantError: true},
		{name: "cmd, neverStop, no minPwm or startPwm", fanConfig: cmd(), neverStop: true, wantError: true},
		{name: "file, neverStop, minPwm 0", fanConfig: file(), neverStop: true, minPwm: new(0), wantError: true},
		{name: "cmd, neverStop, startPwm 0", fanConfig: cmd(), neverStop: true, startPwm: new(0), wantError: true},
		{name: "file, neverStop, minPwm 0 wins over startPwm", fanConfig: file(), neverStop: true, minPwm: new(0),
			startPwm: new(30), wantError: true},
		{name: "file, neverStop, minPwm", fanConfig: file(), neverStop: true, minPwm: new(30)},
		{name: "cmd, neverStop, startPwm", fanConfig: cmd(), neverStop: true, startPwm: new(30)},
		{name: "file, without neverStop", fanConfig: file()},
		{name: "cmd, without neverStop, minPwm 0", fanConfig: cmd(), minPwm: new(0)},
		{name: "hwmon, neverStop, no minPwm or startPwm", fanConfig: hwmon(), neverStop: true},
		{name: "cmd, neverStop, minPwm mapped to raw 0", fanConfig: cmd(), neverStop: true, minPwm: new(10),
			pwmMap: lowMap, wantError: true},
		{name: "file, neverStop, startPwm mapped to raw 0", fanConfig: file(), neverStop: true, startPwm: new(30),
			pwmMap: lowMap, wantError: true},
		{name: "cmd, neverStop, minPwm mapped above raw 0", fanConfig: cmd(), neverStop: true, minPwm: new(40),
			pwmMap: lowMap},
		{name: "file, neverStop, values pwmMap maps minPwm to raw 0", fanConfig: file(), neverStop: true,
			minPwm: new(25), pwmMap: stepMap, wantError: true},
		{name: "file, neverStop, values pwmMap maps minPwm above raw 0", fanConfig: file(), neverStop: true,
			minPwm: new(30), pwmMap: stepMap},
		{name: "file, neverStop, no minPwm, pwmMap maps 0 to a spinning value", fanConfig: file(), neverStop: true,
			pwmMap: raisedMap},
		{name: "cmd, neverStop, identity pwmMap, no minPwm", fanConfig: cmd(), neverStop: true, pwmMap: identityMap,
			wantError: true},
		{name: "cmd, neverStop, autodetect pwmMap, no minPwm", fanConfig: cmd(), neverStop: true,
			pwmMap: autodetectMap, wantError: true},
		{name: "cmd, neverStop, autodetect pwmMap, minPwm", fanConfig: cmd(), neverStop: true, minPwm: new(30),
			pwmMap: autodetectMap},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.fanConfig.NeverStop = tt.neverStop
			tt.fanConfig.MinPwm = tt.minPwm
			tt.fanConfig.StartPwm = tt.startPwm
			tt.fanConfig.PwmMap = tt.pwmMap

			err := validateNeverStopFloor(tt.fanConfig)

			if tt.wantError {
				assert.EqualError(t, err, wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// The neverStop floor check is part of the config validation, so `fan2go config validate` and the daemon reject
// such a config.
func TestValidateConfig_NeverStopFileFanWithoutFloor(t *testing.T) {
	err := loadAndValidateYaml(t, validationGapsYaml("", "    neverStop: true", ""))
	assert.ErrorContains(t, err, "fan fan: neverStop on a file or cmd fan needs a floor (minPwm, else startPwm)")

	assert.NoError(t, loadAndValidateYaml(t, validationGapsYaml("", "    neverStop: true\n    minPwm: 30", "")))
	assert.NoError(t, loadAndValidateYaml(t, validationGapsYaml("", "    neverStop: true\n    startPwm: 30", "")))

	// the floor is checked after the pwmMap: minPwm 10 is written as raw PWM 0
	lowMap := "\n    pwmMap:\n      linear:\n        0: 0\n        255: 7"
	err = loadAndValidateYaml(t, validationGapsYaml("", "    neverStop: true\n    minPwm: 10"+lowMap, ""))
	assert.ErrorContains(t, err, "fan fan: neverStop on a file or cmd fan needs a floor (minPwm, else startPwm)")
	// a pwmMap that maps 0 to a spinning value keeps the fan spinning without minPwm
	raisedMap := "\n    pwmMap:\n      linear:\n        0: 40\n        255: 255"
	assert.NoError(t, loadAndValidateYaml(t, validationGapsYaml("", "    neverStop: true"+raisedMap, "")))
}

func TestValidateSensors_HwmonChannel(t *testing.T) {
	tests := []struct {
		name    string
		hwmon   HwMonSensorConfig
		wantErr string
	}{
		{name: "channel", hwmon: HwMonSensorConfig{Platform: "coretemp", Channel: 2}},
		{name: "no channel", hwmon: HwMonSensorConfig{Platform: "coretemp"},
			wantErr: "sensor cpu: hwMon.channel must be >= 1, got 0 (the N of tempN_input, shown by `fan2go detect`)"},
		{name: "negative channel", hwmon: HwMonSensorConfig{Platform: "coretemp", Channel: -1},
			wantErr: "sensor cpu: hwMon.channel must be >= 1, got -1"},
		// removed index: an error that points to fan2go detect
		{name: "removed index", hwmon: HwMonSensorConfig{Platform: "coretemp", Index: 1},
			wantErr: "sensor cpu: hwMon.index was removed in 1.0.0, replace it with hwMon.channel. The channel is the N of " +
				"tempN_input and can differ from the index: run `fan2go detect` and use the number in the Channel column " +
				"of the sensor in the table of platform coretemp (the index counted the rows of that table, from 1)"},
		{name: "removed index with channel", hwmon: HwMonSensorConfig{Platform: "coretemp", Index: 1, Channel: 2},
			wantErr: "sensor cpu: hwMon.index was removed in 1.0.0, remove it (hwMon.channel replaces it)."},
		{name: "removed negative index", hwmon: HwMonSensorConfig{Platform: "coretemp", Index: -1},
			wantErr: "sensor cpu: hwMon.index was removed in 1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hwmon := tt.hwmon
			config := Configuration{Sensors: []SensorConfig{{ID: "cpu", HwMon: &hwmon}}}

			err := validateSensors(&config)

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestValidateSensors_Function(t *testing.T) {
	disk := func(id string) SensorConfig {
		return SensorConfig{ID: id, Disk: &DiskSensorConfig{Device: id}}
	}
	function := func(id string, sensors ...string) SensorConfig {
		return SensorConfig{ID: id, Function: &FunctionSensorConfig{Type: FunctionMaximum, Sensors: sensors}}
	}

	tests := []struct {
		name    string
		sensors []SensorConfig
		wantErr string
	}{
		{name: "valid", sensors: []SensorConfig{disk("sda"), disk("sdb"), function("disks", "sda", "sdb")}},
		{name: "self reference", sensors: []SensorConfig{disk("sda"), function("disks", "sda", "disks")},
			wantErr: "sensor disks: a sensor cannot reference itself"},
		{name: "missing sensor", sensors: []SensorConfig{disk("sda"), function("disks", "sda", "sdb")},
			wantErr: "sensor disks: no sensor definition with id 'sdb' found"},
		{name: "cycle", sensors: []SensorConfig{disk("sda"), function("a", "sda", "b"), function("b", "sda", "a")},
			wantErr: "you have created a sensor dependency cycle"},
		{name: "function sensor of function sensors", sensors: []SensorConfig{function("all", "a", "sda"), function("a", "sda", "sdb"), disk("sda"), disk("sdb")}},
		{name: "one sensor", sensors: []SensorConfig{disk("sda"), function("disks", "sda")},
			wantErr: "sensor disks: function sensors must reference at least 2 other sensors"},
		{name: "unknown type", sensors: []SensorConfig{disk("sda"), disk("sdb"),
			{ID: "disks", Function: &FunctionSensorConfig{Type: "max", Sensors: []string{"sda", "sdb"}}}},
			wantErr: "sensor disks: unsupported function type 'max', use one of: minimum | average | maximum | delta | sum | difference"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := Configuration{Sensors: tt.sensors}

			err := validateSensors(&config)

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestValidateSensors_SensorOfFunctionSensorIsInUse(t *testing.T) {
	// GIVEN
	warnings := captureWarnings(t)
	config := Configuration{
		Sensors: []SensorConfig{
			{ID: "sda", Disk: &DiskSensorConfig{Device: "sda"}},
			{ID: "sdb", Disk: &DiskSensorConfig{Device: "sdb"}},
			{ID: "disks", Function: &FunctionSensorConfig{Type: FunctionMaximum, Sensors: []string{"sda", "sdb"}}},
		},
		Curves: []CurveConfig{
			{ID: "curve", Linear: &LinearCurveConfig{Sensor: "disks"}},
		},
	}

	// WHEN
	err := validateSensors(&config)

	// THEN
	assert.NoError(t, err)
	assert.NotContains(t, warnings.String(), "Unused sensor configuration")
}

func TestLoadConfig_RemovedHwmonSensorIndex_IsDecoded(t *testing.T) {
	// WHEN
	cfg, err := loadConfigFromYamlWithError(t, "sensors:\n  - id: cpu\n    hwMon:\n      platform: coretemp\n      index: 3\n")

	// THEN: decoded, so that the validation can reject it
	require.NoError(t, err)
	require.Len(t, cfg.Sensors, 1)
	require.NotNil(t, cfg.Sensors[0].HwMon)
	assert.Equal(t, 3, cfg.Sensors[0].HwMon.Index)
}

// The hwmon keys that fan2go sets when it resolves a fan or sensor can't be configured.
func TestValidateConfig_RuntimeOnlyKeys(t *testing.T) {
	configYaml := func(fanHwMon, sensorHwMon string) string {
		return `
sensors:
  - id: sensor
    hwMon:
      platform: coretemp
      channel: 1
` + sensorHwMon + `
curves:
  - id: curve
    linear:
      sensor: sensor
      steps:
        - 40: 0
        - 80: 255
fans:
  - id: fan
    curve: curve
    hwMon:
      platform: nct6798
      rpmChannel: 1
` + fanHwMon
	}
	tests := []struct {
		name        string
		fanHwMon    string
		sensorHwMon string
		// wantErr is the expected error, empty means no error
		wantErr string
	}{
		{name: "none"},
		{name: "fan pwmPath", fanHwMon: "      pwmPath: /etc/shadow", wantErr: "fan fan: hwMon.pwmPath is set by fan2go and can't be configured, remove it from the config file"},
		{name: "fan sysfsPath", fanHwMon: "      sysfsPath: /sys/class/hwmon/hwmon4", wantErr: "fan fan: hwMon.sysfsPath is set by fan2go"},
		{name: "fan rpmInputPath", fanHwMon: "      rpmInputPath: /tmp/x", wantErr: "fan fan: hwMon.rpmInputPath is set by fan2go"},
		{name: "fan pwmEnablePath", fanHwMon: "      pwmEnablePath: /tmp/x", wantErr: "fan fan: hwMon.pwmEnablePath is set by fan2go"},
		{name: "fan hwmonName", fanHwMon: "      hwmonName: corsaircpro", wantErr: "fan fan: hwMon.hwmonName is set by fan2go"},
		{name: "fan modalias", fanHwMon: "      modalias: platform:it87", wantErr: "fan fan: hwMon.modalias is set by fan2go"},
		{name: "fan several keys", fanHwMon: "      pwmPath: /tmp/x\n      hwmonName: nct6798", wantErr: "fan fan: hwMon.pwmPath, hwMon.hwmonName are set by fan2go and can't be configured, remove them from the config file"},
		{name: "sensor tempInput", sensorHwMon: "      tempInput: /etc/shadow", wantErr: "sensor sensor: hwMon.tempInput is set by fan2go and can't be configured, remove it from the config file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := loadAndValidateYaml(t, configYaml(tt.fanHwMon, tt.sensorHwMon))
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
			assert.True(t, IsConfigError(err))
		})
	}
}

func cmdUserTestConfig(cmdUser string, runAsRoot bool) *Configuration {
	return &Configuration{
		CmdUser: cmdUser,
		Sensors: []SensorConfig{{ID: "sensor", Cmd: &CmdSensorConfig{Exec: "/usr/bin/true", RunAsRoot: runAsRoot}}},
	}
}

// fakeCmdUserEnvironment makes validateCmdUser see the given effective uid and a user database without users.
func fakeCmdUserEnvironment(t *testing.T, euid int) {
	t.Helper()
	geteuid = func() int { return euid }
	lookupCmdUser = func(name string) (*util.CmdUser, error) { return nil, fmt.Errorf("user %s doesn't exist", name) }
	t.Cleanup(func() {
		geteuid = os.Geteuid
		lookupCmdUser = util.LookupCmdUser
	})
}

func TestValidateCmdUser(t *testing.T) {
	tests := []struct {
		name        string
		config      *Configuration
		euid        int
		expectedErr string
	}{
		{name: "empty cmdUser means the default", config: cmdUserTestConfig("", false), euid: 0,
			expectedErr: "cmdUser: user fan2go doesn't exist"},
		{name: "missing user, fan2go runs as root", config: cmdUserTestConfig("fan2go", false), euid: 0,
			expectedErr: "cmdUser: user fan2go doesn't exist. The commands of cmd fans and sensors run as this user"},
		{name: "missing user, fan2go doesn't run as root", config: cmdUserTestConfig("fan2go", false), euid: 1000},
		{name: "missing user, every command runs as root", config: cmdUserTestConfig("fan2go", true), euid: 0},
		{name: "missing user, no commands", config: &Configuration{CmdUser: "fan2go"}, euid: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeCmdUserEnvironment(t, tt.euid)

			err := validateCmdUser(tt.config)

			if tt.expectedErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.expectedErr)
			}
		})
	}
}

func TestValidateCmdUser_FanCommandWithoutRunAsRoot_NeedsTheUser(t *testing.T) {
	fakeCmdUserEnvironment(t, 0)
	config := &Configuration{CmdUser: "fan2go", Fans: []FanConfig{{ID: "fan", Cmd: &CmdFanConfig{
		SetPwm: &ExecConfig{Exec: "/usr/bin/true", RunAsRoot: true},
		GetRpm: &ExecConfig{Exec: "/usr/bin/true"},
	}}}}

	err := validateCmdUser(config)

	assert.ErrorContains(t, err, "user fan2go doesn't exist")
}

func TestCmdRunAs(t *testing.T) {
	saved := CurrentConfig
	t.Cleanup(func() { CurrentConfig = saved })

	CurrentConfig = Configuration{CmdUser: "fan-commands"}
	assert.Equal(t, "", CmdRunAs(true))
	assert.Equal(t, "fan-commands", CmdRunAs(false))

	// e.g. no config could be loaded: never root
	CurrentConfig = Configuration{}
	assert.Equal(t, DefaultCmdUser, CmdRunAs(false))
}

// NVML counts fans from 0, fan2go from 1: a missing index would address fan -1.
func TestValidateFans_NvidiaIndexIsRequired(t *testing.T) {
	if !nvidia_base.IsNvmlSupported {
		t.Skip("built without nvml")
	}
	config := &Configuration{Fans: []FanConfig{{ID: "gpu", Curve: "c", Nvidia: &NvidiaFanConfig{Device: "nvidia-10DE2489-0800"}}}}
	assert.ErrorContains(t, validateFans(config), "fan gpu: nvidia.index must be >= 1, got 0")
}

func TestValidate_IdIsRequired(t *testing.T) {
	assert.EqualError(t, validateFans(&Configuration{Fans: []FanConfig{{}}}), "fan number 1 in the list has no id")
	assert.EqualError(t, validateSensors(&Configuration{Sensors: []SensorConfig{{}}}), "sensor number 1 in the list has no id")
	assert.EqualError(t, validateCurves(&Configuration{Curves: []CurveConfig{{}}}), "curve number 1 in the list has no id")
}

func TestLoadConfig_FunctionSensor(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, "sensors:\n  - id: disks\n    function:\n      type: maximum\n      sensors: [sda, sdb]\n")

	require.NoError(t, err)
	assert.Equal(t, []SensorConfig{{ID: "disks", Function: &FunctionSensorConfig{Type: FunctionMaximum, Sensors: []string{"sda", "sdb"}}}}, cfg.Sensors)
}
