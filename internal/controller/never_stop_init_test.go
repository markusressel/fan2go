package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The initialization of a fan with neverStop (e.g. a pump) must not set it below its minPwm on its own, unless
// the RPM curve measurement runs anyway (an analysis of a hwmon or nvidia fan with an RPM sensor), or the
// user runs `fan2go fan init`.

const neverStopTestMinPwm = 60

// typedTestFan is an analysisTestFan of the given type (hwmon, nvidia, file or cmd), like the real ones: nvidia
// fans can't read back their PWM value, and file and cmd fans have the fixed linear curve.
type typedTestFan struct {
	*analysisTestFan
	fanType string
}

func newTypedTestFan(clock util.Clock, fanType string, rpmSensor bool, neverStop bool) *typedTestFan {
	fan := newAnalysisTestFan(clock)
	fan.noRpmSensor = !rpmSensor
	fan.shouldNeverStop = neverStop
	fan.MinPWM = neverStopTestMinPwm
	return &typedTestFan{analysisTestFan: fan, fanType: fanType}
}

func (fan *typedTestFan) GetConfig() configuration.FanConfig {
	config := fan.analysisTestFan.GetConfig()
	config.HwMon = nil
	switch fan.fanType {
	case "hwmon":
		config.HwMon = &configuration.HwMonFanConfig{}
	case "nvidia":
		config.Nvidia = &configuration.NvidiaFanConfig{}
	case "file":
		config.File = &configuration.FileFanConfig{Path: "unused"}
	case "cmd":
		config.Cmd = &configuration.CmdFanConfig{}
	}
	return config
}

func (fan *typedTestFan) Supports(feature fans.FeatureFlag) bool {
	if feature == fans.FeaturePwmSensor && fan.fanType == "nvidia" {
		return false
	}
	return fan.analysisTestFan.Supports(feature)
}

func (fan *typedTestFan) GetFanRpmCurveData() *map[int]float64 {
	if fan.fanType == "file" || fan.fanType == "cmd" {
		curve, _ := util.InterpolateLinearly(&map[int]float64{0: 0, 255: 255}, 0, 255)
		return &curve
	}
	return fan.analysisTestFan.GetFanRpmCurveData()
}

func (fan *typedTestFan) AttachFanRpmCurveData(curveData *map[int]float64) error {
	if fan.fanType == "file" || fan.fanType == "cmd" {
		// not supported, like the real ones
		return nil
	}
	return fan.analysisTestFan.AttachFanRpmCurveData(curveData)
}

// initializeLikeRun runs the initialization steps of Run: runInitializationIfNeeded, AttachFanRpmCurveData and
// computeFanSpecificMappings.
func initializeLikeRun(controller *DefaultFanController) error {
	curveData, err := controller.runInitializationIfNeeded(context.Background())
	if err != nil {
		return err
	}
	if err := controller.fan.AttachFanRpmCurveData(&curveData); err != nil {
		return err
	}
	return controller.computeFanSpecificMappings(context.Background())
}

