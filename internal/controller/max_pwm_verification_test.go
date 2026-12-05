package controller

import (
	"context"
	"maps"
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
func analyzeMaxPwm(t *testing.T, rpm func(int) float64, garbage garbageReadings) (int, fans.MaxPwmRule) {
	t.Helper()
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
	fan := newAnalysisTestFan(clock)
	fan.rpm = garbage.rpmFunc(clock, rpm)
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	curve, err := controller.RunInitializationAndRestore(context.Background())

	require.NoError(t, err)
	rule := p.analysisInfos["fan"].MaxPwmRule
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
		"saturating, 2030 at 82":         {rpm: saturatingRpm, garbage: map[int]float64{82: 2030}, clean: cleanSaturating},
		"saturating, 2000 at 82":         {rpm: saturatingRpm, garbage: map[int]float64{82: 2000}, clean: cleanSaturating},
		"saturating, 1990 at 82":         {rpm: saturatingRpm, garbage: map[int]float64{82: 1990}, clean: cleanSaturating},
		"saturating, 1990 at 51":         {rpm: saturatingRpm, garbage: map[int]float64{51: 1990}, clean: cleanSaturating},
		"saturating, 1990 at 82 and 114": {rpm: saturatingRpm, garbage: map[int]float64{82: 1990, 114: 1990}, clean: cleanSaturating},
		"linear, 1963 at 127":            {rpm: linear400Rpm, garbage: map[int]float64{127: 1963}, clean: cleanLinear},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			maxPwm, rule := analyzeMaxPwm(t, tt.rpm, garbageReadings{garbage: tt.garbage, visits: 1})
			t.Logf("%s: maxPwm %d (%s)", name, maxPwm, rule)
			assert.GreaterOrEqual(t, maxPwm, tt.clean)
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

	assert.Equal(t, fans.MaxPwmRuleFullRange, analyzer.maxPwmRule)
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

		assert.Equal(t, []int{146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.rpmOutliers, map[int]bool{}))
		assert.Equal(t, []int{146, 178}, curveTopValuesToVerify(data, curve, analyzer.rpmOutliers,
			map[int]bool{210: true, 242: true, 252: true, 253: true, 254: true, 255: true}))
	})
	t.Run("from a lower sample close to the RPM at maxPwm", func(t *testing.T) {
		data := sampleGrid(saturatingRpm)
		data[82] = 1990
		data[114] = 1990
		analyzer, curve, maxPwm := cleanUpCurve(t, maps.Clone(data))
		require.Less(t, maxPwm, 100)

		assert.Equal(t, []int{82, 114, 127, 146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.rpmOutliers, map[int]bool{}))
	})
	t.Run("not the outliers the filter removed", func(t *testing.T) {
		data := sampleGrid(saturatingRpm)
		data[82] = 6000
		analyzer, curve, _ := cleanUpCurve(t, maps.Clone(data))
		require.Equal(t, []int{82}, analyzer.rpmOutliers)

		assert.Equal(t, []int{146, 178, 210, 242, 252, 253, 254, 255}, curveTopValuesToVerify(data, curve, analyzer.rpmOutliers, map[int]bool{}))
	})
	t.Run("the top sample if it is suspect", func(t *testing.T) {
		data := map[int]float64{0: 0, 50: 1000, 150: 2000, 200: 2000, 250: 2000, 255: 10}
		analyzer, curve, _ := cleanUpCurve(t, maps.Clone(data))

		result := curveTopValuesToVerify(data, curve, analyzer.rpmOutliers, map[int]bool{})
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
			fan := &noManualModeFan{newAnalysisTestFan(util.NewFakeClock(time.Unix(1000, 0)))}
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
