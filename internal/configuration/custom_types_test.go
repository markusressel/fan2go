package configuration

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultTrueBool_MarshalJSON(t *testing.T) {
	overrideFalse := DefaultTrueBool{}
	overrideFalse.SetOverride(false)
	overrideTrue := DefaultTrueBool{Optional: Optional[bool]{Value: false, Present: true}}
	overrideTrue.SetOverride(true)

	tests := []struct {
		name     string
		input    DefaultTrueBool
		expected string
	}{
		{name: "unset is true (default)", input: DefaultTrueBool{}, expected: "true"},
		{name: "explicitly false", input: DefaultTrueBool{Optional: Optional[bool]{Value: false, Present: true}}, expected: "false"},
		{name: "explicitly true", input: DefaultTrueBool{Optional: Optional[bool]{Value: true, Present: true}}, expected: "true"},
		{name: "runtime override to false", input: overrideFalse, expected: "false"},
		{name: "runtime override to true over explicit false", input: overrideTrue, expected: "true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.input)
			require.NoError(t, err)
			assert.JSONEq(t, tt.expected, string(data))

			data, err = json.Marshal(&tt.input)
			require.NoError(t, err)
			assert.JSONEq(t, tt.expected, string(data))

			data, err = json.Marshal(PwmValueChangedByThirdPartyConfig{Enabled: tt.input})
			require.NoError(t, err)
			assert.JSONEq(t, `{"enabled":`+tt.expected+`}`, string(data))
			assert.NotContains(t, string(data), "Present")
		})
	}
}

func TestDurationMillisecondsHookFunc_RejectsPlainNumbers(t *testing.T) {
	type TestConfig struct {
		TempSensorPollingRate time.Duration `mapstructure:"tempSensorPollingRate"`
		RpmPollingRate        time.Duration `mapstructure:"rpmPollingRate"`
	}

	decode := func(input map[string]interface{}) (TestConfig, error) {
		var cfg TestConfig
		decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				durationMillisecondsHookFunc(),
				mapstructure.StringToTimeDurationHookFunc(),
			),
			Result: &cfg,
		})
		require.NoError(t, err)
		return cfg, decoder.Decode(input)
	}

	_, err := decode(map[string]interface{}{"tempSensorPollingRate": 5000})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plain number 5000 has no unit: write 5s (before fan2go 1.0.0, a plain number meant milliseconds)")

	_, err = decode(map[string]interface{}{"rpmPollingRate": "1500"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write 1.5s")

	cfg, err := decode(map[string]interface{}{"tempSensorPollingRate": 0, "rpmPollingRate": "1500ms"})
	require.NoError(t, err)
	assert.Equal(t, time.Duration(0), cfg.TempSensorPollingRate)
	assert.Equal(t, 1500*time.Millisecond, cfg.RpmPollingRate)
}

func TestDurationMillisecondsHookFunc_LeavesStringDurationsUntouched(t *testing.T) {
	type TestConfig struct {
		TempSensorPollingRate time.Duration `mapstructure:"tempSensorPollingRate"`
		RpmPollingRate        time.Duration `mapstructure:"rpmPollingRate"`
	}

	var cfg TestConfig
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			durationMillisecondsHookFunc(),
			mapstructure.StringToTimeDurationHookFunc(),
		),
		Result: &cfg,
	})
	assert.NoError(t, err)

	err = decoder.Decode(map[string]interface{}{
		"tempSensorPollingRate": "250ms",
		"rpmPollingRate":        "2s",
	})
	assert.NoError(t, err)
	assert.Equal(t, 250*time.Millisecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 2*time.Second, cfg.RpmPollingRate)
}

