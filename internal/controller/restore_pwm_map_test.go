package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	berrors "go.etcd.io/bbolt/errors"
)

// noAccessPersistence fails the test on any database access (all methods of the nil embedded interface panic).
type noAccessPersistence struct {
	persistence.Persistence
}

// fourLevelSetPwmToGetPwmMap is the setPwmToGetPwmMap of a driver with four output levels: every value reads
// back as the next lower multiple of 64.
func fourLevelSetPwmToGetPwmMap() map[int]int {
	result := map[int]int{}
	for i := fans.MinPwmValue; i <= fans.MaxPwmValue; i++ {
		result[i] = i - i%64
	}
	return result
}

// halfPwmMap is a saved pwmMap that maps every target to its half.
func halfPwmMap() []int {
	pwmMap := make([]int, 256)
	for i := range pwmMap {
		pwmMap[i] = i / 2
	}
	return pwmMap
}

// newOnExitSpeedController returns a controller for a fan with onExit.speed 100 (the fan records its writes),
// that loaded the saved maps from p like on start.
func newOnExitSpeedController(t *testing.T, fan *restoreTestFan, p *fakePersistence) *DefaultFanController {
	controller := &DefaultFanController{
		fan:              fan,
		persistence:      p,
		originalFanState: &FanStateSnapshot{ControlMode: ptrTo(fans.ControlModePWM)},
	}
	controller.loadSavedPwmMapsForRestore()
	return controller
}

func newOnExitSpeedFan() *restoreTestFan {
	speed := 100
	return &restoreTestFan{
		MockFan: MockFan{
			ID:                "fan",
			ControlModeConfig: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}},
		},
		features: allFanFeatures,
	}
}

func TestRestoreControlMode_OnExitSpeed_SameValueBeforeAndAfterPwmMapIsComputed(t *testing.T) {
	identity, _ := util.InterpolateLinearlyInt(&map[int]int{0: 0, 255: 255}, 0, 255)
	stepValues := configuration.PwmMapValuesConfig{0: 0, 64: 3, 255: 6}
	setPwmToGetPwmMapValues := configuration.SetPwmToGetPwmMapValuesConfig{0: 0, 64: 64, 128: 128, 192: 192}

	tests := []struct {
		name string
		// setUp configures the fan and the saved data
		setUp func(fan *restoreTestFan, p *fakePersistence)
		// measured is the setPwmToGetPwmMap the controller measured already, before the stop (nil: none yet)
		measured map[int]int
		expected int
	}{
		{
			name: "configured pwmMap",
			setUp: func(fan *restoreTestFan, p *fakePersistence) {
				fan.PwmMap = &configuration.PwmMapConfig{Values: &stepValues}
				p.setPwmToGetPwmMaps[fan.ID] = identity
			},
			expected: 3,
		},
		{
			name: "saved pwmMap",
			setUp: func(fan *restoreTestFan, p *fakePersistence) {
				p.pwmMaps[fan.ID] = halfPwmMap()
				p.setPwmToGetPwmMaps[fan.ID] = identity
			},
			expected: 50,
		},
		{
			name:     "measured setPwmToGetPwmMap, pwmMap not computed yet",
			measured: fourLevelSetPwmToGetPwmMap(),
			expected: 64,
		},
		{
			name: "saved setPwmToGetPwmMap",
			setUp: func(fan *restoreTestFan, p *fakePersistence) {
				p.setPwmToGetPwmMaps[fan.ID] = fourLevelSetPwmToGetPwmMap()
			},
			expected: 64,
		},
		{
			name: "configured setPwmToGetPwmMap",
			setUp: func(fan *restoreTestFan, p *fakePersistence) {
				fan.SetPwmToGetPwmMap = &configuration.SetPwmToGetPwmMapConfig{Values: &setPwmToGetPwmMapValues}
			},
			expected: 64,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restore := func(pwmMapComputed bool) []int {
				// GIVEN: onExit.speed 100, a controller that loaded the saved maps on start
				fan := newOnExitSpeedFan()
				p := newFakePersistence()
				if tt.setUp != nil {
					tt.setUp(fan, p)
				}
				controller := newOnExitSpeedController(t, fan, p)
				controller.setPwmToGetPwmMap = tt.measured
				if pwmMapComputed {
					if tt.measured == nil {
						require.NoError(t, controller.computeFanSpecificMappings(context.Background()))
					} else {
						require.NoError(t, controller.computePwmMap())
						controller.pwmMapComputed = true
					}
					require.True(t, controller.pwmMapComputed)
					// the fan wasn't swept
					require.Empty(t, fan.pwmWrites)
				}

				// WHEN: the controller stops (without database access)
				controller.persistence = noAccessPersistence{}
				controller.restoreControlMode()
				return fan.pwmWrites
			}

			// THEN: the same value is written, whether the controller stops before or after the pwmMap is computed
			before := restore(false)
			after := restore(true)
			assert.Equal(t, []int{tt.expected}, after)
			assert.Equal(t, after, before)
		})
	}
}

