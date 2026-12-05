package controller

import (
	"context"
	"maps"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linear400Rpm spins from PWM 32 on, 400 to 2000 RPM at PWM 255
func linear400Rpm(pwm int) float64 {
	if pwm < 32 {
		return 0
	}
	return 400 + float64(pwm-32)*1600/223
}

// garbageReadings describes bad tach readings of a driver that caches the RPM value for driverRpmCache (like it87):
// during the first visits of the fan at a PWM value in garbage, the reads within driverRpmCache of the first read
// of the visit report garbage[pwm] instead of the real RPM. A visit ends when the fan reads its RPM at another PWM
// value.
type garbageReadings struct {
	garbage map[int]float64
	visits  int
}

const driverRpmCache = 1500 * time.Millisecond

// rpmFunc returns the RPM function of a fan with the RPM rpm and these bad readings.
func (g garbageReadings) rpmFunc(clock util.Clock, rpm func(int) float64) func(int) float64 {
	visitCount := map[int]int{}
	last := -1
	var visitStarted time.Time
	return func(pwm int) float64 {
		now := clock.Now()
		if pwm != last {
			visitCount[pwm]++
			last = pwm
			visitStarted = now
		}
		if value, ok := g.garbage[pwm]; ok && visitCount[pwm] <= g.visits && now.Sub(visitStarted) < driverRpmCache {
			return value
		}
		return rpm(pwm)
	}
}

// analyzeMaxPwm runs the analysis of a fan with the RPM rpm and the given bad readings, and returns the maxPwm the
// daemon derives from the saved data (the saved rule applied), and the rule.
func analyzeMaxPwm(t *testing.T, rpm func(int) float64, garbage garbageReadings) (int, fans.SaturationRule) {
	t.Helper()
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	fan.rpm = garbage.rpmFunc(clock, rpm)
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	curve, err := controller.RunInitializationAndRestore(context.Background())

	require.NoError(t, err)
	rule := p.analysisInfos["fan"].SaturationRule
	return fans.DeriveMaxPwm(fan, curve, rule), rule
}

func TestRunInitialization_GarbageReadingNearThePeak_DoesNotLowerMaxPwm(t *testing.T) {
	cleanSaturating, _ := analyzeMaxPwm(t, saturatingRpm, garbageReadings{})
	cleanLinear, _ := analyzeMaxPwm(t, linear400Rpm, garbageReadings{})
	t.Logf("clean: saturating %d, linear %d", cleanSaturating, cleanLinear)

	tests := map[string]struct {
		rpm     func(int) float64
		garbage map[int]float64
		clean   int
	}{
		"saturating, 2030 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 2030}, clean: cleanSaturating},
		"saturating, 2000 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 2000}, clean: cleanSaturating},
		"saturating, 1990 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 1990}, clean: cleanSaturating},
		"saturating, 1990 at 51": {rpm: saturatingRpm, garbage: map[int]float64{51: 1990}, clean: cleanSaturating},
		// below the measured value at or below maxPwm, but close enough to the top speed to decide maxPwm
		"saturating, 1962 at 114": {rpm: saturatingRpm, garbage: map[int]float64{114: 1962}, clean: cleanSaturating},
		// too close to the top for the filter, a plateau of one sample: measured again although maxPwm is near the top
		"saturating, 2100 at 252":        {rpm: saturatingRpm, garbage: map[int]float64{252: 2100}, clean: cleanSaturating},
		"saturating, 1990 at 82 and 114": {rpm: saturatingRpm, garbage: map[int]float64{82: 1990, 114: 1990}, clean: cleanSaturating},
		"linear, 1963 at 127":            {rpm: linear400Rpm, garbage: map[int]float64{127: 1963}, clean: cleanLinear},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			maxPwm, rule := analyzeMaxPwm(t, tt.rpm, garbageReadings{garbage: tt.garbage, visits: 1})
			t.Logf("%s: maxPwm %d (%s)", name, maxPwm, rule)
			assert.GreaterOrEqual(t, maxPwm, tt.clean)
			// measuring again confirms the curve top, the fan keeps the benefit of the rule
			assert.Equal(t, fans.SaturationRulePeakRatio, rule)
		})
	}
}

// jumpsAtFullSpeedRpm spins from PWM 32 on, 400 to 1500 RPM at PWM 254, and at 2500 RPM at PWM 255
func jumpsAtFullSpeedRpm(pwm int) float64 {
	if pwm == 255 {
		return 2500
	}
	if pwm < 32 {
		return 0
	}
	return 400 + float64(pwm-32)*1100/222
}