func TestDefaultTrueBool_Get(t *testing.T) {
	tests := []struct {
		name     string
		input    DefaultTrueBool
		expected bool
	}{
		{
			name: "Present and True returns True",
			input: DefaultTrueBool{
				Optional: Optional[bool]{Value: true, Present: true},
			},
			expected: true,
		},
		{
			name: "Present and False returns False",
			input: DefaultTrueBool{
				Optional: Optional[bool]{Value: false, Present: true},
			},
			expected: false,
		},
		{
			name: "Not Present returns True (Default)",
			input: DefaultTrueBool{
				Optional: Optional[bool]{Value: false, Present: false},
			},
			expected: true,
		},
		{
			name: "Runtime Override wins over Missing",
			input: func() DefaultTrueBool {
				b := DefaultTrueBool{}
				b.SetOverride(false)
				return b
			}(),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.input.Get(); got != tt.expected {
				t.Errorf("DefaultTrueBool.Get() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestDefaultTrueBoolHookFunc(t *testing.T) {
	type TestConfig struct {
		Enabled DefaultTrueBool `mapstructure:"enabled"`
	}

	tests := []struct {
		name          string
		inputMap      map[string]interface{}
		expectedValue bool
		expectedPres  bool
		expectedGet   bool
	}{
		{
			name:          "Explicit false in config",
			inputMap:      map[string]interface{}{"enabled": false},
			expectedValue: false,
			expectedPres:  true,
			expectedGet:   false,
		},
		{
			name:          "Explicit true in config",
			inputMap:      map[string]interface{}{"enabled": true},
			expectedValue: true,
			expectedPres:  true,
			expectedGet:   true,
		},
		{
			name:          "String 'false' in config",
			inputMap:      map[string]interface{}{"enabled": "false"},
			expectedValue: false,
			expectedPres:  true,
			expectedGet:   false,
		},
		{
			name:          "Missing from config (Zero Value)",
			inputMap:      map[string]interface{}{},
			expectedValue: false,
			expectedPres:  false,
			expectedGet:   true, // Inherited behavior
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg TestConfig

			decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
				DecodeHook: DefaultTrueBoolHookFunc(),
				Result:     &cfg,
			})
			if err != nil {
				t.Fatalf("failed to create decoder: %v", err)
			}

			err = decoder.Decode(tt.inputMap)
			if err != nil {
				t.Fatalf("decoding failed: %v", err)
			}

			if cfg.Enabled.Present != tt.expectedPres {
				t.Errorf("Present = %v, want %v", cfg.Enabled.Present, tt.expectedPres)
			}
			if cfg.Enabled.Value != tt.expectedValue {
				t.Errorf("Value = %v, want %v", cfg.Enabled.Value, tt.expectedValue)
			}
			if cfg.Enabled.Get() != tt.expectedGet {
				t.Errorf("Get() = %v, want %v", cfg.Enabled.Get(), tt.expectedGet)
			}
		})
	}
}

func TestHookSkipsUnrelatedTypes(t *testing.T) {
	hook := DefaultTrueBoolHookFunc()

	f := reflect.TypeOf("string")
	tTarget := reflect.TypeOf(123)
	data := "some string"

	res, err := hook(f, tTarget, data)

	if err != nil {
		t.Errorf("Hook returned error on unrelated type: %v", err)
	}
	if res != data {
		t.Errorf("Hook modified unrelated data. Got %v, want %v", res, data)
	}
}

// helper: run pwmMapPointsHookFunc for a given input and target type
func runPwmMapPointsHook(t *testing.T, data interface{}, target interface{}) (interface{}, error) {
	t.Helper()
	hook := pwmMapPointsHookFunc()
	from := reflect.TypeOf(data)
	to := reflect.TypeOf(target)
	return hook(from, to, data)
}

func TestPwmMapPointsHookFunc_LinearConfig(t *testing.T) {
	data := map[interface{}]interface{}{
		0:   0,
		255: 255,
	}
	result, err := runPwmMapPointsHook(t, data, PwmMapLinearConfig{})
	assert.NoError(t, err)
	cfg, ok := result.(PwmMapLinearConfig)
	assert.True(t, ok)
	assert.Equal(t, PwmMapLinearConfig{0: 0, 255: 255}, cfg)
}

func TestPwmMapPointsHookFunc_ValuesConfig(t *testing.T) {
	data := map[interface{}]interface{}{
		0:   0,
		128: 64,
		255: 100,
	}
	result, err := runPwmMapPointsHook(t, data, PwmMapValuesConfig{})
	assert.NoError(t, err)
	cfg, ok := result.(PwmMapValuesConfig)
	assert.True(t, ok)
	assert.Equal(t, PwmMapValuesConfig{0: 0, 128: 64, 255: 100}, cfg)
}

func TestPwmMapPointsHookFunc_RemovedBareMap(t *testing.T) {
	for name, data := range map[string]interface{}{
		"interface keys": map[interface{}]interface{}{192: 255, 0: 0, 64: 128},
		// how viper sometimes delivers them
		"string keys": map[string]interface{}{"0": 0, "64": 128, "192": 255},
	} {
		t.Run(name, func(t *testing.T) {
			// WHEN
			_, err := runPwmMapPointsHook(t, data, PwmMapConfig{})

			// THEN: an error with the points under values, sorted
			assert.EqualError(t, err, "pwmMap without linear or values (e.g. pwmMap: {0: 0, 255: 255}) was removed in 1.0.0, "+
				"put the points under values (step interpolation, like before):\n"+
				"    pwmMap:\n      values:\n        0: 0\n        64: 128\n        192: 255")
		})
	}
}

func TestPwmMapPointsHookFunc_RemovedBareMap_InvalidKey(t *testing.T) {
	_, err := runPwmMapPointsHook(t, map[string]interface{}{"0": 0, "x1": 255}, PwmMapConfig{})

	assert.ErrorContains(t, err, "pwmMap without linear or values (e.g. pwmMap: {0: 0, 255: 255}) was removed in 1.0.0, "+
		"put the points under values (step interpolation, like before): invalid key \"x1\"")
}

func TestLoadConfig_RemovedBarePwmMap_IsAConfigError(t *testing.T) {
	// WHEN
	_, err := loadConfigFromYamlWithError(t, `
fans:
  - id: fan
    curve: curve
    file:
      path: /tmp/pwm
    pwmMap:
      0: 0
      255: 100
`)

	// THEN
	var configErr *ConfigError
	require.ErrorAs(t, err, &configErr)
	assert.ErrorContains(t, err, "pwmMap without linear or values")
	assert.ErrorContains(t, err, "    pwmMap:\n      values:\n        0: 0\n        255: 100")
}

func TestPwmMapPointsHookFunc_NonBareMap_PassThrough(t *testing.T) {
	// a map with a "linear" key should NOT be intercepted by the hook
	// (it will be decoded normally by mapstructure into PwmMapConfig.Linear)
	data := map[string]interface{}{
		"linear": map[interface{}]interface{}{0: 0, 255: 255},
	}
	result, err := runPwmMapPointsHook(t, data, PwmMapConfig{})
	assert.NoError(t, err)
	// should pass through unchanged
	assert.Equal(t, data, result)
}

func TestPwmMapUnmarshalText_Autodetect(t *testing.T) {
	var cfg PwmMapConfig
	err := cfg.UnmarshalText([]byte("autodetect"))
	assert.NoError(t, err)
	assert.NotNil(t, cfg.Autodetect)
	assert.Nil(t, cfg.Identity)
	assert.Nil(t, cfg.Linear)
	assert.Nil(t, cfg.Values)
}

func TestPwmMapUnmarshalText_Identity(t *testing.T) {
	var cfg PwmMapConfig
	err := cfg.UnmarshalText([]byte("identity"))
	assert.NoError(t, err)
	assert.Nil(t, cfg.Autodetect)
	assert.NotNil(t, cfg.Identity)
	assert.Nil(t, cfg.Linear)
	assert.Nil(t, cfg.Values)
}

func TestPwmMapUnmarshalText_Unknown(t *testing.T) {
	var cfg PwmMapConfig
	err := cfg.UnmarshalText([]byte("bogus"))
	assert.Error(t, err)
}

func TestPwmMapPointsHookFunc_SetPwmLinearConfig(t *testing.T) {
	data := map[interface{}]interface{}{
		0:   0,
		255: 200,
	}
	result, err := runPwmMapPointsHook(t, data, SetPwmToGetPwmMapLinearConfig{})
	assert.NoError(t, err)
	cfg, ok := result.(SetPwmToGetPwmMapLinearConfig)
	assert.True(t, ok)
	assert.Equal(t, SetPwmToGetPwmMapLinearConfig{0: 0, 255: 200}, cfg)
}

func TestPwmMapPointsHookFunc_SetPwmValuesConfig(t *testing.T) {
	data := map[interface{}]interface{}{
		0:   0,
		128: 100,
		255: 200,
	}
	result, err := runPwmMapPointsHook(t, data, SetPwmToGetPwmMapValuesConfig{})
	assert.NoError(t, err)
	cfg, ok := result.(SetPwmToGetPwmMapValuesConfig)
	assert.True(t, ok)
	assert.Equal(t, SetPwmToGetPwmMapValuesConfig{0: 0, 128: 100, 255: 200}, cfg)
}

func TestSetPwmToGetPwmMapUnmarshalText_Autodetect(t *testing.T) {
	var cfg SetPwmToGetPwmMapConfig
	err := cfg.UnmarshalText([]byte("autodetect"))
	assert.NoError(t, err)
	assert.NotNil(t, cfg.Autodetect)
	assert.Nil(t, cfg.Identity)
	assert.Nil(t, cfg.Linear)
	assert.Nil(t, cfg.Values)
}

func TestSetPwmToGetPwmMapUnmarshalText_Identity(t *testing.T) {
	var cfg SetPwmToGetPwmMapConfig
	err := cfg.UnmarshalText([]byte("identity"))
	assert.NoError(t, err)
	assert.Nil(t, cfg.Autodetect)
	assert.NotNil(t, cfg.Identity)
	assert.Nil(t, cfg.Linear)
	assert.Nil(t, cfg.Values)
}

func TestSetPwmToGetPwmMapUnmarshalText_Unknown(t *testing.T) {
	var cfg SetPwmToGetPwmMapConfig
	err := cfg.UnmarshalText([]byte("bogus"))
	assert.Error(t, err)
}

func TestOnExitConfigUnmarshalText_Restore(t *testing.T) {
	var cfg OnExitConfig
	err := cfg.UnmarshalText([]byte("restore"))
	assert.NoError(t, err)
	assert.NotNil(t, cfg.Restore)
	assert.Nil(t, cfg.None)
	assert.Nil(t, cfg.ControlMode)
	assert.Nil(t, cfg.Speed)
}

func TestOnExitConfigUnmarshalText_RestoreCaseInsensitive(t *testing.T) {
	var cfg OnExitConfig
	err := cfg.UnmarshalText([]byte("RESTORE"))
	assert.NoError(t, err)
	assert.NotNil(t, cfg.Restore)
}

func TestOnExitConfigUnmarshalText_None(t *testing.T) {
	var cfg OnExitConfig
	err := cfg.UnmarshalText([]byte("none"))
	assert.NoError(t, err)
	assert.Nil(t, cfg.Restore)
	assert.NotNil(t, cfg.None)
	assert.Nil(t, cfg.ControlMode)
	assert.Nil(t, cfg.Speed)
}

func TestOnExitConfigUnmarshalText_Unknown(t *testing.T) {
	var cfg OnExitConfig
	err := cfg.UnmarshalText([]byte("bogus"))
	assert.Error(t, err)
}

func TestPwmMapPointsHookFunc_ControlModeValue_Int(t *testing.T) {
	result, err := runPwmMapPointsHook(t, 1, ControlModeValue(""))
	assert.NoError(t, err)
	assert.Equal(t, ControlModeValue("1"), result)
}

func TestPwmMapPointsHookFunc_ControlModeValue_String(t *testing.T) {
	result, err := runPwmMapPointsHook(t, "pwm", ControlModeValue(""))
	assert.NoError(t, err)
	assert.Equal(t, ControlModeValue("pwm"), result)
}

func TestPwmMapPointsHookFunc_ControlModeValue_Zero(t *testing.T) {
	result, err := runPwmMapPointsHook(t, 0, ControlModeValue(""))
	assert.NoError(t, err)
	assert.Equal(t, ControlModeValue("0"), result)
}

func TestRejectPlainNumber_NoHintThatRoundsToZero(t *testing.T) {
	_, err := rejectPlainNumber(0.0000000001, time.Second, "seconds")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "use a unit, e.g. 10s or 500ms")
	assert.NotContains(t, err.Error(), "write 0s")
}

func TestRemovedMillisecondsDurationHookFunc(t *testing.T) {
	hook := removedMillisecondsDurationHookFunc()
	target := reflect.TypeOf(RemovedMillisecondsDuration(0))
	for _, tc := range []struct {
		input    interface{}
		expected time.Duration
	}{
		{300, 300 * time.Millisecond},
		{"300", 300 * time.Millisecond},
		{"300ms", 300 * time.Millisecond},
		{2 * time.Second, 2 * time.Second},
		{RemovedMillisecondsDuration(200 * time.Millisecond), 200 * time.Millisecond},
	} {
		result, err := hook(reflect.TypeOf(tc.input), target, tc.input)
		require.NoError(t, err)
		assert.Equal(t, RemovedMillisecondsDuration(tc.expected), result, "%v (%T)", tc.input, tc.input)
	}
}
