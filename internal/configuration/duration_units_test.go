package configuration

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadConfigFromYamlWithError loads the given YAML through the real LoadConfig and returns its error.
func loadConfigFromYamlWithError(t *testing.T, yaml string) (Configuration, error) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	setDefaultValues()
	viper.SetConfigType("yaml")
	require.NoError(t, viper.ReadConfig(bytes.NewBufferString(yaml)))
	return LoadConfig()
}

// unitDurationKeys are the duration keys added after 0.16. They require a unit.
var unitDurationKeys = []struct {
	key string
	// yaml returns a config that sets the key to value
	yaml func(value string) string
	// get returns the decoded value of the key
	get func(cfg Configuration) time.Duration
}{
	{
		key:  "sensorStaleTimeout",
		yaml: func(value string) string { return "sensorStaleTimeout: " + value + "\n" },
		get:  func(cfg Configuration) time.Duration { return cfg.SensorStaleTimeout.Duration() },
	},
	{
		key:  "fanController.sensorWaitTimeout",
		yaml: func(value string) string { return "fanController:\n  sensorWaitTimeout: " + value + "\n" },
		get:  func(cfg Configuration) time.Duration { return cfg.FanController.SensorWaitTimeout.Duration() },
	},
	{
		key: "sensors[].cmd.timeout",
		yaml: func(value string) string {
			return "sensors:\n  - id: sensor\n    cmd:\n      exec: /usr/bin/true\n      timeout: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration { return cfg.Sensors[0].Cmd.Timeout.Duration() },
	},
	{
		key: "fans[].cmd.setPwm.timeout",
		yaml: func(value string) string {
			return "fans:\n  - id: fan\n    curve: curve\n    cmd:\n      setPwm:\n        exec: /usr/bin/true\n        timeout: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration { return cfg.Fans[0].Cmd.SetPwm.Timeout.Duration() },
	},
	{
		key: "fans[].cmd.getPwm.timeout",
		yaml: func(value string) string {
			return "fans:\n  - id: fan\n    curve: curve\n    cmd:\n      getPwm:\n        exec: /usr/bin/true\n        timeout: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration { return cfg.Fans[0].Cmd.GetPwm.Timeout.Duration() },
	},
	{
		key: "fans[].cmd.getRpm.timeout",
		yaml: func(value string) string {
			return "fans:\n  - id: fan\n    curve: curve\n    cmd:\n      getRpm:\n        exec: /usr/bin/true\n        timeout: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration { return cfg.Fans[0].Cmd.GetRpm.Timeout.Duration() },
	},
	{
		key: "fans[].kickStart.duration",
		yaml: func(value string) string {
			return "fans:\n  - id: fan\n    curve: curve\n    file:\n      path: /tmp/pwm\n    kickStart:\n      duration: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration { return cfg.Fans[0].KickStart.Duration.Duration() },
	},
	{
		key: "fans[].controlAlgorithm.direct.timeConstant",
		yaml: func(value string) string {
			return "fans:\n  - id: fan\n    curve: curve\n    file:\n      path: /tmp/pwm\n    controlAlgorithm:\n      direct:\n        timeConstant: " + value + "\n"
		},
		get: func(cfg Configuration) time.Duration {
			return cfg.Fans[0].ControlAlgorithm.Direct.TimeConstant.Duration()
		},
	},
}

func TestLoadConfig_SensorWaitTimeoutDefault(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, "dbPath: /tmp/fan2go.db\n")

	require.NoError(t, err)
	assert.Equal(t, 60*time.Second, cfg.FanController.SensorWaitTimeout.Duration())
}

func TestLoadConfig_NewDurationKeys_RejectPlainNumbers(t *testing.T) {
	for _, k := range unitDurationKeys {
		for _, value := range []string{"10", "2.5", `"10"`, "-1"} {
			t.Run(k.key+"="+value, func(t *testing.T) {
				_, err := loadConfigFromYamlWithError(t, k.yaml(value))

				require.Error(t, err)
				assert.Contains(t, err.Error(), "has no unit, use a unit, e.g. 10s or 500ms")
			})
		}
	}
}

func TestLoadConfig_NewDurationKeys_AcceptUnits(t *testing.T) {
	for _, k := range unitDurationKeys {
		for value, expected := range map[string]time.Duration{
			"10s":    10 * time.Second,
			"500ms":  500 * time.Millisecond,
			"1m30s":  90 * time.Second,
			`"1.5s"`: 1500 * time.Millisecond,
			"0":      0,
			"0s":     0,
			`" 2s "`: 2 * time.Second,
			"-250ms": -250 * time.Millisecond,
			"0.0":    0,
			`"0"`:    0,
			"2h":     2 * time.Hour,
			"100us":  100 * time.Microsecond,
		} {
			t.Run(k.key+"="+value, func(t *testing.T) {
				cfg, err := loadConfigFromYamlWithError(t, k.yaml(value))

				require.NoError(t, err)
				assert.Equal(t, expected, k.get(cfg))
			})
		}
	}
}

func TestLoadConfig_NewDurationKeys_RejectOtherTypes(t *testing.T) {
	for _, k := range unitDurationKeys {
		for _, value := range []string{"true", "false", "[1s]", "{a: 1s}"} {
			t.Run(k.key+"="+value, func(t *testing.T) {
				_, err := loadConfigFromYamlWithError(t, k.yaml(value))

				require.Error(t, err)
				assert.Contains(t, err.Error(), "is not a duration, use a unit, e.g. 10s or 500ms")
			})
		}
	}
}

func TestLoadConfig_NewDurationKeys_InvalidString(t *testing.T) {
	for _, k := range unitDurationKeys {
		t.Run(k.key, func(t *testing.T) {
			_, err := loadConfigFromYamlWithError(t, k.yaml("soon"))

			require.Error(t, err)
			assert.Contains(t, err.Error(), `cannot parse "soon" as a duration, use a unit, e.g. 10s or 500ms`)
		})
	}
}

func TestLoadConfig_OldDurationKeys_RejectPlainNumbers(t *testing.T) {
	tests := []struct {
		yaml     string
		key      string
		expected string
	}{
		{"fanResponseDelay: 3\n", "fanResponseDelay", "write 3s (before fan2go 1.0.0, a plain number meant seconds)"},
		{"tempSensorPollingRate: 250\n", "tempSensorPollingRate", "write 250ms (before fan2go 1.0.0, a plain number meant milliseconds)"},
		{"rpmPollingRate: 1500\n", "rpmPollingRate", "write 1.5s"},
		{"fanController:\n  adjustmentTickRate: 300\n", "adjustmentTickRate", "write 300ms"},
		{"fanController:\n  pwmSetDelay: 7\n", "pwmSetDelay", "write 7ms"},
		{"analysis:\n  sampleDelay: 150\n", "sampleDelay", "write 150ms"},
		{"analysis:\n  settleTimeout: 20000\n", "settleTimeout", "write 20s"},
		{"tempSensorPollingRate: 0.5\n", "tempSensorPollingRate", "write 500µs"},
		{"fans:\n  - id: fan\n    curve: curve\n    file:\n      path: /tmp/pwm\n    pwmSetDelay: 12\n", "pwmSetDelay", "write 12ms"},
		{"fans:\n  - id: fan\n    curve: curve\n    file:\n      path: /tmp/pwm\n    sanityCheck:\n      fanModeChangedByThirdParty:\n        throttleDuration: 5000\n", "throttleDuration", "write 5s"},
	}
	for _, tc := range tests {
		t.Run(tc.yaml, func(t *testing.T) {
			_, err := loadConfigFromYamlWithError(t, tc.yaml)

			require.Error(t, err)
			// the error names the field (e.g. 'Analysis.SettleTimeout'), see mapstructure
			assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tc.key))
			assert.Contains(t, err.Error(), tc.expected)
		})
	}
}

func TestLoadConfig_OldDurationKeys_ZeroAndUnitsAreAccepted(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, `
fanResponseDelay: 500ms
tempSensorPollingRate: 250ms
rpmPollingRate: "1.5s"
fanController:
  pwmSetDelay: 0
`)

	require.NoError(t, err)
	assert.Equal(t, 500*time.Millisecond, cfg.FanResponseDelay.Duration())
	assert.Equal(t, 250*time.Millisecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 1500*time.Millisecond, cfg.RpmPollingRate)
	assert.Equal(t, time.Duration(0), cfg.FanController.PwmSetDelay)
}

func TestLoadConfig_OldDurationKeys_AcceptUnits(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, `
fanResponseDelay: 500ms
tempSensorPollingRate: 1s
rpmPollingRate: 2s
fanController:
  adjustmentTickRate: 100ms
  pwmSetDelay: 10ms
analysis:
  sampleDelay: 1s
  settleTimeout: 1m
`)

	require.NoError(t, err)
	assert.Equal(t, 500*time.Millisecond, cfg.FanResponseDelay.Duration())
	assert.Equal(t, time.Second, cfg.TempSensorPollingRate)
	assert.Equal(t, 2*time.Second, cfg.RpmPollingRate)
	assert.Equal(t, 100*time.Millisecond, cfg.FanController.AdjustmentTickRate)
	assert.Equal(t, 10*time.Millisecond, cfg.FanController.PwmSetDelay)
	assert.Equal(t, time.Second, cfg.Analysis.SampleDelay)
	assert.Equal(t, time.Minute, cfg.Analysis.SettleTimeout)
}

