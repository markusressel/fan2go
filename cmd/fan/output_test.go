package fan

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/cmd/global"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useFileFan configures a file fan with the given PWM file and RPM file (empty: no RPM sensor) and selects it
// like `--id file_fan`.
func useFileFan(t *testing.T, pwmPath, rpmPath string) {
	t.Helper()
	sensorPath := filepath.Join(t.TempDir(), "sensor")
	require.NoError(t, os.WriteFile(sensorPath, []byte("40000"), 0o600))
	useConfigFile(t, fmt.Sprintf(`
dbPath: %s
fans:
  - id: file_fan
    file:
      path: %s
      rpmPath: %q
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
`, filepath.Join(t.TempDir(), "fan2go.db"), pwmPath, rpmPath, sensorPath))
	previousFanId := fanId
	fanId = "file_fan"
	t.Cleanup(func() { fanId = previousFanId })
}

// runCommand runs the given subcommand and returns what it printed to stdout
func runCommand(t *testing.T, cmd *cobra.Command) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	t.Cleanup(func() { cmd.SetOut(nil) })
	err := cmd.RunE(cmd, nil)
	return out.String(), err
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "value")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestSpeedCmd_PrintsTheValueWithItsUnit(t *testing.T) {
	useFileFan(t, writeFile(t, "128"), "")

	out, err := runCommand(t, speedCmd)

	assert.NoError(t, err)
	assert.Equal(t, "128 (50 %)\n", out)
}

func TestSpeedCmd_NotSupported(t *testing.T) {
	// GIVEN a file fan whose PWM file can't be read
	useFileFan(t, filepath.Join(t.TempDir(), "missing"), "")

	out, err := runCommand(t, speedCmd)

	// THEN nothing goes to stdout, the error (printed to stderr by Execute) sets exit code 69
	assert.Empty(t, out)
	assert.ErrorIs(t, err, global.ErrNotSupported)
	assert.EqualError(t, err, "fan file_fan can't read its PWM value: not supported")
}

func TestRpmCmd_PrintsTheValueWithItsUnit(t *testing.T) {
	useFileFan(t, writeFile(t, "128"), writeFile(t, "1200"))

	out, err := runCommand(t, rpmCmd)

	assert.NoError(t, err)
	assert.Equal(t, "1200 RPM\n", out)
}

func TestRpmCmd_NoRpmSensor_NotSupported(t *testing.T) {
	useFileFan(t, writeFile(t, "128"), "")

	out, err := runCommand(t, rpmCmd)

	assert.Empty(t, out)
	assert.ErrorIs(t, err, global.ErrNotSupported)
	assert.EqualError(t, err, "fan file_fan has no RPM sensor: not supported")
}

func TestRpmCmd_ReadError_IsNotNotSupported(t *testing.T) {
	// GIVEN a fan with an RPM sensor whose file can't be read
	useFileFan(t, writeFile(t, "128"), filepath.Join(t.TempDir(), "missing"))

	out, err := runCommand(t, rpmCmd)

	assert.Empty(t, out)
	assert.Error(t, err)
	assert.NotErrorIs(t, err, global.ErrNotSupported)
}