func TestRunInitialization_GarbageReadingAtFullSpeed_KeepsTheFullRange(t *testing.T) {
	for _, garbage := range []float64{10, 1400} {
		t.Run("", func(t *testing.T) {
			// GIVEN: every visit of the analysis at PWM 255 starts with a bad reading
			g := garbageReadings{garbage: map[int]float64{255: garbage}, visits: 100}

			// WHEN
			maxPwm, rule := analyzeMaxPwm(t, jumpsAtFullSpeedRpm, g)

			// THEN
			t.Logf("garbage %.0f: maxPwm %d (%s)", garbage, maxPwm, rule)
			assert.Equal(t, 255, maxPwm)
		})
	}
}

// --- the outlier filter and the verification, on the measured samples ---

// sampleGrid returns samples of the fan with the given RPM at the values the analysis measures for a fan that
// starts at PWM 50: the binary search of the start boundary, the interior every 32 values, and the top values.
func sampleGrid(rpm func(int) float64) map[int]float64 {
	data := map[int]float64{}
	for _, pwm := range []int{127, 63, 31, 47, 55, 51, 49, 50, 82, 114, 146, 178, 210, 242, 252, 253, 254, 255} {
		data[pwm] = rpm(pwm)
	}
	return data
}

// linear50Rpm spins from PWM 50 on, 400 to 2000 RPM at PWM 255
func linear50Rpm(pwm int) float64 {
	if pwm < 50 {
		return 0
	}
	return 400 + float64(pwm-50)*1600/205
}

// A single reading close to the top speed is removed by the local reference of the filter (the median of the
// samples above it is close to the top speed of a saturating fan, the next samples above it are not).
func TestRpmCurveMeasurementCleanup_SingleReadingCloseToTheTopSpeed_IsRemoved(t *testing.T) {
	tests := map[string]struct {
		rpm     func(int) float64
		garbage map[int]float64
		want    int
	}{
		"saturating, 2030 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 2030}, want: 154},
		"saturating, 2000 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 2000}, want: 154},
		"saturating, 1990 at 82": {rpm: saturatingRpm, garbage: map[int]float64{82: 1990}, want: 154},
		"saturating, 1990 at 51": {rpm: saturatingRpm, garbage: map[int]float64{51: 1990}, want: 154},
		"linear, 1963 at 127":    {rpm: linear50Rpm, garbage: map[int]float64{127: 1963}, want: 254},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			data := sampleGrid(tt.rpm)
			for pwm, rpm := range tt.garbage {
				data[pwm] = rpm
			}

			analyzer, _, maxPwm := cleanUpCurve(t, data)

			assert.Equal(t, util.SortedKeys(tt.garbage), analyzer.rpmOutliers)
			assert.Equal(t, tt.want, maxPwm)
		})
	}
}

func TestRpmCurveMeasurementCleanup_PlateauOfASingleSample_UsesTheFullRange(t *testing.T) {
	// GIVEN: a bad reading right below the top sample, too close to the top to be checked by removeRpmOutliers
	data := map[int]float64{0: 0, 32: 400, 128: 1090, 200: 1600, 245: 6000, 255: 2000}

	analyzer, _, maxPwm := cleanUpCurve(t, data)
	require.Less(t, maxPwm, 255)

	assert.Equal(t, fans.SaturationRuleFullRange, analyzer.saturationRule)
}

func TestIsTopSampleSuspect(t *testing.T) {
	assert.False(t, isTopSampleSuspect(sampleGrid(linear50Rpm)))
	assert.False(t, isTopSampleSuspect(sampleGrid(saturatingRpm)))
	assert.False(t, isTopSampleSuspect(map[int]float64{0: 0, 255: 10}), "nothing spins")

	for _, top := range []float64{0, 10, 1900} {
		data := sampleGrid(linear50Rpm)
		data[255] = top
		assert.True(t, isTopSampleSuspect(data), "%.0f RPM at 255", top)
	}
}

