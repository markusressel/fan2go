package controller

import (
	"context"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The initialization of a fan with neverStop (e.g. a pump) must not set it below its minPwm on its own, unless
// the RPM curve measurement runs anyway (a first analysis of a hwmon or nvidia fan with an RPM sensor), or the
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
				return
			}
			if len(fan.writes) > 0 {
				assert.GreaterOrEqual(t, minOf(fan.writes), neverStopTestMinPwm, "writes: %v", fan.writes)
			}
			// a 1:1 set->get map is assumed and saved, so the next start doesn't need it either
			assert.Len(t, controller.setPwmToGetPwmMap, 256)
			assert.Equal(t, 128, controller.setPwmToGetPwmMap[128])
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
			if tt.fanType != "nvidia" {
				// nvidia fans can't read back their PWM value, they are never swept
				assert.Contains(t, log, "fan2go fan --id fan init")
			}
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

	// THEN the saved map is used, without a warning
	require.NoError(t, err)
	assert.Empty(t, fan.writes)
	assert.NotContains(t, log, "fan init")
	assert.Len(t, controller.setPwmToGetPwmMap, 256)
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

func minOf(values []int) int {
	result := fans.MaxPwmValue + 1
	for _, value := range values {
		result = min(result, value)
	}
	return result
}
