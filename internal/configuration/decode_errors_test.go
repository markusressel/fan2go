package configuration

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigKeyOf(t *testing.T) {
	root := reflect.TypeOf(Configuration{})
	tests := map[string]string{
		"SensorStaleTimeout":                   "sensorStaleTimeout",
		"FanController.AdjustmentTickRate":     "fanController.adjustmentTickRate",
		"Fans[0].KickStart.Duration":           "fans[0].kickStart.duration",
		"Fans[2].ControlAlgorithm.Direct.Ramp": "fans[2].controlAlgorithm.direct.Ramp",
		"controllerAdjustmentTickRate":         "controllerAdjustmentTickRate",
		"Unknown.Field":                        "Unknown.Field",
		"":                                     "",
	}
	for path, expected := range tests {
		assert.Equal(t, expected, configKeyOf(path, root), path)
	}
}

func TestLoadConfig_DecodeErrorsNameConfigKeys(t *testing.T) {
	_, err := loadConfigFromYamlWithError(t, `
sensorStaleTimeout: 10
fans:
  - id: fan
    curve: curve
    file:
      path: /tmp/pwm
    kickStart:
      duration: 5
`)

	require.Error(t, err)
	assert.Equal(t,
		"sensorStaleTimeout: plain number 10 has no unit, use a unit, e.g. 10s or 500ms\n"+
			"fans[0].kickStart.duration: plain number 5 has no unit, use a unit, e.g. 10s or 500ms",
		err.Error())
}