func TestCurveTopValuesToVerify(t *testing.T) {
	t.Run("from the measured value at or below maxPwm", func(t *testing.T) {
		data := sampleGrid(saturatingRpm)
		analyzer, curve, maxPwm := cleanUpCurve(t, maps.Clone(data))
		require.Equal(t, 154, maxPwm)

		assert.Equal(t, []int{146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers, map[int]bool{}))
		assert.Equal(t, []int{146, 178}, curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers,
			map[int]bool{210: true, 242: true, 252: true, 253: true, 254: true, 255: true}))
	})
	t.Run("from a lower sample close to the RPM at maxPwm", func(t *testing.T) {
		data := sampleGrid(saturatingRpm)
		data[82] = 1990
		data[114] = 1990
		analyzer, curve, maxPwm := cleanUpCurve(t, maps.Clone(data))
		require.Less(t, maxPwm, 100)

		assert.Equal(t, []int{82, 114, 127, 146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers, map[int]bool{}))
	})
	t.Run("from a lower sample close to the RPM at maxPwm, below the measured value at or below maxPwm", func(t *testing.T) {
		// GIVEN: a bad reading at PWM 114 of 97% of the top speed: the monotonic step lifts the curve from 114 on
		// close to the top speed, so it decides maxPwm, which is above the next measured value (127)
		data := sampleGrid(saturatingRpm)
		data[114] = 1940
		analyzer, curve, maxPwm := cleanUpCurve(t, maps.Clone(data))
		require.Empty(t, analyzer.rpmOutliers)
		require.Greater(t, maxPwm, 127)
		require.Less(t, maxPwm, 154)

		// THEN: measured again, so the fixed reading lets maxPwm rise to the clean value
		assert.Equal(t, []int{114, 127, 146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers, map[int]bool{}))
	})
	t.Run("not the outliers the filter removed", func(t *testing.T) {
		data := sampleGrid(saturatingRpm)
		data[82] = 6000
		analyzer, curve, _ := cleanUpCurve(t, maps.Clone(data))
		require.Equal(t, []int{82}, analyzer.rpmOutliers)

		assert.Equal(t, []int{146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers, map[int]bool{}))
	})
	t.Run("the top sample if it is suspect", func(t *testing.T) {
		data := map[int]float64{0: 0, 50: 1000, 150: 2000, 200: 2000, 250: 2000, 255: 10}
		analyzer, curve, _ := cleanUpCurve(t, maps.Clone(data))

		result := curveTopValuesToVerify(data, curve, analyzer.saturationRule, analyzer.rpmOutliers, map[int]bool{})
		assert.Contains(t, result, 255)
	})
}

// --- applying the saved rule when the daemon starts ---

func TestFanController_Run_DataOfAnOlderVersion_KeepsTheFullRange(t *testing.T) {
	saturating := map[int]float64{}
	linear := map[int]float64{}
	for pwm := 0; pwm <= 255; pwm++ {
		saturating[pwm] = saturatingRpm(pwm)
		linear[pwm] = linear50Rpm(pwm)
	}
	tests := map[string]struct {
		curve    map[int]float64
		wantHint bool
	}{
		"saturating fan": {curve: saturating, wantHint: true},
		// the rules differ by 2 PWM values: no hint at every start
		"linear fan": {curve: linear, wantHint: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			defer setUpInitTestConfig(true)()

			// GIVEN: data saved by fan2go 0.16 (no analysis info), and the maxPwm AttachFanRpmCurveData derives
			fan := &noManualModeFan{newSaturationTestFan(util.NewFakeClock(time.Unix(1000, 0)))}
			_, derived := fans.ComputePwmBoundariesFromCurveData(tt.curve, fans.MaxPwmValue)
			require.Less(t, derived, 255)
			fan.derivedMax = &derived
			p := newFakePersistence()
			p.rpmData["fan"] = tt.curve
			seedIdentityMappings(p)
			controller := newInitTestController(p, fan)

			// WHEN
			var err error
			log := captureLog(t, func() { err = runUntilError(t, controller) })

			// THEN
			assert.ErrorIs(t, err, errNoManualMode)
			assert.Equal(t, 255, fan.GetMaxPwm())
			assert.Contains(t, log, "Fan fan: Derived maxPwm 255: the RPM curve was measured by an older version of fan2go")
			assert.Equal(t, tt.wantHint, strings.Contains(log, "run 'fan2go fan --id fan init'"), log)
		})
	}
}

// --- the fallbacks of the verification ---