func TestValidateConfig_SensorStaleTimeoutAgainstPollingRate(t *testing.T) {
	tests := []struct {
		name        string
		globals     string
		wantErr     string
		wantWarning string
	}{
		{name: "unset: derived from the polling rate", globals: "tempSensorPollingRate: 5s"},
		{name: "much longer than the polling rate", globals: "sensorStaleTimeout: 10s"},
		{name: "2 x the polling rate", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 2s"},
		{name: "below 2 x the polling rate", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 1999ms",
			wantWarning: "sensorStaleTimeout (1.999s) is shorter than 2 x tempSensorPollingRate (1s)"},
		{name: "equal to the polling rate", globals: "tempSensorPollingRate: 1s\nsensorStaleTimeout: 1s",
			wantErr: "sensorStaleTimeout (1s) must be longer than tempSensorPollingRate (1s)"},
		{name: "below the default polling rate", globals: "sensorStaleTimeout: 10ms",
			wantErr: "sensorStaleTimeout (10ms) must be longer than tempSensorPollingRate (200ms)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			warnings := captureWarnings(t)
			cfg, err := loadConfigFromYamlWithError(t, validationGapsYaml(tt.globals, "", ""))
			require.NoError(t, err)

			err = validateConfig(&cfg, "")

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.False(t, strings.Contains(warnings.String(), "sensorStaleTimeout"),
					"unexpected warning: %s", warnings.String())
			}
		})
	}
}

