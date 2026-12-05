package configuration

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadConfigFileWithEnv writes the given YAML to a config file and loads it like the daemon does (InitConfig,
// ReadInConfig, LoadConfig), so environment variables set by the test apply.
func loadConfigFileWithEnv(t *testing.T, yaml string) (Configuration, string, error) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "fan2go.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	require.NoError(t, InitConfig(path))
	require.NoError(t, ReadInConfig())
	cfg, err := LoadConfig()
	return cfg, path, err
}

func TestEnv_PrefixedVariableOverridesConfigFile(t *testing.T) {
	// GIVEN
	t.Setenv("FAN2GO_DBPATH", "/tmp/from-env.db")
	t.Setenv("FAN2GO_TEMPSENSORPOLLINGRATE", "300ms")

	// WHEN
	cfg, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

	// THEN
	require.NoError(t, err)
	assert.Equal(t, "/tmp/from-env.db", cfg.DbPath)
	assert.Equal(t, "/tmp/from-env.db", UnvalidatedDbPath())
	assert.Equal(t, 300*time.Millisecond, cfg.TempSensorPollingRate)
}

func TestEnv_UnprefixedVariableIsIgnored(t *testing.T) {
	// GIVEN variables named like config keys, without the prefix
	t.Setenv("DBPATH", "/tmp/from-env.db")
	t.Setenv("TEMPSENSORPOLLINGRATE", "300ms")
	t.Setenv("API_PORT", "1234")
	t.Setenv("FANRESPONSEDELAY", "7")

	// WHEN
	cfg, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

	// THEN
	require.NoError(t, err)
	assert.Equal(t, "/tmp/from-file.db", cfg.DbPath)
	assert.Equal(t, "/tmp/from-file.db", UnvalidatedDbPath())
	assert.Equal(t, 200*time.Millisecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 9001, cfg.Api.Port)
	assert.Equal(t, 2*time.Second, cfg.FanResponseDelay.Duration())
}

func TestEnv_NestedKeys(t *testing.T) {
	// GIVEN nested keys, also ones that have no default and aren't in the config file
	t.Setenv("FAN2GO_API_ENABLED", "true")
	t.Setenv("FAN2GO_API_PORT", "1234")
	t.Setenv("FAN2GO_FANCONTROLLER_ADJUSTMENTTICKRATE", "300ms")
	t.Setenv("FAN2GO_ANALYSIS_COARSESTEP", "8")
	t.Setenv("FAN2GO_SENSORSTALETIMEOUT", "20s")

	// WHEN
	cfg, _, err := loadConfigFileWithEnv(t, "api:\n  host: 127.0.0.2\n")

	// THEN
	require.NoError(t, err)
	assert.True(t, cfg.Api.Enabled)
	assert.Equal(t, 1234, cfg.Api.Port)
	assert.Equal(t, "127.0.0.2", cfg.Api.Host)
	assert.Equal(t, 300*time.Millisecond, cfg.FanController.AdjustmentTickRate)
	assert.Equal(t, 8, cfg.Analysis.CoarseStep)
	assert.Equal(t, 3, cfg.Analysis.SampleCount)
	require.NotNil(t, cfg.SensorStaleTimeout)
	assert.Equal(t, 20*time.Second, *cfg.SensorStaleTimeout)
}

func TestEnv_UnsetKeyWithoutDefaultStaysUnset(t *testing.T) {
	// WHEN no environment variable is set
	cfg, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

	// THEN keys without a default keep their unset value
	require.NoError(t, err)
	assert.Nil(t, cfg.SensorStaleTimeout)
	assert.False(t, cfg.Api.Enabled)
	assert.True(t, cfg.RunFanInitializationInParallel)
}

func TestEnv_ListsCantBeSet(t *testing.T) {
	// GIVEN variables named like the lists of the config file
	t.Setenv("FAN2GO_FANS", "something")
	t.Setenv("FAN2GO_SENSORS", "something")
	t.Setenv("FAN2GO_CURVES", "something")

	// WHEN
	cfg, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

	// THEN they are ignored
	require.NoError(t, err)
	assert.Empty(t, cfg.Fans)
	assert.Empty(t, cfg.Sensors)
	assert.Empty(t, cfg.Curves)
}

func TestEnv_ValueIsValidated(t *testing.T) {
	// GIVEN an invalid value in an environment variable
	t.Setenv("FAN2GO_TEMPSENSORPOLLINGRATE", "-1s")

	// WHEN
	cfg, path, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")
	require.NoError(t, err)
	err = ValidateConfig(&cfg, path)

	// THEN validation rejects it like a value from the config file
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tempSensorPollingRate")
}