func TestRun_NeverStop_FirstStart_DoesNotStopTheFan(t *testing.T) {
	tests := []struct {
		fanType   string
		rpmSensor bool
		// the RPM curve measurement runs, which stops the fan anyway
		analyzed bool
	}{
		{"hwmon", false, false},
		{"hwmon", true, true},
		{"nvidia", false, false},
		{"nvidia", true, true},
		{"file", false, false},
		{"file", true, false},
		{"cmd", false, false},
		{"cmd", true, false},
	}
	for _, tt := range tests {
		name := tt.fanType + " without RPM sensor"
		if tt.rpmSensor {
			name = tt.fanType + " with RPM sensor"
		}
		t.Run(name, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

			// GIVEN: a fan with neverStop that fan2go starts for the first time (nothing saved)
			fan := newTypedTestFan(clock, tt.fanType, tt.rpmSensor, true)
			p := newFakePersistence()
			controller := newAnalysisTestController(p, fan, clock)

			// WHEN
			var err error
			log := captureLog(t, func() {
				err = initializeLikeRun(controller)
			})

			// THEN
			require.NoError(t, err)
			if tt.analyzed {
				assert.NotEmpty(t, p.rpmData["fan"])
				assert.Less(t, minOf(fan.writes), neverStopTestMinPwm)
				// the set->get map is measured as a part of the analysis (nvidia fans can't read back their PWM
				// value, they are never swept), not assumed
				assert.Equal(t, tt.fanType == "hwmon", containsSetPwmToGetPwmMapSweep(fan.writes), "writes: %v", fan.writes)
				assert.False(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
				assert.NotContains(t, log, "doesn't sweep it")
				return
			}
			if len(fan.writes) > 0 {
				assert.GreaterOrEqual(t, minOf(fan.writes), neverStopTestMinPwm, "writes: %v", fan.writes)
			}
			// a 1:1 set->get map is assumed and saved, so the next start doesn't need it either
			assert.Len(t, controller.setPwmToGetPwmMap, 256)
			assert.Equal(t, 128, controller.setPwmToGetPwmMap[128])
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
			if tt.fanType == "nvidia" {
				// nvidia fans can't read back their PWM value: the map can't be measured, it isn't marked
				assert.False(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
				return
			}
			assert.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
			assert.Equal(t, 1, strings.Count(log, "fan2go fan --id fan init"), log)
		})
	}
}

func TestRun_NeverStop_AssumedSetPwmToGetPwmMap_NextStartUsesIt(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

	// GIVEN: a cmd fan with neverStop that was started once
	p := newFakePersistence()
	fan := newTypedTestFan(clock, "cmd", false, true)
	require.NoError(t, initializeLikeRun(newAnalysisTestController(p, fan, clock)))

	// WHEN it is started again
	fan = newTypedTestFan(clock, "cmd", false, true)
	controller := newAnalysisTestController(p, fan, clock)
	var err error
	log := captureLog(t, func() {
		err = initializeLikeRun(controller)
	})

	// THEN the saved map is used, with the warning again
	require.NoError(t, err)
	assert.Empty(t, fan.writes)
	assert.Equal(t, 1, strings.Count(log, "fan2go fan --id fan init"), log)
	assert.Len(t, controller.setPwmToGetPwmMap, 256)
	assert.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
}

func TestRun_AssumedSetPwmToGetPwmMap_NeverStopRemoved_MeasuresIt(t *testing.T) {
	for _, fanType := range []string{"hwmon", "file", "cmd"} {
		t.Run(fanType, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

			// GIVEN: a fan without an RPM sensor that got an assumed set->get map, because it had neverStop
			p := newFakePersistence()
			require.NoError(t, initializeLikeRun(newAnalysisTestController(p, newTypedTestFan(clock, fanType, false, true), clock)))
			require.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)

			// WHEN it is started without neverStop
			fan := newTypedTestFan(clock, fanType, false, false)
			require.NoError(t, initializeLikeRun(newAnalysisTestController(p, fan, clock)))

			// THEN its set->get map is measured, like for every fan without neverStop, and it isn't marked anymore
			assert.True(t, containsSetPwmToGetPwmMapSweep(fan.writes), "writes: %v", fan.writes)
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
			assert.False(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
		})
	}
}

func TestRun_AssumedSetPwmToGetPwmMap_RpmSensorAppears_AnalysisMeasuresIt(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

	// GIVEN: a hwmon fan with neverStop that got an assumed set->get map, because it had no RPM sensor
	p := newFakePersistence()
	require.NoError(t, initializeLikeRun(newAnalysisTestController(p, newTypedTestFan(clock, "hwmon", false, true), clock)))
	require.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)

	// WHEN it has an RPM sensor (e.g. the driver was loaded late), so it is analyzed
	fan := newTypedTestFan(clock, "hwmon", true, true)
	require.NoError(t, initializeLikeRun(newAnalysisTestController(p, fan, clock)))

	// THEN the analysis measures the set->get map too, instead of using the assumed one as if it was measured
	assert.NotEmpty(t, p.rpmData["fan"])
	assert.True(t, containsSetPwmToGetPwmMapSweep(fan.writes), "writes: %v", fan.writes)
	assert.False(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
}

func TestRunInitializationAndRestore_AssumedSetPwmToGetPwmMap_IsReplaced(t *testing.T) {
	for _, fanType := range []string{"hwmon", "file", "cmd"} {
		t.Run(fanType, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

			// GIVEN: a fan with neverStop that got an assumed set->get map
			p := newFakePersistence()
			require.NoError(t, initializeLikeRun(newAnalysisTestController(p, newTypedTestFan(clock, fanType, false, true), clock)))
			require.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)

			// WHEN the user runs `fan2go fan init`
			fan := newTypedTestFan(clock, fanType, false, true)
			controller := newAnalysisTestController(p, fan, clock)
			_, err := controller.RunInitializationAndRestore(context.Background())
			require.NoError(t, err)

			// THEN the measured map replaces it, and the next start uses it without the warning
			assert.True(t, containsSetPwmToGetPwmMapSweep(fan.writes), "writes: %v", fan.writes)
			assert.False(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
			fan = newTypedTestFan(clock, fanType, false, true)
			log := captureLog(t, func() {
				err = initializeLikeRun(newAnalysisTestController(p, fan, clock))
			})
			require.NoError(t, err)
			assert.Empty(t, fan.writes)
			assert.NotContains(t, log, "fan init")
		})
	}
}