var durationTypes = map[reflect.Type]string{
	reflect.TypeOf(time.Duration(0)):     "milliseconds",
	reflect.TypeOf(SecondsOrDuration(0)): "seconds",
	reflect.TypeOf(UnitDuration(0)):      "not allowed, a unit is required",
}

// collectDurationKeys returns the config key of every duration field reachable from t, with the meaning of a
// plain number for its type.
func collectDurationKeys(t reflect.Type, prefix string, seen map[reflect.Type]bool, result map[string]string) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		if t.Kind() == reflect.Slice {
			prefix += "[]"
		}
		t = t.Elem()
	}
	if meaning, ok := durationTypes[t]; ok {
		result[prefix] = meaning
		return
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	defer delete(seen, t)
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() || strings.HasPrefix(field.Name, "Removed") {
			// a removed key is only decoded to reject it
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		collectDurationKeys(field.Type, key, seen, result)
	}
}

// TestDurationKeys_RejectPlainNumbers makes sure that every duration key of the config (outside of the lists)
// rejects a plain number other than 0: since 1.0.0, every duration needs a unit.
func TestDurationKeys_RejectPlainNumbers(t *testing.T) {
	keys := map[string]string{}
	collectDurationKeys(reflect.TypeOf(Configuration{}), "", map[reflect.Type]bool{}, keys)
	require.NotEmpty(t, keys)

	for key := range keys {
		if strings.Contains(key, "[]") {
			// keys of fans, sensors and curves, see TestLoadConfig_OldDurationKeys_RejectPlainNumbers
			continue
		}
		t.Run(key, func(t *testing.T) {
			// e.g. "fanController.pwmSetDelay" => "fanController:\n  pwmSetDelay: 7\n"
			var yaml strings.Builder
			parts := strings.Split(key, ".")
			for i, part := range parts {
				yaml.WriteString(strings.Repeat("  ", i) + part + ":")
				if i == len(parts)-1 {
					yaml.WriteString(" 7")
				}
				yaml.WriteString("\n")
			}

			_, err := loadConfigFromYamlWithError(t, yaml.String())

			require.Error(t, err, yaml.String())
			assert.Contains(t, err.Error(), "plain number 7 has no unit")
		})
	}
}
