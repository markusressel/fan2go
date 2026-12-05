package fan

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saturatingCurve is the curve of a fan that starts at PWM 50 (1000 RPM) and saturates at PWM 150 (2000 RPM)
func saturatingCurve() map[int]float64 {
	curve := map[int]float64{}
	for pwm := fans.MinPwmValue; pwm <= fans.MaxPwmValue; pwm++ {
		switch {
		case pwm < 50:
			curve[pwm] = 0
		case pwm < 150:
			curve[pwm] = 1000 + 10*float64(pwm-50)
		default:
			curve[pwm] = 2000
		}
	}
	return curve
}

func TestPwmSettingsRows_AppliesTheMaxPwmRule(t *testing.T) {
	tests := map[string]struct {
		rule fans.MaxPwmRule
		want string
	}{
		"new analysis":             {rule: fans.MaxPwmRulePeakRatio, want: "146"},
		"data of an older version": {rule: fans.MaxPwmRuleLegacy, want: "255"},
		"implausible curve top":    {rule: fans.MaxPwmRuleFullRange, want: "255"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
			curve := saturatingCurve()

			rows := pwmSettingsRows(fan, &curve, tt.rule)

			assert.Contains(t, rows, []string{"Max PWM", tt.want})
			assert.Contains(t, rows, []string{"Measured Max PWM", tt.want})
		})
	}
}

func TestPwmSettingsRows_NoCurveData(t *testing.T) {
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}

	rows := pwmSettingsRows(fan, nil, fans.MaxPwmRuleLegacy)

	assert.Contains(t, rows, []string{"Measured Max PWM", "-"})
}

func TestSavedMaxPwmRule(t *testing.T) {
	hwmonFan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	p := persistence.NewPersistence(dbPath)

	// no analysis info: data of an older version
	assert.Equal(t, fans.MaxPwmRuleLegacy, savedMaxPwmRule(p, hwmonFan))

	require.NoError(t, p.SaveFanAnalysisInfo("fan", persistence.FanAnalysisInfo{MaxPwmRule: fans.MaxPwmRulePeakRatio}))
	assert.Equal(t, fans.MaxPwmRulePeakRatio, savedMaxPwmRule(p, hwmonFan))

	// fans that aren't analyzed
	fileFan := &fans.FileFan{Config: configuration.FanConfig{ID: "fan", File: &configuration.FileFanConfig{}}}
	assert.Equal(t, fans.MaxPwmRulePeakRatio, savedMaxPwmRule(p, fileFan))

	// the database can't be read (a directory): the full range, like the daemon
	assert.Equal(t, fans.MaxPwmRuleFullRange, savedMaxPwmRule(persistence.NewPersistence(t.TempDir()), hwmonFan))
}

func TestMeasuredPwmBoundaries(t *testing.T) {
	// a hwmon fan with an RPM sensor
	rpmInput := filepath.Join(t.TempDir(), "fan1_input")
	require.NoError(t, os.WriteFile(rpmInput, []byte("753\n"), 0o644))
	fan := &fans.HwMonFan{Config: configuration.FanConfig{
		ID: "fan", HwMon: &configuration.HwMonFanConfig{RpmInputPath: rpmInput},
	}}

	flat := map[int]float64{0: 0}
	normal := map[int]float64{}
	for pwm := 1; pwm <= fans.MaxPwmValue; pwm++ {
		flat[pwm] = 753
	}
	for pwm := fans.MinPwmValue; pwm <= fans.MaxPwmValue; pwm++ {
		normal[pwm] = 0
		if pwm >= 50 {
			normal[pwm] = 1000
		}
	}

	tests := map[string]struct {
		curve                    map[int]float64
		rule                     fans.MaxPwmRule
		wantStartPwm, wantMaxPwm string
	}{
		// not the lowest PWM with 98% of the peak RPM (1)
		"flat curve":   {curve: flat, rule: fans.MaxPwmRulePeakRatio, wantStartPwm: "1", wantMaxPwm: "255"},
		"normal curve": {curve: normal, rule: fans.MaxPwmRulePeakRatio, wantStartPwm: "50", wantMaxPwm: "50"},
		// data of an older version: the highest PWM with 95% of the peak RPM
		"normal curve, legacy rule":     {curve: normal, rule: fans.MaxPwmRuleLegacy, wantStartPwm: "50", wantMaxPwm: "255"},
		"normal curve, full range rule": {curve: normal, rule: fans.MaxPwmRuleFullRange, wantStartPwm: "50", wantMaxPwm: "255"},
		"no data":                       {curve: nil, rule: fans.MaxPwmRulePeakRatio, wantStartPwm: "-", wantMaxPwm: "-"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			startPwm, maxPwm := measuredPwmBoundaries(fan, tt.curve, tt.rule)
			assert.Equal(t, tt.wantStartPwm, startPwm)
			assert.Equal(t, tt.wantMaxPwm, maxPwm)
		})
	}
}