func TestRun_SavedSetPwmToGetPwmMapWithoutMarker_CountsAsMeasured(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

	// GIVEN: a cmd fan without neverStop whose set->get map was saved by an older version (no analysis info)
	p := newFakePersistence()
	p.setPwmToGetPwmMaps["fan"] = map[int]int{0: 0, 255: 255}
	fan := newTypedTestFan(clock, "cmd", false, false)

	// WHEN
	require.NoError(t, initializeLikeRun(newAnalysisTestController(p, fan, clock)))

	// THEN it is used, the fan isn't swept, and no analysis info is made up
	assert.Empty(t, fan.writes)
	assert.NotContains(t, p.analysisInfos, "fan")
}

func TestRun_WithoutNeverStop_FirstStart_SweepsTheFan(t *testing.T) {
	for _, fanType := range []string{"hwmon", "file", "cmd"} {
		t.Run(fanType, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

			// GIVEN: a fan without neverStop, without an RPM sensor, that can read back its PWM value
			fan := newTypedTestFan(clock, fanType, false, false)
			p := newFakePersistence()
			controller := newAnalysisTestController(p, fan, clock)

			// WHEN
			require.NoError(t, initializeLikeRun(controller))

			// THEN its set->get map is measured with a sweep, as before
			assert.Contains(t, fan.writes, 0)
			assert.Contains(t, fan.writes, 255)
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
		})
	}
}

func TestRunInitializationAndRestore_NeverStop_SweepsTheFan(t *testing.T) {
	for _, fanType := range []string{"hwmon", "file", "cmd"} {
		t.Run(fanType, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

			// GIVEN: a fan with neverStop, without an RPM sensor
			fan := newTypedTestFan(clock, fanType, false, true)
			p := newFakePersistence()
			controller := newAnalysisTestController(p, fan, clock)

			// WHEN the user runs `fan2go fan init`, which is attended
			_, err := controller.RunInitializationAndRestore(context.Background())

			// THEN its set->get map is measured with a sweep
			require.NoError(t, err)
			assert.Contains(t, fan.writes, 0)
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
		})
	}
}

// pwmMapFloorTestFan is a hwmon typedTestFan with a configured setPwmToGetPwmMap and a pwmMap whose lowest value is
// neverStopTestMinPwm.
type pwmMapFloorTestFan struct {
	*typedTestFan
}

func (fan *pwmMapFloorTestFan) GetConfig() configuration.FanConfig {
	config := fan.typedTestFan.GetConfig()
	config.SetPwmToGetPwmMap = &configuration.SetPwmToGetPwmMapConfig{Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{}}
	config.PwmMap = &configuration.PwmMapConfig{Linear: &configuration.PwmMapLinearConfig{0: neverStopTestMinPwm, 255: 255}}
	return config
}

func TestRun_NeverStop_ConfiguredPwmMapFloor_AnalysisKeepsTheFanRunning(t *testing.T) {
	setUpAnalysisTestConfig(t)
	clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))

	// GIVEN: a hwmon fan with neverStop and an RPM sensor, with a configured set->get map and a pwmMap whose lowest
	// value keeps it spinning (the way to avoid the stop that docs/how-it-works.md describes)
	fan := &pwmMapFloorTestFan{newTypedTestFan(clock, "hwmon", true, true)}
	p := newFakePersistence()
	controller := newAnalysisTestController(p, fan, clock)

	// WHEN it is analyzed
	require.NoError(t, initializeLikeRun(controller))

	// THEN the RPM curve is measured, but nothing below the lowest value of the pwmMap is written
	assert.NotEmpty(t, p.rpmData["fan"])
	assert.NotEmpty(t, fan.writes)
	assert.GreaterOrEqual(t, minOf(fan.writes), neverStopTestMinPwm, "writes: %v", fan.writes)
}

// containsSetPwmToGetPwmMapSweep returns true if the writes contain the setPwmToGetPwmMap sweep: every value from 0
// to 255, in a row.
func containsSetPwmToGetPwmMapSweep(writes []int) bool {
	for i := 0; i+fans.MaxPwmValue < len(writes); i++ {
		sweep := true
		for value := fans.MinPwmValue; value <= fans.MaxPwmValue && sweep; value++ {
			sweep = writes[i+value] == value
		}
		if sweep {
			return true
		}
	}
	return false
}

func minOf(values []int) int {
	result := fans.MaxPwmValue + 1
	for _, value := range values {
		result = min(result, value)
	}
	return result
}