// verifyCurveTopOf runs cleanUpAndVerifyCurveTop on the given measured samples, for a fan with the RPM rpm (modify
// changes the fan before, if not nil), and returns the analyzer, the log and the maxPwm of the saved rule.
func verifyCurveTopOf(t *testing.T, rpm func(int) float64, samples map[int]float64, modify func(fan *analysisTestFan)) (*FanCurveAnalyzer, string, int) {
	t.Helper()
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	fan.rpm = rpm
	if modify != nil {
		modify(fan)
	}
	controller := identityMapped(newAnalysisTestController(newFakePersistence(), fan, clock))
	analyzer := NewFanCurveAnalyzer(controller)

	var curve map[int]float64
	var err error
	log := captureLog(t, func() { curve, err = analyzer.cleanUpAndVerifyCurveTop(context.Background(), fan, samples) })

	require.NoError(t, err)
	return analyzer, log, fans.DeriveMaxPwm(fan, curve, analyzer.saturationRule)
}

func TestCleanUpAndVerifyCurveTop_ValueCantBeMeasuredAgain_UsesTheFullRange(t *testing.T) {
	// GIVEN: the samples of a fan that saturates at PWM 150, which doesn't report PWM 255 when it is measured again
	analyzer, _, maxPwm := verifyCurveTopOf(t, saturatingRpm, sampleGrid(saturatingRpm), func(fan *analysisTestFan) {
		fan.mismatchAt = map[int]bool{255: true}
	})

	assert.Equal(t, fans.SaturationRuleFullRange, analyzer.saturationRule)
	assert.Equal(t, 255, maxPwm)
}

func TestCleanUpAndVerifyCurveTop_FanStillStoppedAtTheTop_UsesTheFullRange(t *testing.T) {
	// GIVEN: a fan that reads 0 RPM at PWM 255, also when it is measured again
	rpm := func(pwm int) float64 {
		if pwm == 255 {
			return 0
		}
		return linear50Rpm(pwm)
	}
	samples := sampleGrid(rpm)

	analyzer, log, maxPwm := verifyCurveTopOf(t, rpm, samples, nil)

	assert.Contains(t, log, "measuring PWM [255] again")
	assert.Equal(t, fans.SaturationRuleFullRange, analyzer.saturationRule)
	assert.Equal(t, 255, maxPwm)
}

func TestCleanUpAndVerifyCurveTop_SlowTopSampleMeasuredAgain_UsesTheNewValue(t *testing.T) {
	// GIVEN: a bad reading of 0 RPM at PWM 255 of a fan that runs at 2000 RPM there
	samples := sampleGrid(linear50Rpm)
	samples[255] = 0

	analyzer, _, maxPwm := verifyCurveTopOf(t, linear50Rpm, samples, nil)

	assert.Equal(t, fans.SaturationRulePeakRatio, analyzer.saturationRule)
	assert.Equal(t, 254, maxPwm)
}

func TestCleanUpAndVerifyCurveTop_StillInconsistentAfterTheLastRound_UsesTheFullRange(t *testing.T) {
	// GIVEN: a fan that runs at 2000 RPM from PWM 50 on, measured as rising slowly: every round of measuring again
	// moves maxPwm below the next lower sample
	rpm := func(pwm int) float64 {
		if pwm < 50 {
			return 0
		}
		return 2000
	}
	samples := map[int]float64{0: 0, 49: 0, 50: 1000, 70: 1900, 100: 1900, 130: 1900, 160: 1900, 190: 1900, 255: 2000}

	analyzer, log, maxPwm := verifyCurveTopOf(t, rpm, samples, nil)

	assert.Contains(t, log, "still inconsistent after measuring it again 4 times")
	assert.Equal(t, fans.SaturationRuleFullRange, analyzer.saturationRule)
	assert.Equal(t, 255, maxPwm)
}

// fallingRpm rises from 1000 RPM at PWM 50 to 2000 RPM at PWM 180, and falls to 1820 RPM at PWM 255
func fallingRpm(pwm int) float64 {
	switch {
	case pwm < 50:
		return 0
	case pwm <= 180:
		return 1000 + 1000*float64(pwm-50)/130
	default:
		return 2000 - 180*float64(pwm-180)/75
	}
}

func TestRunInitialization_FanSlowsDownAtHighPwm_UsesTheFullRangeAndSaysWhy(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	fan.rpm = fallingRpm
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	var err error
	log := captureLog(t, func() { _, err = controller.RunInitializationAndRestore(context.Background()) })

	require.NoError(t, err)
	assert.Equal(t, fans.SaturationRuleFullRange, p.analysisInfos["fan"].SaturationRule)
	assert.Contains(t, log, "The fan slows down at high PWM values, using the full range as maxPwm. Set maxPwm in the fan config to limit it")
	// a new analysis gives the same result
	assert.NotContains(t, log, "init' again")
}

