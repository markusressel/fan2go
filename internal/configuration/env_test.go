package configuration

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	assert.Equal(t, 200*time.Millisecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 9001, cfg.Api.Port)
	assert.Equal(t, 10, cfg.Api.MaxStreamClients, "the default")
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
	assert.Equal(t, 20*time.Second, cfg.SensorStaleTimeout.Duration())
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

func TestEnv_DurationsMeanTheSameAsInTheConfigFile(t *testing.T) {
	tests := []struct {
		name     string
		envVar   string
		yamlKey  string
		value    string
		expected func(cfg Configuration) time.Duration
	}{
		{
			name: "plain number is milliseconds for tempSensorPollingRate", envVar: "FAN2GO_TEMPSENSORPOLLINGRATE",
			yamlKey: "tempSensorPollingRate", value: "500",
			expected: func(cfg Configuration) time.Duration { return cfg.TempSensorPollingRate },
		},
		{
			name: "plain number is milliseconds for a nested key", envVar: "FAN2GO_FANCONTROLLER_ADJUSTMENTTICKRATE",
			yamlKey: "fanController:\n  adjustmentTickRate", value: "250",
			expected: func(cfg Configuration) time.Duration { return cfg.FanController.AdjustmentTickRate },
		},
		{
			name: "duration with unit", envVar: "FAN2GO_RPMPOLLINGRATE",
			yamlKey: "rpmPollingRate", value: "2s",
			expected: func(cfg Configuration) time.Duration { return cfg.RpmPollingRate },
		},
		{
			name: "plain number is seconds for fanResponseDelay", envVar: "FAN2GO_FANRESPONSEDELAY",
			yamlKey: "fanResponseDelay", value: "3",
			expected: func(cfg Configuration) time.Duration { return cfg.FanResponseDelay.Duration() },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fromFile, _, err := loadConfigFileWithEnv(t, tt.yamlKey+": "+tt.value+"\n")
			require.NoError(t, err)

			t.Setenv(tt.envVar, tt.value)
			fromEnv, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")
			require.NoError(t, err)

			assert.Equal(t, tt.expected(fromFile), tt.expected(fromEnv))
		})
	}
	t.Run("500 is 500ms", func(t *testing.T) {
		t.Setenv("FAN2GO_TEMPSENSORPOLLINGRATE", "500")
		cfg, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")
		require.NoError(t, err)
		assert.Equal(t, 500*time.Millisecond, cfg.TempSensorPollingRate)
	})
}

func TestEnv_UnitDurationRejectsPlainNumberLikeTheConfigFile(t *testing.T) {
	_, _, err := loadConfigFileWithEnv(t, "sensorStaleTimeout: 10\n")
	require.Error(t, err)

	t.Setenv("FAN2GO_SENSORSTALETIMEOUT", "10")
	_, _, err = loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "use a unit")
}

func TestEnv_NonFinitePlainNumberIsRejected(t *testing.T) {
	t.Setenv("FAN2GO_TEMPSENSORPOLLINGRATE", "NaN")

	_, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

	require.Error(t, err)
}

// jsonKeyPaths returns the lower-cased paths of the json tags of the single-value fields of t, i.e. the documented
// config keys that an environment variable can set
func jsonKeyPaths(t reflect.Type, prefix string) []string {
	var keys []string
	for field := range t.Fields() {
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		key := prefix + strings.ToLower(name)
		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		switch {
		case isEnvLeafType(fieldType):
			keys = append(keys, key)
		case fieldType.Kind() == reflect.Slice || fieldType.Kind() == reflect.Map:
		case fieldType.Kind() == reflect.Struct:
			keys = append(keys, jsonKeyPaths(fieldType, key+".")...)
		default:
			keys = append(keys, key)
		}
	}
	return keys
}

func TestEnvKeys_MatchTheConfigKeys(t *testing.T) {
	expected := jsonKeyPaths(reflect.TypeFor[Configuration](), "")
	actual := envKeys(reflect.TypeFor[Configuration](), "")
	slices.Sort(expected)
	slices.Sort(actual)

	assert.Equal(t, expected, actual)
	assert.Contains(t, actual, "dbpath")
	assert.Contains(t, actual, "api.port")
	assert.NotContains(t, actual, "fans")
}

func TestEnvKeys_DecodeHookStructsAreLeaves(t *testing.T) {
	type nested struct {
		Flag    DefaultTrueBool   `json:"flag"`
		Ip      textUnmarshalling `json:"ip"`
		Section struct {
			Value int `json:"value"`
		} `json:"section"`
	}

	keys := envKeys(reflect.TypeFor[nested](), "")

	assert.Equal(t, []string{"flag", "ip", "section.value"}, keys)
}

// textUnmarshalling is a struct type that is decoded from a single text value
type textUnmarshalling struct {
	value string
}

func (u *textUnmarshalling) UnmarshalText(text []byte) error {
	u.value = string(text)
	return nil
}

func TestUnprefixedEnvironmentVariables(t *testing.T) {
	env := map[string]string{
		"DBPATH":                "/tmp/x.db",
		"TEMPSENSORPOLLINGRATE": "500",
		// 0.16 didn't read nested keys, so these aren't reported
		"API_PORT": "1234",
		"API":      "something",
		// prefixed and unrelated variables aren't reported
		"FAN2GO_DBPATH": "/tmp/y.db",
		"PATH":          "/usr/bin",
	}
	lookup := func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}

	names := unprefixedEnvironmentVariables(lookup)

	slices.Sort(names)
	assert.Equal(t, []string{"DBPATH", "TEMPSENSORPOLLINGRATE"}, names)
}

func TestUnprefixedEnvironmentVariables_NoneSet(t *testing.T) {
	names := unprefixedEnvironmentVariables(func(string) (string, bool) { return "", false })

	assert.Empty(t, names)
}

func TestEnv_DurationOutOfRangeIsRejected(t *testing.T) {
	for _, value := range []string{"1e300", "-1e300", "9.3e12", "10000000000000"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("FAN2GO_TEMPSENSORPOLLINGRATE", value)

			_, _, err := loadConfigFileWithEnv(t, "dbPath: /tmp/from-file.db\n")

			require.Error(t, err)
			assert.Contains(t, err.Error(), "out of range")
		})
	}
}

func TestLoadConfig_DurationOutOfRangeIsRejected(t *testing.T) {
	for _, yaml := range []string{
		"fanController:\n  pwmSetDelay: 9.3e12\n",
		"tempSensorPollingRate: 1e300\n",
		"tempSensorPollingRate: 10000000000000\n",
		"tempSensorPollingRate: -10000000000000\n",
		"rpmPollingRate: \"9.3e12\"\n",
	} {
		t.Run(yaml, func(t *testing.T) {
			_, _, err := loadConfigFileWithEnv(t, yaml)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "out of range")
		})
	}
}

func TestLoadConfig_LargestDurationInRangeIsAccepted(t *testing.T) {
	cfg, _, err := loadConfigFileWithEnv(t, "tempSensorPollingRate: 9000000000000\n")

	require.NoError(t, err)
	assert.Equal(t, 9000000000000*time.Millisecond, cfg.TempSensorPollingRate)
}

func TestSecondsToDuration_MaxSecondsIsRejected(t *testing.T) {
	_, err := secondsToDuration(maxSeconds)

	require.Error(t, err)
}
