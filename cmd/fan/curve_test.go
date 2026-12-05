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

func TestPwmSettingsRows_DefaultRule_FullRangeForEverySavedRule(t *testing.T) {
	for _, rule := range []fans.SaturationRule{fans.SaturationRuleLegacy, fans.SaturationRulePeakRatio, fans.SaturationRuleFullRange,
		fans.SaturationRuleUnverified, "someFutureRule"} {
		t.Run(string(rule), func(t *testing.T) {
			fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
			curve := saturatingCurve()

			rows := pwmSettingsRows(fan, &curve, rule)

			assert.Contains(t, rows, []string{"Max PWM", "255"})
			assert.Contains(t, rows, []string{"Max PWM Rule", "fullRange: the full range"})
		})
	}
}

func TestPwmSettingsRows_Saturation_AppliesTheSavedRule(t *testing.T) {
	tests := map[string]struct {
		rule         fans.SaturationRule
		want         string
		wantMeasured string
		wantRule     string
	}{
		"new analysis": {rule: fans.SaturationRulePeakRatio, want: "146",
			wantRule: "saturation: the lowest PWM value with 98% of the peak RPM"},
		"data of an older version": {rule: fans.SaturationRuleLegacy, want: "255",
			wantRule: "saturation: RPM curve of an older version, the highest PWM value with 95% of the peak RPM (run 'fan2go fan --id fan init' to use it)"},
		"implausible curve top": {rule: fans.SaturationRuleFullRange, want: "255",
			wantRule: "saturation: no reliable saturation point found, the full range"},
		"analyzed without saturation": {rule: fans.SaturationRuleUnverified, want: "255", wantMeasured: "146 (unverified)",
			wantRule: "saturation: top of the RPM curve not verified, the full range (run 'fan2go fan --id fan init' to use it)"},
		"unknown": {rule: "someFutureRule", want: "255",
			wantRule: `saturation: unknown saved saturation rule "someFutureRule", the full range`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{},
				MaxPwmRule: configuration.MaxPwmSaturation}}
			curve := saturatingCurve()

			rows := pwmSettingsRows(fan, &curve, tt.rule)

			wantMeasured := tt.wantMeasured
			if wantMeasured == "" {
				wantMeasured = tt.want
			}
			assert.Contains(t, rows, []string{"Max PWM", tt.want})
			assert.Contains(t, rows, []string{"Measured Max PWM", wantMeasured})
			assert.Contains(t, rows, []string{"Max PWM Rule", tt.wantRule})
		})
	}
}

func TestPwmSettingsRows_Saturation_DataOfAnOlderVersionOfAFanThatDoesntSaturate_NoInitHint(t *testing.T) {
	// GIVEN: a linear fan: the saturation point is within a few values of the top, like the daemon, no hint
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{},
		MaxPwmRule: configuration.MaxPwmSaturation}}
	curve := map[int]float64{}
	for pwm := fans.MinPwmValue; pwm <= fans.MaxPwmValue; pwm++ {
		curve[pwm] = 0
		if pwm >= 50 {
			curve[pwm] = 1000 + 5*float64(pwm-50)
		}
	}

	rows := pwmSettingsRows(fan, &curve, fans.SaturationRuleLegacy)

	assert.Contains(t, rows, []string{"Max PWM Rule", "saturation: RPM curve of an older version, the highest PWM value with 95% of the peak RPM"})
}

func TestPwmSettingsRows_DefaultRule_UnverifiedData_ShowsTheUnverifiedSaturationPoint(t *testing.T) {
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
	curve := saturatingCurve()

	rows := pwmSettingsRows(fan, &curve, fans.SaturationRuleUnverified)

	assert.Contains(t, rows, []string{"Max PWM", "255"})
	assert.Contains(t, rows, []string{"Max PWM Rule", "fullRange: the full range"})
	assert.Contains(t, rows, []string{"Measured Max PWM", "146 (unverified)"})
}

// peakRatioAttachFan is a hwmon fan whose AttachFanRpmCurveData leaves the saturation point as maxPwm, so only
// ApplySaturationRule with the rule of the fan config (see fans.EffectiveSaturationRule) raises it.
type peakRatioAttachFan struct {
	*fans.HwMonFan
}

func (fan *peakRatioAttachFan) AttachFanRpmCurveData(curveData *map[int]float64) error {
	err := fan.HwMonFan.AttachFanRpmCurveData(curveData)
	_, saturationPoint := fans.ComputePwmBoundariesFromCurveData(*curveData, fans.MaxPwmValue)
	fan.SetMaxPwm(saturationPoint, false)
	return err
}

