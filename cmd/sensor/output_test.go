package sensor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSensorCmd_PrintsTheBareValueWithANewline(t *testing.T) {
	// GIVEN a file sensor
	dir := t.TempDir()
	sensorPath := filepath.Join(dir, "sensor")
	require.NoError(t, os.WriteFile(sensorPath, []byte("46000"), 0o600))
	configPath := filepath.Join(dir, "fan2go.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(fmt.Sprintf(`
dbPath: %s
fans:
  - id: fan
    file:
      path: %s
    curve: curve
sensors:
  - id: sensor
    file:
      path: %s
curves:
  - id: curve
    linear:
      sensor: sensor
      min: 40
      max: 80
`, filepath.Join(dir, "fan2go.db"), filepath.Join(dir, "pwm"), sensorPath)), 0o600))
	viper.Reset()
	t.Cleanup(viper.Reset)
	previousConfig := configuration.CurrentConfig
	t.Cleanup(func() { configuration.CurrentConfig = previousConfig })
	require.NoError(t, configuration.InitConfig(configPath))
	previousSensorId := sensorId
	sensorId = "sensor"
	t.Cleanup(func() { sensorId = previousSensorId })

	var out bytes.Buffer
	Command.SetOut(&out)
	t.Cleanup(func() { Command.SetOut(nil) })

	// WHEN
	err := Command.RunE(Command, nil)

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, "46000\n", out.String())
}
