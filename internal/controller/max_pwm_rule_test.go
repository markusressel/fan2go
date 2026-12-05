package controller

import (
	"context"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampledLinearCurve returns samples of a fan that spins from PWM 32 on, 400 to 2000 RPM, every 16 PWM values and
// at 255, with 0 RPM below 32.
func sampledLinearCurve() map[int]float64 {
	data := map[int]float64{}
	for pwm := 0; pwm <= 255; pwm += 16 {
		if pwm < 32 {
			data[pwm] = 0
		} else {
			data[pwm] = 400 + float64(pwm-32)*1600/223
		}
	}
	data[255] = 2000
	return data
}

// saturatingRpm runs at 1000 RPM at PWM 50, rises to 2000 RPM at PWM 150 and stays there
func saturatingRpm(pwm int) float64 {
	switch {
	case pwm < 50:
		return 0
	case pwm < 150:
		return 1000 + 10*float64(pwm-50)
	default:
		return 2000
	}
}

func cleanUpCurve(t *testing.T, data map[int]float64) (*FanCurveAnalyzer, map[int]float64, int) {
	t.Helper()
	analyzer := &FanCurveAnalyzer{}
	curve, err := analyzer.rpmCurveMeasurementCleanup(data)
	require.NoError(t, err)
	_, maxPwm := fans.ComputePwmBoundariesFromCurveData(curve, fans.MaxPwmValue)
	return analyzer, curve, maxPwm
}

// A single garbage RPM sample (e.g. a bad tach read) must not cap the fan: making the curve monotonic lifts every
// higher value to it, and the derived maxPwm dropped to 73 for a spike of 2100 RPM at PWM 64.
func TestRpmCurveMeasurementCleanup_SingleSpike_DoesNotCapTheFan(t *testing.T) {
	for _, spike := range []float64{2100, 2600, 6000} {
		t.Run("", func(t *testing.T) {
			// GIVEN
			data := sampledLinearCurve()
			data[64] = spike

			// WHEN
			analyzer, curve, maxPwm := cleanUpCurve(t, data)

			// THEN: like without the spike
			assert.Equal(t, []int{64}, analyzer.rpmOutliers)
			assert.Equal(t, fans.SaturationRulePeakRatio, analyzer.saturationRule)
			assert.GreaterOrEqual(t, maxPwm, 250)
			assert.Equal(t, 2000.0, curve[255])
			assert.Less(t, curve[64], 1000.0)
		})
	}
}

func TestRpmCurveMeasurementCleanup_CleanData_MaxPwmNearTheTop(t *testing.T) {
	analyzer, _, maxPwm := cleanUpCurve(t, sampledLinearCurve())

	assert.Empty(t, analyzer.rpmOutliers)
	assert.Equal(t, fans.SaturationRulePeakRatio, analyzer.saturationRule)
	assert.InDelta(t, 253, maxPwm, 2)
}

func TestRpmCurveMeasurementCleanup_TwoAdjacentSpikes_DoNotCapTheFan(t *testing.T) {
	data := sampledLinearCurve()
	data[64] = 2100
	data[80] = 2100

	analyzer, _, maxPwm := cleanUpCurve(t, data)

	assert.Equal(t, []int{64, 80}, analyzer.rpmOutliers)
	assert.GreaterOrEqual(t, maxPwm, 250)
}

func TestRpmCurveMeasurementCleanup_SaturatingFan_CutsOffTheFlatTop(t *testing.T) {
	for _, withSpike := range []bool{false, true} {
		t.Run("", func(t *testing.T) {
			// GIVEN: samples every 8 PWM values, with 2% tach noise on the plateau
			data := map[int]float64{}
			for pwm := 0; pwm <= 255; pwm += 8 {
				data[pwm] = saturatingRpm(pwm)
				if pwm >= 150 && (pwm/8)%2 == 0 {
					data[pwm] *= 1.02
				}
			}
			data[255] = 2000
			if withSpike {
				data[64] = 2600
			}

			// WHEN
			analyzer, _, maxPwm := cleanUpCurve(t, data)

			// THEN
			assert.Equal(t, fans.SaturationRulePeakRatio, analyzer.saturationRule)
			assert.GreaterOrEqual(t, maxPwm, 140)
			assert.LessOrEqual(t, maxPwm, 180)
		})
	}
}

func TestRemoveRpmOutliers_SlowTopSample_RemovesAtMostOneSample(t *testing.T) {
	// GIVEN: a bad (slow) read at PWM 255
	data := map[int]float64{0: 0, 200: 1800, 240: 1950, 248: 1980, 252: 1990, 254: 1995, 255: 1000}

	// WHEN
	removed := removeRpmOutliers(data)

	// THEN: only the sample with 2 samples above it that the slow one drags down
	assert.Equal(t, []int{252}, removed)
	assert.Contains(t, data, 254)
	assert.Contains(t, data, 255)
}

func TestRemoveRpmOutliers_KeepsSamplesThatRise(t *testing.T) {
	data := sampledLinearCurve()

	assert.Empty(t, removeRpmOutliers(data))
	assert.Equal(t, sampledLinearCurve(), data)
}

func TestSaturationRuleOfCurve_PlateauOfASingleSample_UsesTheFullRange(t *testing.T) {
	// GIVEN: a spike right below the top sample, too close to the top to be checked by removeRpmOutliers
	samples := map[int]float64{32: 400, 128: 1090, 240: 1890, 254: 6000, 255: 2000}
	curve, err := util.InterpolateLinearly(&map[int]float64{0: 0, 32: 400, 128: 1090, 240: 1890, 254: 6000, 255: 6000}, 0, 255)
	require.NoError(t, err)

	assert.Equal(t, fans.SaturationRuleFullRange, saturationRuleOfCurve(curve, samples))
}

func TestSaturationRuleOfCurve_PlateauOfSeveralSamples_UsesThePeakRatio(t *testing.T) {
	samples := map[int]float64{50: 1000, 100: 1500, 150: 2000, 200: 2000, 255: 1950}
	curve, err := util.InterpolateLinearly(&map[int]float64{0: 0, 50: 1000, 100: 1500, 150: 2000, 255: 2000}, 0, 255)
	require.NoError(t, err)

	assert.Equal(t, fans.SaturationRulePeakRatio, saturationRuleOfCurve(curve, samples))
}

// --- the full analysis ---

func TestRunInitialization_SpikeAtOnePwmValue_SavesACurveThatDoesNotCapTheFan(t *testing.T) {
	// GIVEN: a fan whose tach reports garbage at one of the sampled values
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newAnalysisTestFan(clock)
	fan.rpm = func(raw int) float64 {
		if raw == 124 {
			return 2600
		}
		return linearRpm(raw)
	}
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	// WHEN
	curve, err := controller.RunInitializationAndRestore(context.Background())

	// THEN
	require.NoError(t, err)
	_, maxPwm := fans.ComputePwmBoundariesFromCurveData(curve, fans.MaxPwmValue)
	assert.GreaterOrEqual(t, maxPwm, 245)
	assert.Equal(t, fans.SaturationRulePeakRatio, p.analysisInfos["fan"].SaturationRule)
}

func TestRunInitialization_SavesTheSaturationRule(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	fan.rpm = saturatingRpm
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	curve, err := controller.RunInitializationAndRestore(context.Background())

	require.NoError(t, err)
	assert.Equal(t, fans.SaturationRulePeakRatio, p.analysisInfos["fan"].SaturationRule)
	_, maxPwm := fans.ComputePwmBoundariesFromCurveData(curve, fans.MaxPwmValue)
	assert.Less(t, maxPwm, 200)
}

// --- applying the saved rule at startup ---

// newMaxPwmRuleTestController returns a controller for a fan with maxPwmRule: saturation, the curve of a fan that
// saturates at PWM 150 and the maxPwm that AttachFanRpmCurveData derives from it (the lowest PWM with 98% of the
// peak RPM).
func newMaxPwmRuleTestController(t *testing.T, info *persistence.FanAnalysisInfo) (*DefaultFanController, *analysisTestFan) {
	t.Helper()
	clock := util.NewFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	curve := map[int]float64{}
	for pwm := 0; pwm <= 255; pwm++ {
		curve[pwm] = saturatingRpm(pwm)
	}
	fan.speedCurve = &curve
	_, derived := fans.ComputePwmBoundariesFromCurveData(curve, fans.MaxPwmValue)
	require.Equal(t, 146, derived)
	fan.derivedMax = &derived
	p := newFakePersistence()
	if info != nil {
		p.analysisInfos["fan"] = *info
	}
	return newAnalysisTestController(p, fan, clock), fan
}

func TestApplyMaxPwmRule_DataOfAnOlderVersion_KeepsTheOldMaxPwm(t *testing.T) {
	for name, info := range map[string]*persistence.FanAnalysisInfo{
		// fan2go 0.16 and older saved no analysis info
		"no analysis info": nil,
		// written before the rule was saved
		"no rule": {Quirk: "corsaircpro", QuirkVersion: 1},
	} {
		t.Run(name, func(t *testing.T) {
			controller, fan := newMaxPwmRuleTestController(t, info)

			controller.applyMaxPwmRule()

			// the highest PWM with 95% of the peak RPM, like fan2go 0.16
			assert.Equal(t, 255, fan.GetMaxPwm())
		})
	}
}

func TestApplyMaxPwmRule_NewAnalysis_UsesTheLowestPwmWithTheRatio(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, &persistence.FanAnalysisInfo{SaturationRule: fans.SaturationRulePeakRatio})

	controller.applyMaxPwmRule()

	assert.Equal(t, 146, fan.GetMaxPwm())
}