func TestRestoreControlMode_OnExitSpeed_FreshAnalysis_UsesSavedPwmMap(t *testing.T) {
	// GIVEN: fan2go fan init analyzes a fan with a saved pwmMap again, and measures another one
	restore := func(pwmMapComputed bool) []int {
		fan := newOnExitSpeedFan()
		p := newFakePersistence()
		p.pwmMaps[fan.ID] = halfPwmMap()
		p.setPwmToGetPwmMaps[fan.ID] = fourLevelSetPwmToGetPwmMap()
		controller := newOnExitSpeedController(t, fan, p)
		controller.freshAnalysis = true
		if pwmMapComputed {
			// measured during the analysis (not saved, unless the analysis succeeds)
			controller.setPwmToGetPwmMap = fourLevelSetPwmToGetPwmMap()
			require.NoError(t, controller.computePwmMap())
			controller.pwmMapComputed = true
			require.Equal(t, 64, controller.pwmMapping[100])
		}

		// WHEN: the analysis is interrupted
		controller.persistence = noAccessPersistence{}
		controller.restoreControlMode()
		return fan.pwmWrites
	}

	// THEN: the saved pwmMap is used before and after the new one is computed, like on the next start
	assert.Equal(t, []int{50}, restore(false))
	assert.Equal(t, []int{50}, restore(true))
}

func TestRestoreControlMode_OnExitSpeed_PwmMapUnknown_WritesMaxSpeed(t *testing.T) {
	// GIVEN: the controller stops while it measures the setPwmToGetPwmMap of a fan that was never analyzed,
	// so neither the pwmMap nor the setPwmToGetPwmMap is known
	fan := newOnExitSpeedFan()
	controller := newOnExitSpeedController(t, fan, newFakePersistence())

	// WHEN
	controller.persistence = noAccessPersistence{}
	controller.restoreControlMode()

	// THEN: full speed is written: it is never lower than 100 mapped through the pwmMap that is measured
	// later, nor than 100 written as is
	assert.Equal(t, []int{fans.MaxPwmValue}, fan.pwmWrites)
}

func TestRestoreControlMode_OnExitSpeed_DatabaseLocked_NoDatabaseAccessOnExit(t *testing.T) {
	for _, setControlModeFails := range []bool{false, true} {
		name := "control mode written"
		if setControlModeFails {
			name = "control mode write fails"
		}
		t.Run(name, func(t *testing.T) {
			// GIVEN: the database is locked when the controller starts, a pwmMap is saved
			fan := newOnExitSpeedFan()
			if setControlModeFails {
				fan.setControlModeErr = errors.New("write rejected")
			}
			p := newFakePersistence()
			p.pwmMaps[fan.ID] = halfPwmMap()
			p.loadSavedPwmMapsErrors = []error{berrors.ErrTimeout}
			controller := &DefaultFanController{fan: fan, persistence: p}
			require.NoError(t, controller.storeInitialFanState())
			require.Equal(t, 1, p.savedPwmMapsLoads)
			require.ErrorIs(t, controller.savedPwmMapsErr, berrors.ErrTimeout)
			controller.originalFanState = &FanStateSnapshot{ControlMode: ptrTo(fans.ControlModePWM)}

			// WHEN: the controller stops before the pwmMap is computed
			controller.persistence = noAccessPersistence{}
			controller.restoreControlMode()

			// THEN: no database access on exit, full speed (once, also for the fallback)
			assert.Equal(t, []int{fans.MaxPwmValue}, fan.pwmWrites)
		})
	}
}

func TestLoadRestorePwmMap(t *testing.T) {
	// GIVEN: a fan without a running controller, with a saved pwmMap
	fan := newOnExitSpeedFan()
	p := newFakePersistence()
	p.pwmMaps[fan.ID] = halfPwmMap()

	// WHEN
	pwmMap, source, err := LoadRestorePwmMap(p, fan)

	// THEN
	require.NoError(t, err)
	require.NotNil(t, pwmMap)
	assert.Equal(t, 50, pwmMap[100])
	assert.Equal(t, "saved pwmMap", source)

	// GIVEN: the database is locked
	p.loadSavedPwmMapsErrors = []error{berrors.ErrTimeout}

	// WHEN
	pwmMap, _, err = LoadRestorePwmMap(p, fan)

	// THEN: the error, and no pwmMap (the fan has PWM readback, so it would be measured)
	assert.ErrorIs(t, err, berrors.ErrTimeout)
	assert.Nil(t, pwmMap)
}

// panicOnAttachFan is an initTestFan whose AttachFanRpmCurveData panics: after the pwmMap was computed.
type panicOnAttachFan struct {
	*initTestFan
}