func TestPwmSettingsRows_DefaultRule_RaisesALowerMaxPwmToTheFullRange(t *testing.T) {
	// GIVEN: a fan with maxPwm 146 after the curve is attached, and data saved with the saturation point
	fan := &peakRatioAttachFan{&fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}}
	curve := saturatingCurve()
	require.NoError(t, fan.AttachFanRpmCurveData(&curve))
	require.Equal(t, 146, fan.GetMaxPwm())

	// WHEN
	rows := pwmSettingsRows(fan, &curve, fans.SaturationRulePeakRatio)

	// THEN: the default rule of the fan config, not the saved one
	assert.Contains(t, rows, []string{"Max PWM", "255"})
}

func TestPwmSettingsRows_MeasuredMaxPwmIsTheSaturationPoint(t *testing.T) {
	// also without maxPwmRule: saturation, so users can see what it would give
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
	curve := saturatingCurve()

	rows := pwmSettingsRows(fan, &curve, fans.SaturationRulePeakRatio)

	assert.Contains(t, rows, []string{"Max PWM", "255"})
	assert.Contains(t, rows, []string{"Measured Max PWM", "146"})
}

func TestPwmSettingsRows_ConfiguredMaxPwmWins(t *testing.T) {
	for _, rule := range []configuration.MaxPwmRule{"", configuration.MaxPwmSaturation} {
		t.Run(string(rule), func(t *testing.T) {
			maxPwm := 200
			fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{},
				MaxPwmRule: rule, MaxPwm: &maxPwm}, MaxPwm: &maxPwm}
			curve := saturatingCurve()

			rows := pwmSettingsRows(fan, &curve, fans.SaturationRulePeakRatio)

			assert.Contains(t, rows, []string{"Max PWM", "200"})
			assert.Contains(t, rows, []string{"Max PWM Rule", "configured maxPwm"})
		})
	}
}

func TestPwmSettingsRows_Saturation_NotAnalyzedYet(t *testing.T) {
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{},
		MaxPwmRule: configuration.MaxPwmSaturation}}

	rows := pwmSettingsRows(fan, nil, fans.SaturationRuleLegacy)

	assert.Contains(t, rows, []string{"Max PWM", "255"})
	assert.Contains(t, rows, []string{"Max PWM Rule", "saturation: not analyzed yet, the full range"})
}

func TestPwmSettingsRows_NoCurveData(t *testing.T) {
	fan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}

	rows := pwmSettingsRows(fan, nil, fans.SaturationRuleLegacy)

	assert.Contains(t, rows, []string{"Measured Max PWM", "-"})
}

func TestSavedMaxPwmRule(t *testing.T) {
	hwmonFan := &fans.HwMonFan{Config: configuration.FanConfig{ID: "fan", HwMon: &configuration.HwMonFanConfig{}}}
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	p := persistence.NewPersistence(dbPath)

	// no analysis info: data of an older version
	assert.Equal(t, fans.SaturationRuleLegacy, savedSaturationRule(p, hwmonFan))

	require.NoError(t, p.SaveFanAnalysisInfo("fan", persistence.FanAnalysisInfo{SaturationRule: fans.SaturationRulePeakRatio}))
	assert.Equal(t, fans.SaturationRulePeakRatio, savedSaturationRule(p, hwmonFan))

	// fans that aren't analyzed
	fileFan := &fans.FileFan{Config: configuration.FanConfig{ID: "fan", File: &configuration.FileFanConfig{}}}
	assert.Equal(t, fans.SaturationRulePeakRatio, savedSaturationRule(p, fileFan))

	// the database can't be read (a directory): the full range, like the daemon
	assert.Equal(t, fans.SaturationRuleFullRange, savedSaturationRule(persistence.NewPersistence(t.TempDir()), hwmonFan))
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
		rule                     fans.SaturationRule
		wantStartPwm, wantMaxPwm string
	}{
		// not the lowest PWM with 98% of the peak RPM (1)
		"flat curve":   {curve: flat, rule: fans.SaturationRulePeakRatio, wantStartPwm: "1", wantMaxPwm: "255"},
		"normal curve": {curve: normal, rule: fans.SaturationRulePeakRatio, wantStartPwm: "50", wantMaxPwm: "50"},
		// data of an older version: the highest PWM with 95% of the peak RPM
		"normal curve, legacy rule":     {curve: normal, rule: fans.SaturationRuleLegacy, wantStartPwm: "50", wantMaxPwm: "255"},
		"normal curve, full range rule": {curve: normal, rule: fans.SaturationRuleFullRange, wantStartPwm: "50", wantMaxPwm: "255"},
		"normal curve, unverified":      {curve: normal, rule: fans.SaturationRuleUnverified, wantStartPwm: "50", wantMaxPwm: "50 (unverified)"},
		"no data":                       {curve: nil, rule: fans.SaturationRulePeakRatio, wantStartPwm: "-", wantMaxPwm: "-"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			startPwm, maxPwm := measuredPwmBoundaries(fan, tt.curve, tt.rule)
			assert.Equal(t, tt.wantStartPwm, startPwm)
			assert.Equal(t, tt.wantMaxPwm, maxPwm)
		})
	}
}