func TestApplyMaxPwmRule_FullRangeOrUnknownRule_UsesTheFullRange(t *testing.T) {
	for _, rule := range []fans.SaturationRule{fans.SaturationRuleFullRange, "someFutureRule"} {
		t.Run(string(rule), func(t *testing.T) {
			controller, fan := newMaxPwmRuleTestController(t, &persistence.FanAnalysisInfo{SaturationRule: rule})

			controller.applyMaxPwmRule()

			assert.Equal(t, 255, fan.GetMaxPwm())
		})
	}
}

func TestApplyMaxPwmRule_ConfiguredMaxPwm_IsKept(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, nil)
	configured := 120
	fan.configMaxPwm = &configured

	controller.applyMaxPwmRule()

	assert.Equal(t, 120, fan.GetMaxPwm())
}

func TestApplyMaxPwmRule_AlignedMaxPwmIsNotLowered(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, &persistence.FanAnalysisInfo{SaturationRule: fans.SaturationRulePeakRatio})
	aligned := 160
	fan.derivedMax = &aligned

	controller.applyMaxPwmRule()

	assert.Equal(t, 160, fan.GetMaxPwm())
}

// --- the default maxPwm rule (full range) and the opt-in (maxPwmRule: saturation) ---

// savedAnalysisInfos are the analysis infos the daemon may load: none (fan2go 0.16 and older), one without a rule
// (written before the rule was saved), and one per rule.
func savedAnalysisInfos() map[string]*persistence.FanAnalysisInfo {
	return map[string]*persistence.FanAnalysisInfo{
		"no analysis info": nil,
		"no rule":          {Quirk: "corsaircpro", QuirkVersion: 1},
		"peakRatio":        {SaturationRule: fans.SaturationRulePeakRatio},
		"fullRange":        {SaturationRule: fans.SaturationRuleFullRange},
		"unverified":       {SaturationRule: fans.SaturationRuleUnverified},
		"unknown":          {SaturationRule: "someFutureRule"},
	}
}