func (fan *panicOnAttachFan) AttachFanRpmCurveData(curveData *map[int]float64) error {
	panic("AttachFanRpmCurveData exploded")
}

func TestRunInitializationAndRestore_PanicAfterPwmMapComputed_UsesSavedPwmMap(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: a fan with onExit.speed 100 and a saved pwmMap; the new analysis measures the identity
	speed := 100
	fan := &panicOnAttachFan{initTestFan: newInitTestFan("fan", &writeLog{})}
	fan.ControlModeConfig = &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}
	p := newFakePersistence()
	p.pwmMaps["fan"] = halfPwmMap()
	controller := newInitTestController(p, fan)

	// WHEN: fan2go fan init panics after the new pwmMap was computed
	_, err := controller.RunInitializationAndRestore(context.Background())

	// THEN: the restore used the saved pwmMap (the interrupted analysis isn't saved), not the new one
	require.ErrorContains(t, err, "AttachFanRpmCurveData exploded")
	require.True(t, controller.pwmMapComputed)
	require.Equal(t, 100, controller.pwmMapping[100])
	pwm, _ := fan.GetPwm()
	assert.Equal(t, 50, pwm)
	assert.Equal(t, halfPwmMap(), p.pwmMaps["fan"])
	assert.False(t, controller.freshAnalysis)
}

func TestRestoreControlMode_OnExitSpeed_KnownQuirksChanged_KeptMapsAreUsed(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: saved maps that were measured with a known hardware quirks entry that doesn't apply anymore
	speed := 100
	fan := newQuirkInitTestFan(&writeLog{}, nil)
	fan.ControlModeConfig = &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}
	p := newFakePersistence()
	p.rpmData["fan"] = map[int]float64{0: 0, 255: 1000}
	p.setPwmToGetPwmMaps["fan"] = fourLevelSetPwmToGetPwmMap()
	p.pwmMaps["fan"] = halfPwmMap()
	p.analysisInfos["fan"] = persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}
	controller := newInitTestController(p, fan)
	controller.loadSavedPwmMapsForRestore()
	require.NotNil(t, controller.savedPwmMaps.PwmMap)

	// WHEN: the saved data is usable, so it is kept, and the controller stops before it computed the pwmMap
	require.NoError(t, controller.checkKnownQuirksOfSavedAnalysisData())
	require.Equal(t, halfPwmMap(), p.pwmMaps["fan"])
	controller.originalFanState = &FanStateSnapshot{ControlMode: ptrTo(fans.ControlModePWM)}
	controller.persistence = noAccessPersistence{}
	controller.restoreControlMode()

	// THEN: the kept pwmMap is used, like the next start will
	pwm, _ := fan.GetPwm()
	assert.Equal(t, 50, pwm)
}

func TestRestoreControlMode_OnExitSpeed_KnownQuirksChanged_DoesNotUseDeletedMaps(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: saved maps that were measured with a known hardware quirks entry that doesn't apply anymore, without a
	// usable RPM curve (the fan has an RPM sensor now), so they are deleted and the fan is analyzed again
	speed := 100
	fan := &rpmSensorQuirkTestFan{newQuirkInitTestFan(&writeLog{}, nil)}
	fan.ControlModeConfig = &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}
	p := newFakePersistence()
	p.rpmData["fan"] = map[int]float64{}
	p.setPwmToGetPwmMaps["fan"] = fourLevelSetPwmToGetPwmMap()
	p.pwmMaps["fan"] = halfPwmMap()
	p.analysisInfos["fan"] = persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}
	controller := newInitTestController(p, fan)
	controller.loadSavedPwmMapsForRestore()
	require.NotNil(t, controller.savedPwmMaps.PwmMap)

	// WHEN: the saved maps are deleted, and the controller stops before it measured new ones
	require.NoError(t, controller.checkKnownQuirksOfSavedAnalysisData())
	require.NotContains(t, p.pwmMaps, "fan")
	controller.originalFanState = &FanStateSnapshot{ControlMode: ptrTo(fans.ControlModePWM)}
	controller.persistence = noAccessPersistence{}
	controller.restoreControlMode()

	// THEN: the deleted maps aren't used, the pwmMap is unknown: full speed
	pwm, _ := fan.GetPwm()
	assert.Equal(t, fans.MaxPwmValue, pwm)
}

func TestResolveRestorePwmMap_NilFan(t *testing.T) {
	pwmMap, source := ResolveRestorePwmMap(nil, persistence.SavedPwmMaps{PwmMap: halfPwmMap()}, nil, false)
	assert.Nil(t, pwmMap)
	assert.Empty(t, source)

	// no database access either
	pwmMap, source, err := LoadRestorePwmMap(noAccessPersistence{}, nil)
	assert.Nil(t, pwmMap)
	assert.Empty(t, source)
	assert.NoError(t, err)
}
