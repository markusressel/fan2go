package configuration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFanConfig_MaxPwmRule_IsDecodedFromYaml(t *testing.T) {
	warnings := captureWarnings(t)
	assert.Equal(t, MaxPwmSaturation, loadFanConfigFromYaml(t, "    maxPwmRule: saturation\n").MaxPwmRule)
	assert.Equal(t, MaxPwmFullRange, loadFanConfigFromYaml(t, "    maxPwmRule: fullRange\n").MaxPwmRule)
	// the default
	assert.Equal(t, MaxPwmRule(""), loadFanConfigFromYaml(t, "").MaxPwmRule)
	// a known key
	assert.NotContains(t, warnings.String(), "maxPwmRule")
}

func TestFanConfig_UsesSaturationMaxPwm(t *testing.T) {
	maxPwm := 200
	hwmon := &HwMonFanConfig{}
	tests := map[string]struct {
		config FanConfig
		want   bool
	}{
		"default":                     {config: FanConfig{HwMon: hwmon}, want: false},
		"fullRange":                   {config: FanConfig{HwMon: hwmon, MaxPwmRule: MaxPwmFullRange}, want: false},
		"saturation":                  {config: FanConfig{HwMon: hwmon, MaxPwmRule: MaxPwmSaturation}, want: true},
		"saturation, nvidia":          {config: FanConfig{Nvidia: &NvidiaFanConfig{}, MaxPwmRule: MaxPwmSaturation}, want: true},
		"saturation, configured max":  {config: FanConfig{HwMon: hwmon, MaxPwmRule: MaxPwmSaturation, MaxPwm: &maxPwm}, want: false},
		"saturation, file fan":        {config: FanConfig{File: &FileFanConfig{}, MaxPwmRule: MaxPwmSaturation}, want: false},
		"saturation, cmd fan":         {config: FanConfig{Cmd: &CmdFanConfig{}, MaxPwmRule: MaxPwmSaturation}, want: false},
		"fullRange, configured max":   {config: FanConfig{HwMon: hwmon, MaxPwmRule: MaxPwmFullRange, MaxPwm: &maxPwm}, want: false},
		"default, configured max":     {config: FanConfig{HwMon: hwmon, MaxPwm: &maxPwm}, want: false},
		"saturation, no fan type set": {config: FanConfig{MaxPwmRule: MaxPwmSaturation}, want: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.config.UsesSaturationMaxPwm())
		})
	}
}

func TestValidateFanPwmLimits_MaxPwmRule(t *testing.T) {
	maxPwm := 200
	hwmon := &HwMonFanConfig{}
	tests := map[string]struct {
		config      FanConfig
		wantErr     string
		wantWarning string
	}{
		"default":    {config: FanConfig{ID: "fan", HwMon: hwmon}},
		"fullRange":  {config: FanConfig{ID: "fan", HwMon: hwmon, MaxPwmRule: MaxPwmFullRange}},
		"saturation": {config: FanConfig{ID: "fan", HwMon: hwmon, MaxPwmRule: MaxPwmSaturation}},
		"unknown": {config: FanConfig{ID: "fan", HwMon: hwmon, MaxPwmRule: "auto"},
			wantErr: `fan fan: invalid maxPwmRule "auto", must be one of: fullRange | saturation`},
		"saturation with a configured maxPwm": {config: FanConfig{ID: "fan", HwMon: hwmon, MaxPwmRule: MaxPwmSaturation, MaxPwm: &maxPwm},
			wantWarning: "fan fan: maxPwmRule: saturation is ignored, the configured maxPwm (200) is used"},
		"saturation for a file fan": {config: FanConfig{ID: "fan", File: &FileFanConfig{}, MaxPwmRule: MaxPwmSaturation},
			wantWarning: "fan fan: maxPwmRule: saturation is ignored, only hwmon and nvidia fans are analyzed"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)

			err := validateFanPwmLimits(tt.config)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.False(t, strings.Contains(warnings.String(), "maxPwmRule"), warnings.String())
			}
		})
	}
}