func TestIsSlowingDownAtTop(t *testing.T) {
	flatTop := func() (map[int]float64, map[int]bool) {
		samples := sampleGrid(saturatingRpm)
		verified := map[int]bool{}
		for _, pwm := range []int{146, 178, 210, 242, 252, 253, 254, 255} {
			verified[pwm] = true
		}
		return samples, verified
	}

	t.Run("a fan that slows down", func(t *testing.T) {
		samples, verified := flatTop()
		for pwm := range verified {
			samples[pwm] = fallingRpm(pwm)
		}
		assert.True(t, isSlowingDownAtTop(samples, verified))
	})
	t.Run("tach noise on the flat top of a saturating fan", func(t *testing.T) {
		// GIVEN: one fast sample, and the top sample a few percent slower than it
		samples, verified := flatTop()
		samples[146] = 1950
		samples[178] = 2060
		samples[210] = 2010
		samples[242] = 1990
		samples[255] = 1950
		assert.False(t, isSlowingDownAtTop(samples, verified))
	})
	t.Run("only verified samples count", func(t *testing.T) {
		// GIVEN: fast bad readings below the verified range, which the verification didn't measure again
		samples, verified := flatTop()
		samples[82] = 2300
		samples[114] = 2300
		samples[127] = 2300
		assert.False(t, isSlowingDownAtTop(samples, verified))
	})
	t.Run("the top sample has to be verified", func(t *testing.T) {
		samples, verified := flatTop()
		samples[255] = 1500
		delete(verified, 255)
		assert.False(t, isSlowingDownAtTop(samples, verified))
	})
}

// With tach noise, the curve top of a fan that saturates early can rest on a single fast sample (fullRange): the
// analysis must not say that the fan slows down.
func TestRunInitialization_NoisySaturatingFan_DoesntSlowDown(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	fullRange := 0
	for i := 0; i < 200; i++ {
		setUpAnalysisTestConfig(t)
		clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
		fan := newSaturationTestFan(clock)
		// 3% noise on every reading
		fan.rpm = func(pwm int) float64 {
			return saturatingRpm(pwm) * (1 + 0.03*rng.NormFloat64())
		}
		p := newFakePersistence()
		controller := newAnalysisTestController(p, fan, clock)

		var err error
		log := captureLog(t, func() { _, err = controller.RunInitializationAndRestore(context.Background()) })

		require.NoError(t, err)
		if p.analysisInfos["fan"].SaturationRule == fans.SaturationRuleFullRange {
			fullRange++
		}
		require.NotContains(t, log, "slows down", "run %d", i)
	}
	// the runs cover the case
	assert.Positive(t, fullRange)
}

func TestRunInitialization_FanThatDoesntSaturate_IsNotMeasuredAgain(t *testing.T) {
	// GIVEN: a fan whose maxPwm is within curveTopVerificationMinPwmDifference of the top
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newSaturationTestFan(clock)
	fan.rpm = linear400Rpm
	controller := newAnalysisTestController(newFakePersistence(), fan, clock)

	var curve map[int]float64
	var err error
	log := captureLog(t, func() { curve, err = controller.RunInitializationAndRestore(context.Background()) })

	require.NoError(t, err)
	_, maxPwm := fans.ComputePwmBoundariesFromCurveData(curve, fans.MaxPwmValue)
	assert.GreaterOrEqual(t, maxPwm, 255-curveTopVerificationMinPwmDifference)
	assert.NotContains(t, log, "Verifying the top of the RPM curve")
}

// rpmOutlierRatio allows for tach noise: with 98%, the filter drops the fast samples of the noisy flat top except the
// two highest ones, which raises the peak, and maxPwm moves to the top.
func TestRpmCurveMeasurementCleanup_NoisyFlatTop_KeepsTheFastSamples(t *testing.T) {
	// GIVEN: a fan that saturates at PWM 150, every other sample of the flat top 2.5% fast, and the top two
	data := sampleGrid(saturatingRpm)
	for i, pwm := range []int{146, 178, 210, 242, 252, 253, 254, 255} {
		if i%2 == 0 || pwm >= 254 {
			data[pwm] *= 1.025
		}
	}

	// WHEN
	analyzer, _, maxPwm := cleanUpCurve(t, data)

	// THEN
	assert.Empty(t, analyzer.rpmOutliers)
	assert.Less(t, maxPwm, 200)
}
