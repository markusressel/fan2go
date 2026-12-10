package configuration

import (
	"bytes"
	"os"
	"reflect"
	"regexp"
	"sort"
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

// TestLoadConfig_OldDurationKeys_KeepPlainNumberMeaning checks that the duration keys that exist in 0.16 read a
// plain number like 0.16 does: as milliseconds, except fanResponseDelay (seconds).
func TestLoadConfig_OldDurationKeys_KeepPlainNumberMeaning(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, `
fanResponseDelay: 3
tempSensorPollingRate: 250
rpmPollingRate: 1500
controllerAdjustmentTickRate: 300
fanController:
  pwmSetDelay: 7
analysis:
  sampleDelay: 150
  settleTimeout: 20000
fans:
  - id: fan
    curve: curve
    file:
      path: /tmp/pwm
    pwmSetDelay: 12
    sanityCheck:
      fanModeChangedByThirdParty:
        throttleDuration: 5000
`)

	require.NoError(t, err)
	assert.Equal(t, 3*time.Second, cfg.FanResponseDelay.Duration())
	assert.Equal(t, 250*time.Millisecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 1500*time.Millisecond, cfg.RpmPollingRate)
	// the deprecated controllerAdjustmentTickRate is moved to fanController.adjustmentTickRate
	assert.Equal(t, 300*time.Millisecond, cfg.FanController.AdjustmentTickRate)
	assert.Equal(t, 7*time.Millisecond, cfg.FanController.PwmSetDelay)
	assert.Equal(t, 150*time.Millisecond, cfg.Analysis.SampleDelay)
	assert.Equal(t, 20*time.Second, cfg.Analysis.SettleTimeout)
	require.Len(t, cfg.Fans, 1)
	require.NotNil(t, cfg.Fans[0].PwmSetDelay)
	assert.Equal(t, 12*time.Millisecond, *cfg.Fans[0].PwmSetDelay)
	assert.Equal(t, 5*time.Second, cfg.Fans[0].SanityCheck.FanModeChangedByThirdParty.ThrottleDuration)
}

func TestLoadConfig_OldDurationKeys_FractionIsMilliseconds(t *testing.T) {
	cfg, err := loadConfigFromYamlWithError(t, "tempSensorPollingRate: 0.5\nrpmPollingRate: 1.5\n")

	require.NoError(t, err)
	// like in 0.16: a fraction of a millisecond
	assert.Equal(t, 500*time.Microsecond, cfg.TempSensorPollingRate)
	assert.Equal(t, 1500*time.Microsecond, cfg.RpmPollingRate)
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
		if !field.IsExported() {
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

// readmeDurationKeys parses the table of the README section "Durations" into key -> meaning of a plain number.
func readmeDurationKeys(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../README.md")
	require.NoError(t, err)
	readme := string(data)
	start := strings.Index(readme, "\n### Durations\n")
	require.NotEqual(t, -1, start, "README has no section Durations")
	section := readme[start+1:]
	if end := strings.Index(section[1:], "\n#"); end != -1 {
		section = section[:end+1]
	}

	keyPattern := regexp.MustCompile("`([^`]+)`")
	braces := regexp.MustCompile(`^(.*)\{([^}]*)\}(.*)$`)
	result := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 4 || !strings.Contains(cells[1], "`") {
			continue
		}
		meaning := strings.TrimSpace(cells[2])
		for _, match := range keyPattern.FindAllStringSubmatch(cells[1], -1) {
			key := match[1]
			if parts := braces.FindStringSubmatch(key); parts != nil {
				for _, alternative := range strings.Split(parts[2], ",") {
					result[parts[1]+alternative+parts[3]] = meaning
				}
				continue
			}
			result[key] = meaning
		}
	}
	return result
}

// TestDurationKeys_MatchReadme makes sure that every duration key of the config is listed in the README table
// "Durations" with the meaning of a plain number for its type. A new key must use UnitDuration.
func TestDurationKeys_MatchReadme(t *testing.T) {
	fromConfig := map[string]string{}
	collectDurationKeys(reflect.TypeOf(Configuration{}), "", map[reflect.Type]bool{}, fromConfig)
	fromReadme := readmeDurationKeys(t)

	keys := func(m map[string]string) []string {
		var result []string
		for k := range m {
			result = append(result, k)
		}
		sort.Strings(result)
		return result
	}
	assert.Equal(t, keys(fromConfig), keys(fromReadme), "duration keys in the config structs vs. README \"Durations\"")
	for key, meaning := range fromConfig {
		if readmeMeaning, ok := fromReadme[key]; ok {
			assert.Equal(t, meaning, readmeMeaning, "meaning of a plain number for %s", key)
		}
	}

	// the keys that exist in 0.16 are the only ones that may accept a plain number
	keysOf016 := []string{
		"fanResponseDelay", "tempSensorPollingRate", "rpmPollingRate", "controllerAdjustmentTickRate",
		"fanController.adjustmentTickRate", "fanController.pwmSetDelay", "analysis.sampleDelay",
		"analysis.settleTimeout", "fans[].pwmSetDelay", "fans[].sanityCheck.fanModeChangedByThirdParty.throttleDuration",
	}
	for key, meaning := range fromConfig {
		if meaning != durationTypes[reflect.TypeOf(UnitDuration(0))] {
			assert.Contains(t, keysOf016, key, "%s is new since 0.16 and must use UnitDuration", key)
		}
	}
}
