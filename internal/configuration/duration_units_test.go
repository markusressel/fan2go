package configuration

import (
	"bytes"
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
