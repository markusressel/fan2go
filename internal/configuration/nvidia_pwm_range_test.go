package configuration

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWarnAboutNvidiaPercentMaxPwm(t *testing.T) {
	nvidia := &NvidiaFanConfig{Device: "nvidia"}
	tests := map[string]struct {
		config      FanConfig
		wantWarning string
	}{
		"nvidia, maxPwm 100 (full speed in percent before 1.0.0)": {
			config: FanConfig{ID: "gpu", Nvidia: nvidia, MaxPwm: new(100)},
			wantWarning: "fan gpu: maxPwm (100) limits this nvidia fan to 40%: since fan2go 1.0.0, nvidia fans take " +
				"PWM values in 0..255 like every other fan type, not in percent. If 100 was meant as percent, use 255",
		},
		"nvidia, maxPwm 80": {
			config:      FanConfig{ID: "gpu", Nvidia: nvidia, MaxPwm: new(80)},
			wantWarning: "If 80 was meant as percent, use 204",
		},
		"nvidia, maxPwm above 100": {config: FanConfig{ID: "gpu", Nvidia: nvidia, MaxPwm: new(101)}},
		"nvidia, no maxPwm":        {config: FanConfig{ID: "gpu", Nvidia: nvidia}},
		"hwmon, maxPwm 100":        {config: FanConfig{ID: "gpu", HwMon: &HwMonFanConfig{}, MaxPwm: new(100)}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)

			warnAboutNvidiaPercentMaxPwm(tt.config)

			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.Empty(t, warnings.String())
			}
		})
	}
}

func TestWarnAboutNvidiaUnscaledCurveValues(t *testing.T) {
	nvidia := &NvidiaFanConfig{Device: "nvidia"}
	tests := map[string]struct {
		config      FanConfig
		wantWarning string
	}{
		"nvidia, unscaled": {
			config: FanConfig{ID: "gpu", Nvidia: nvidia, UseUnscaledCurveValues: true},
			wantWarning: "fan gpu: useUnscaledCurveValues: since fan2go 1.0.0, the curve values of nvidia fans are " +
				"PWM values in 0..255 like for every other fan type, not percent (e.g. 50 is 20%)",
		},
		"nvidia, unscaled, percent values": {
			config: FanConfig{ID: "gpu", Nvidia: nvidia, UseUnscaledCurveValues: true},
			wantWarning: "Percent values run the fan slower than before too: they used to be clamped (from \"40%\" " +
				"on, the fan ran at full speed), now \"50%\" is 51%",
		},
		"nvidia, scaled":  {config: FanConfig{ID: "gpu", Nvidia: nvidia}},
		"hwmon, unscaled": {config: FanConfig{ID: "gpu", HwMon: &HwMonFanConfig{}, UseUnscaledCurveValues: true}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)

			warnAboutNvidiaUnscaledCurveValues(tt.config)

			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.Empty(t, warnings.String())
			}
		})
	}
}

func TestWarnAboutNvidiaPercentPwmMap(t *testing.T) {
	nvidia := &NvidiaFanConfig{Device: "nvidia"}
	percentMap := PwmMapLinearConfig{0: 0, 128: 50, 255: 100}
	pwmMap := PwmMapLinearConfig{0: 0, 128: 128, 255: 255}
	tests := map[string]struct {
		config      FanConfig
		wantWarning string
	}{
		"nvidia, pwmMap to percent": {
			config: FanConfig{ID: "gpu", Nvidia: nvidia, PwmMap: &PwmMapConfig{Linear: &percentMap}},
			wantWarning: "fan gpu: the highest value of the pwmMap (100) limits this nvidia fan to 40%: since fan2go " +
				"1.0.0, nvidia fans take PWM values in 0..255",
		},
		"nvidia, pwmMap to 0..255": {config: FanConfig{ID: "gpu", Nvidia: nvidia, PwmMap: &PwmMapConfig{Linear: &pwmMap}}},
		"nvidia, identity":         {config: FanConfig{ID: "gpu", Nvidia: nvidia, PwmMap: &PwmMapConfig{Identity: &PwmMapIdentityConfig{}}}},
		"nvidia, no pwmMap":        {config: FanConfig{ID: "gpu", Nvidia: nvidia}},
		"hwmon, pwmMap to percent": {config: FanConfig{ID: "gpu", HwMon: &HwMonFanConfig{}, PwmMap: &PwmMapConfig{Linear: &percentMap}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			warnings := captureWarnings(t)

			warnAboutNvidiaPercentPwmMap(tt.config)

			if tt.wantWarning != "" {
				assert.Contains(t, warnings.String(), tt.wantWarning)
			} else {
				assert.Empty(t, warnings.String())
			}
		})
	}
}