func TestApplyMaxPwmRule_DefaultRule_UsesTheFullRangeForEverySavedRule(t *testing.T) {
	for _, rule := range []configuration.MaxPwmRule{"", configuration.MaxPwmFullRange} {
		for name, info := range savedAnalysisInfos() {
			t.Run(string(rule)+"/"+name, func(t *testing.T) {
				// GIVEN: the maxPwm AttachFanRpmCurveData derived from the curve before (146)
				controller, fan := newMaxPwmRuleTestController(t, info)
				fan.maxPwmRule = rule

				// WHEN
				log := captureLog(t, controller.applyMaxPwmRule)

				// THEN: full speed, and no advice to analyze the fan again
				assert.Equal(t, 255, fan.GetMaxPwm())
				assert.NotContains(t, log, "init")
				assert.NotContains(t, log, "Derived maxPwm")
			})
		}
	}
}

func TestApplyMaxPwmRule_Saturation_UnverifiedCurveTop_UsesTheFullRangeAndRecommendsInit(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, &persistence.FanAnalysisInfo{SaturationRule: fans.SaturationRuleUnverified})

	log := captureLog(t, controller.applyMaxPwmRule)

	assert.Equal(t, 255, fan.GetMaxPwm())
	assert.Contains(t, log, "Run 'fan2go fan --id fan init' to use its saturation point")
}

