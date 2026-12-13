package sensors

import (
	"os/exec"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
)

// The commands of these tests set RunAsRoot, so that they run as the user running the tests, also as root, where the
// user fan2go may not exist.

func TestCmdSensor_GetValue(t *testing.T) {
	// GIVEN
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found")
	}
	sensor := &CmdSensor{
		Config: configuration.SensorConfig{
			ID: "cmd",
			Cmd: &configuration.CmdSensorConfig{
				Exec:      echo,
				RunAsRoot: true,
				Args:      []string{"42000"},
			},
		},
	}

	// WHEN
	value, err := sensor.GetValue()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 42000.0, value)
}

func TestCmdSensor_GetValue_Timeout(t *testing.T) {
	// GIVEN
	sensor := &CmdSensor{
		Config: configuration.SensorConfig{
			ID: "cmd",
			Cmd: &configuration.CmdSensorConfig{
				Exec:      "/usr/bin/sleep",
				RunAsRoot: true,
				Args:      []string{"5"},
				Timeout:   configuration.UnitDuration(50 * time.Millisecond),
			},
		},
	}

	// WHEN
	start := time.Now()
	_, err := sensor.GetValue()

	// THEN: the configured timeout is used instead of the 2 s default
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 1*time.Second)
}

// strconv.ParseFloat accepts "NaN" and "Inf", which are failed readings, not temperatures.
func TestCmdSensor_GetValue_NonFiniteOutputIsAnError(t *testing.T) {
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found")
	}
	for _, output := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity"} {
		// GIVEN
		sensor := &CmdSensor{
			Config: configuration.SensorConfig{
				ID: "cmd",
				Cmd: &configuration.CmdSensorConfig{
					Exec:      echo,
					RunAsRoot: true,
					Args:      []string{output},
				},
			},
		}

		// WHEN
		value, err := sensor.GetValue()

		// THEN
		assert.ErrorIs(t, err, util.ErrNotFinite, output)
		assert.Equal(t, 0.0, value, output)
	}
}