func TestApplyMaxPwmRule_Saturation_DataOfAnOlderVersion_RecommendsInit(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, nil)

	log := captureLog(t, controller.applyMaxPwmRule)

	assert.Equal(t, 255, fan.GetMaxPwm())
	assert.Contains(t, log, "The saturation point (maxPwmRule: saturation) is about 146. To use it, run 'fan2go fan --id fan init'")
}

func TestApplyMaxPwmRule_DefaultRule_ConfiguredMaxPwmWins(t *testing.T) {
	controller, fan := newMaxPwmRuleTestController(t, &persistence.FanAnalysisInfo{SaturationRule: fans.SaturationRulePeakRatio})
	fan.maxPwmRule = ""
	configured := 120
	fan.configMaxPwm = &configured

	controller.applyMaxPwmRule()

	assert.Equal(t, 120, fan.GetMaxPwm())
}

func TestAlignDerivedMaxPwmWithOutputLevels_OnlyWithSaturation(t *testing.T) {
	for rule, want := range map[configuration.MaxPwmRule]int{"": 146, configuration.MaxPwmSaturation: 192} {
		t.Run(string(rule), func(t *testing.T) {
			// GIVEN: a fan with 4 output levels and a derived maxPwm inside a level that doesn't reach the ratio
			controller, fan := newMaxPwmRuleTestController(t, nil)
			fan.maxPwmRule = rule
			identityMapped(controller)
			for raw := 0; raw <= 255; raw++ {
				controller.setPwmToGetPwmMap[raw] = raw / 64
			}

			controller.alignDerivedMaxPwmWithOutputLevels()

			assert.Equal(t, want, fan.GetMaxPwm())
		})
	}
}

func TestRunInitialization_DefaultRule_DoesNotMeasureTheCurveTopAgain(t *testing.T) {
	// GIVEN: a fan that saturates at PWM 150, without maxPwmRule: saturation
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newAnalysisTestFan(clock)
	fan.rpm = saturatingRpm
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	// WHEN
	var err error
	log := captureLog(t, func() { _, err = controller.RunInitializationAndRestore(context.Background()) })

	// THEN: the curve is saved, but its top isn't verified, so maxPwmRule: saturation needs a new analysis
	require.NoError(t, err)
	assert.NotContains(t, log, "Verifying the top of the RPM curve")
	assert.Equal(t, fans.SaturationRuleUnverified, p.analysisInfos["fan"].SaturationRule)
	assert.Contains(t, log, "Analysis boundaries detected (before config overrides): Start 50, Max 255")
	assert.Contains(t, log, "Saturation point (used as maxPwm with maxPwmRule: saturation): about 154, unverified")
}

func TestRunInitialization_DefaultRule_FanThatDoesntSaturate_SavesThePeakRatio(t *testing.T) {
	// GIVEN: a fan whose saturation point is near the top: nothing to verify
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newAnalysisTestFan(clock)
	fan.rpm = linear400Rpm
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	// WHEN
	var err error
	log := captureLog(t, func() { _, err = controller.RunInitializationAndRestore(context.Background()) })

	// THEN: maxPwmRule: saturation can use the data without a new analysis
	require.NoError(t, err)
	assert.Equal(t, fans.SaturationRulePeakRatio, p.analysisInfos["fan"].SaturationRule)
	assert.Contains(t, log, "Analysis boundaries detected (before config overrides): Start 32, Max 255")
	assert.Contains(t, log, "Saturation point (used as maxPwm with maxPwmRule: saturation)")
}
