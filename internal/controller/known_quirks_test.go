package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/quirks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testQuirk is a known hardware quirks entry with a readback formula of 4 output levels and a hint.
var testQuirk = &quirks.Entry{
	ID:          "testdevice",
	Version:     2,
	Description: "Test device",
	Readback:    func(set int) int { return (set >> 6) * 85 },
	Hint:        "load the test driver with control=1",
}

// quirkInitTestFan is an initTestFan with a known hardware quirks entry.
type quirkInitTestFan struct {
	*initTestFan
	entry *quirks.Entry
	// rpmSensor makes the fan report an RPM sensor (initTestFan has none)
	rpmSensor bool
}

func (fan *quirkInitTestFan) Supports(feature fans.FeatureFlag) bool {
	if feature == fans.FeatureRpmSensor {
		return fan.rpmSensor
	}
	return fan.initTestFan.Supports(feature)
}

func (fan *quirkInitTestFan) KnownQuirks() *quirks.Entry {
	return fan.entry
}

func newQuirkInitTestFan(log *writeLog, entry *quirks.Entry) *quirkInitTestFan {
	return &quirkInitTestFan{initTestFan: newInitTestFan("fan", log), entry: entry}
}

func TestComputeSetPwmToGetPwmMap_KnownReadbackFormula_DoesNotSweep(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	controller := newInitTestController(p, fan)

	// WHEN
	err := controller.computeSetPwmToGetPwmMap(context.Background())

	// THEN: the map is the formula, nothing is written to the fan or saved in the database
	require.NoError(t, err)
	assert.Empty(t, log.get())
	assert.Len(t, controller.setPwmToGetPwmMap, 256)
	assert.Equal(t, 0, controller.setPwmToGetPwmMap[63])
	assert.Equal(t, 85, controller.setPwmToGetPwmMap[64])
	assert.Equal(t, 255, controller.setPwmToGetPwmMap[255])
	assert.Empty(t, p.setPwmToGetPwmMaps)
}

func TestComputeSetPwmToGetPwmMap_KnownReadbackFormula_ExplicitConfigWins(t *testing.T) {
	tests := []struct {
		name              string
		setPwmToGetPwmMap *configuration.SetPwmToGetPwmMapConfig
		assumeIdentity    bool
		expectSweep       bool
		expectedAt64      int
	}{
		{"identity", &configuration.SetPwmToGetPwmMapConfig{Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{}}, false, false, 64},
		{"linear", &configuration.SetPwmToGetPwmMapConfig{Linear: &configuration.SetPwmToGetPwmMapLinearConfig{0: 0, 255: 255}}, false, false, 64},
		// autodetect is the same as no setPwmToGetPwmMap: the formula is used
		{"explicit autodetect", &configuration.SetPwmToGetPwmMapConfig{Autodetect: &configuration.SetPwmToGetPwmMapAutodetectConfig{}}, false, false, 85},
		{"--assume-pwm-map-identity", nil, true, false, 64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer setUpInitTestConfig(true)()

			// GIVEN: the fan reports every written value (MockFan), unlike the formula
			log := &writeLog{}
			fan := newQuirkInitTestFan(log, testQuirk)
			fan.SetPwmToGetPwmMap = tt.setPwmToGetPwmMap
			p := newFakePersistence()
			controller := newInitTestController(p, fan)
			controller.assumePwmMapIdentity = tt.assumeIdentity

			// WHEN
			err := controller.computeSetPwmToGetPwmMap(context.Background())

			// THEN
			require.NoError(t, err)
			assert.Equal(t, tt.expectSweep, len(log.get()) > 0)
			assert.Equal(t, tt.expectedAt64, controller.setPwmToGetPwmMap[64])
		})
	}
}

func TestTakeManualControl_KnownQuirksHint_IsAddedToTheError(t *testing.T) {
	// GIVEN
	fan := &hintTestFan{restoreTestFan: newManualModeRejectingFan(fans.ControlModeAutomatic)}

	// WHEN
	err := takeManualControl(fan)

	// THEN
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pwm (1)")
	assert.Contains(t, err.Error(), "known hardware quirk 'testdevice': load the test driver with control=1")
}

func TestTakeManualControl_NoKnownQuirks_NoHint(t *testing.T) {
	err := takeManualControl(newManualModeRejectingFan(fans.ControlModeAutomatic))

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "known hardware quirk")
}

// hintTestFan is a restoreTestFan with the testQuirk entry.
type hintTestFan struct {
	*restoreTestFan
}

func (fan *hintTestFan) KnownQuirks() *quirks.Entry {
	return testQuirk
}

func TestRunInitializationIfNeeded_KnownQuirksChanged_KeepsData(t *testing.T) {
	tests := []struct {
		name      string
		entry     *quirks.Entry
		savedInfo *persistence.FanAnalysisInfo
	}{
		{"data from before the entry existed (no analysis info)", testQuirk, nil},
		{"older version of the entry", testQuirk, &persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 1}},
		{"other entry", testQuirk, &persistence.FanAnalysisInfo{Quirk: "other", QuirkVersion: 2}},
		{"entry added", testQuirk, &persistence.FanAnalysisInfo{}},
		{"entry removed or disabled, saved set->get map", nil, &persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}},
		{"entry without readback formula, data from before", &quirks.Entry{ID: "hintonly", Version: 1, Hint: "x"}, nil},
		{"same entry and version", testQuirk, &persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}},
		{"no entry, data from before", nil, nil},
	}
	for _, tt := range tests {
		for _, neverStop := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, neverStop: %v", tt.name, neverStop), func(t *testing.T) {
				defer setUpInitTestConfig(true)()

				// GIVEN: saved analysis data
				log := &writeLog{}
				fan := newQuirkInitTestFan(log, tt.entry)
				fan.shouldNeverStop = neverStop
				p := newFakePersistence()
				savedCurve := map[int]float64{0: 0, 255: 1000}
				p.rpmData["fan"] = savedCurve
				p.setPwmToGetPwmMaps["fan"] = map[int]int{0: 0, 255: 255}
				p.pwmMaps["fan"] = make([]int, 256)
				if tt.savedInfo != nil {
					p.analysisInfos["fan"] = *tt.savedInfo
				}
				controller := newInitTestController(p, fan)

				// WHEN
				curveData, err := controller.runInitializationIfNeeded(context.Background())

				// THEN: the fan isn't analyzed (the analysis stops it), the saved data is used and kept as it is
				require.NoError(t, err)
				assert.Empty(t, log.get())
				assert.Equal(t, savedCurve, curveData)
				assert.Equal(t, savedCurve, p.rpmData["fan"])
				assert.Equal(t, map[int]int{0: 0, 255: 255}, p.setPwmToGetPwmMaps["fan"])
				assert.Equal(t, make([]int, 256), p.pwmMaps["fan"])
				if tt.savedInfo == nil {
					assert.NotContains(t, p.analysisInfos, "fan", "expected no analysis info to be made up")
				} else {
					assert.Equal(t, *tt.savedInfo, p.analysisInfos["fan"])
				}
				// the set->get map is saved: no sweep
				assert.False(t, controller.initializeSequentially)
			})
		}
	}
}

// newEntryRemovedController returns a controller of a fan whose analysis data was measured with the readback formula
// of an entry that doesn't apply anymore, so no set->get map is saved: computeFanSpecificMappings has to sweep.
func newEntryRemovedController(id string, log *writeLog, p *fakePersistence, neverStop bool) *DefaultFanController {
	return newEntryRemovedControllerWithRpmSensor(id, log, p, neverStop, false)
}

// newEntryRemovedControllerWithRpmSensor is newEntryRemovedController for a fan with or without an RPM sensor.
func newEntryRemovedControllerWithRpmSensor(id string, log *writeLog, p *fakePersistence, neverStop bool, rpmSensor bool) *DefaultFanController {
	fan := &quirkInitTestFan{initTestFan: newInitTestFan(id, log), rpmSensor: rpmSensor}
	fan.shouldNeverStop = neverStop
	p.rpmData[id] = map[int]float64{0: 0, 255: 1000}
	identity := make([]int, 256)
	for i := range identity {
		identity[i] = i
	}
	p.pwmMaps[id] = identity
	p.analysisInfos[id] = persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}
	return newInitTestController(p, fan)
}

// initializeAsync runs runInitializationIfNeeded and computeFanSpecificMappings, like Run, in a goroutine.
func initializeAsync(ctx context.Context, controller *DefaultFanController) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := controller.runInitializationIfNeeded(ctx)
		if err == nil {
			err = controller.computeFanSpecificMappings(ctx)
		}
		done <- err
	}()
	return done
}

func awaitWaiting(t *testing.T, waiting <-chan string, fanId string) {
	t.Helper()
	select {
	case id := <-waiting:
		assert.Equal(t, fanId, id)
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for fan %s to wait for the initialization lock", fanId)
	}
}

func TestRun_KnownQuirksEntryRemoved_NeverStop_DoesNotSweep(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: a fan with neverStop (e.g. a pump) and an RPM sensor whose entry doesn't apply anymore, and no saved
	// set->get map
	log := &writeLog{}
	p := newFakePersistence()
	controller := newEntryRemovedControllerWithRpmSensor("fan", log, p, true, true)
	controller.startupSensorWarmup = 0

	// WHEN
	err := awaitError(t, func() <-chan error {
		done := make(chan error, 1)
		go func() { done <- controller.Run(context.Background()) }()
		return done
	}())

	// THEN: the controller stops before it writes anything, and the saved data is kept
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fan2go fan --id fan init")
	assert.Contains(t, err.Error(), "setPwmToGetPwmMap: identity")
	assert.Empty(t, log.get())
	assert.Equal(t, map[int]float64{0: 0, 255: 1000}, p.rpmData["fan"])
	assert.Equal(t, persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2}, p.analysisInfos["fan"])
}

func TestRunInitializationIfNeeded_KnownQuirksEntryRemoved_NeverStop_ConfiguredMap(t *testing.T) {
	tests := []struct {
		name   string
		config configuration.SetPwmToGetPwmMapConfig
	}{
		{"identity", configuration.SetPwmToGetPwmMapConfig{Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{}}},
		{"values", configuration.SetPwmToGetPwmMapConfig{Values: &configuration.SetPwmToGetPwmMapValuesConfig{0: 0, 255: 255}}},
		{"linear", configuration.SetPwmToGetPwmMapConfig{Linear: &configuration.SetPwmToGetPwmMapLinearConfig{0: 0, 255: 255}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer setUpInitTestConfig(true)()

			// GIVEN: a fan with neverStop whose entry doesn't apply anymore, no saved set->get map, but one in the
			// config (the way out that the error recommends)
			log := &writeLog{}
			p := newFakePersistence()
			controller := newEntryRemovedController("fan", log, p, true)
			controller.fan.(*quirkInitTestFan).SetPwmToGetPwmMap = &tt.config

			// WHEN
			err := awaitError(t, initializeAsync(context.Background(), controller))

			// THEN: the configured map is used, nothing is written to the fan, and the saved data is kept
			require.NoError(t, err)
			assert.Empty(t, log.get())
			assert.Len(t, controller.setPwmToGetPwmMap, 256)
			assert.False(t, controller.initializeSequentially)
			assert.NotContains(t, p.setPwmToGetPwmMaps, "fan")
			assert.Equal(t, map[int]float64{0: 0, 255: 1000}, p.rpmData["fan"])
			assert.Equal(t, 128, p.pwmMaps["fan"][128])
		})
	}
}

func TestRun_NeverStop_SavedDataWithoutSetPwmToGetPwmMap_DoesNotSweep(t *testing.T) {
	tests := []struct {
		name      string
		loadError error
	}{
		{"missing", nil},
		{"corrupt", persistence.ErrCorruptData},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer setUpInitTestConfig(true)()

			// GIVEN: a fan with neverStop and an RPM sensor and no known hardware quirks entry, with a saved RPM
			// curve and pwm map, but without a usable saved set->get map
			log := &writeLog{}
			p := newFakePersistence()
			controller := newEntryRemovedControllerWithRpmSensor("fan", log, p, true, true)
			p.analysisInfos["fan"] = persistence.FanAnalysisInfo{}
			if tt.loadError != nil {
				p.loadSetPwmToGetPwmMapErrors = []error{tt.loadError}
			}
			controller.startupSensorWarmup = 0

			// WHEN
			done := make(chan error, 1)
			go func() { done <- controller.Run(context.Background()) }()
			err := awaitError(t, done)

			// THEN: the controller stops before it writes anything, and the saved data is kept
			require.Error(t, err)
			assert.Contains(t, err.Error(), "fan2go fan --id fan init")
			assert.Contains(t, err.Error(), "setPwmToGetPwmMap: identity")
			assert.Empty(t, log.get())
			assert.Equal(t, map[int]float64{0: 0, 255: 1000}, p.rpmData["fan"])
		})
	}
}

func TestRun_NeverStop_WithoutRpmSensor_SavedDataWithoutSetPwmToGetPwmMap_AssumesIt(t *testing.T) {
	tests := []struct {
		name string
		// the entry whose readback formula the saved data was measured with doesn't apply anymore
		entryRemoved bool
		loadError    error
	}{
		{"missing", false, nil},
		{"corrupt", false, persistence.ErrCorruptData},
		{"known hardware quirks entry removed", true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer setUpInitTestConfig(true)()

			// GIVEN: a fan with neverStop, without an RPM sensor, with saved analysis data, but without a usable
			// saved set->get map
			log := &writeLog{}
			p := newFakePersistence()
			controller := newEntryRemovedController("fan", log, p, true)
			if !tt.entryRemoved {
				p.analysisInfos["fan"] = persistence.FanAnalysisInfo{}
			}
			if tt.loadError != nil {
				p.loadSetPwmToGetPwmMapErrors = []error{tt.loadError}
			}

			// WHEN
			var err error
			output := captureLog(t, func() {
				err = awaitError(t, initializeAsync(context.Background(), controller))
			})

			// THEN: like on its first start, the fan isn't swept: a 1:1 set->get map is assumed, saved and marked,
			// and the controller doesn't stop
			require.NoError(t, err)
			assert.Empty(t, log.get())
			assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
			assert.Equal(t, 128, p.setPwmToGetPwmMaps["fan"][128])
			assert.True(t, p.analysisInfos["fan"].AssumedSetPwmToGetPwmMap)
			assert.False(t, controller.initializeSequentially)
			assert.Contains(t, output, "fan2go fan --id fan init")
		})
	}
}

func TestRunInitializationIfNeeded_NeverStop_NoSavedData_WithoutRpmSensor_IsNotSwept(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: a fan with neverStop, without an RPM sensor and a known hardware quirks entry, without any saved data
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, nil)
	fan.shouldNeverStop = true
	p := newFakePersistence()
	controller := newInitTestController(p, fan)

	// WHEN
	err := awaitError(t, initializeAsync(context.Background(), controller))

	// THEN: the first analysis (only the sweep, without an RPM sensor) doesn't sweep the fan, it assumes and
	// saves a 1:1 set->get map
	require.NoError(t, err)
	assert.Empty(t, log.get())
	assert.Len(t, p.setPwmToGetPwmMaps["fan"], 256)
	assert.Equal(t, 128, p.setPwmToGetPwmMaps["fan"][128])
}

func TestRunInitializationIfNeeded_KnownQuirksEntryRemoved_SweepsOneFanAtATime(t *testing.T) {
	// runFanInitializationInParallel: true (the default)
	defer setUpInitTestConfig(true)()
	waiting := waitHook(t)

	// GIVEN: two fans whose entry doesn't apply anymore, without a saved set->get map
	log := &writeLog{}
	p := newFakePersistence()
	controllerA := newEntryRemovedController("a", log, p, false)
	controllerB := newEntryRemovedController("b", log, p, false)
	fanA := controllerA.fan.(*quirkInitTestFan)
	releaseA := fanA.blockInFirstSetPwm(t)

	// WHEN: fan a sweeps (and blocks in its first PWM write), then fan b starts
	doneA := initializeAsync(context.Background(), controllerA)
	await(t, fanA.blockedInSetPwm, "fan a to start its sweep")
	doneB := initializeAsync(context.Background(), controllerB)

	// THEN: fan b waits for fan a, without touching its fan
	awaitWaiting(t, waiting, "b")
	for _, write := range log.get() {
		assert.NotContains(t, write, "b:", "fan b was written to while fan a was swept")
	}

	releaseA()
	require.NoError(t, awaitError(t, doneA))
	require.NoError(t, awaitError(t, doneB))
	// the sweeps didn't overlap: all writes of fan a come before the first write of fan b
	writes := log.get()
	firstB := indexOfFirst(writes, "b:")
	require.GreaterOrEqual(t, firstB, 0)
	for _, write := range writes[firstB:] {
		assert.NotContains(t, write, "a:")
	}
	// the saved RPM curve and pwm map are kept, the measured set->get map is saved
	assert.Equal(t, map[int]float64{0: 0, 255: 1000}, p.rpmData["a"])
	assert.Equal(t, 128, p.pwmMaps["a"][128])
	assert.Len(t, p.setPwmToGetPwmMaps["a"], 256)
	assert.Len(t, p.setPwmToGetPwmMaps["b"], 256)
}

func TestRunInitializationIfNeeded_KnownQuirksEntryRemoved_CancelWhileWaiting(t *testing.T) {
	defer setUpInitTestConfig(true)()
	waiting := waitHook(t)

	// GIVEN: a fan whose entry doesn't apply anymore, while another fan is being initialized
	log := &writeLog{}
	p := newFakePersistence()
	controller := newEntryRemovedController("fan", log, p, false)
	holdInitializationLock(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// WHEN: it is cancelled while it waits for the lock
	done := initializeAsync(ctx, controller)
	awaitWaiting(t, waiting, "fan")
	cancel()

	// THEN
	assert.ErrorIs(t, awaitError(t, done), context.Canceled)
	assert.Empty(t, log.get())
}

func TestRunInitializationIfNeeded_FirstAnalysis_StillRunsInParallel(t *testing.T) {
	defer setUpInitTestConfig(true)()
	waiting := waitHook(t)

	// GIVEN: a fan without saved data, while another fan is being initialized
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	controller := newInitTestController(p, fan)
	holdInitializationLock(t)

	// WHEN
	done := initializeAsync(context.Background(), controller)

	// THEN: runFanInitializationInParallel applies, the analysis didn't wait
	require.NoError(t, awaitError(t, done))
	assert.Empty(t, waiting)
	assert.Equal(t, persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2, SaturationRule: fans.SaturationRulePeakRatio,
		PwmRange: fans.MaxPwmValue}, p.analysisInfos["fan"])
}

// rpmSensorQuirkTestFan is a quirkInitTestFan with an RPM sensor.
type rpmSensorQuirkTestFan struct {
	*quirkInitTestFan
}

func (fan *rpmSensorQuirkTestFan) Supports(fans.FeatureFlag) bool {
	return true
}

func TestCheckKnownQuirksOfSavedAnalysisData_EmptyCurveWithRpmSensor_DeletesStaleData(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: data without analysis info and without a curve (saved while the RPM sensor was missing), but the fan
	// has an RPM sensor now, so it is analyzed anyway
	log := &writeLog{}
	fan := &rpmSensorQuirkTestFan{newQuirkInitTestFan(log, testQuirk)}
	p := newFakePersistence()
	p.rpmData["fan"] = map[int]float64{}
	p.setPwmToGetPwmMaps["fan"] = map[int]int{0: 0, 255: 255}
	p.pwmMaps["fan"] = make([]int, 256)
	controller := newInitTestController(p, fan)

	// WHEN
	err := controller.checkKnownQuirksOfSavedAnalysisData()

	// THEN: the stale maps are deleted, so the analysis doesn't use the old pwm map
	require.NoError(t, err)
	assert.Empty(t, log.get())
	assert.NotContains(t, p.rpmData, "fan")
	assert.NotContains(t, p.setPwmToGetPwmMaps, "fan")
	assert.NotContains(t, p.pwmMaps, "fan")
	assert.False(t, controller.initializeSequentially)
}

func TestRunInitializationIfNeeded_KnownQuirksChanged_RpmDataPersistenceError_DoesNotInitialize(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	dbErr := errors.New("timeout")
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	p.rpmData["fan"] = map[int]float64{0: 0, 255: 1000}
	p.analysisInfos["fan"] = persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 1}
	p.loadRpmDataErrors = []error{dbErr}
	controller := newInitTestController(p, fan)

	// WHEN
	_, err := controller.runInitializationIfNeeded(context.Background())

	// THEN: the data is kept, and the fan is not touched
	assert.ErrorIs(t, err, dbErr)
	assert.Empty(t, log.get())
	assert.True(t, p.hasRpmData("fan"))
	assert.Equal(t, persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 1}, p.analysisInfos["fan"])
}

func TestRunInitializationIfNeeded_AnalysisInfoPersistenceError_DoesNotInitialize(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	dbErr := errors.New("timeout")
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	p.rpmData["fan"] = map[int]float64{0: 0, 255: 1000}
	p.loadAnalysisInfoErrors = []error{dbErr}
	controller := newInitTestController(p, fan)

	// WHEN
	_, err := controller.runInitializationIfNeeded(context.Background())

	// THEN: the data is kept, and the fan is not touched
	assert.ErrorIs(t, err, dbErr)
	assert.Empty(t, log.get())
	assert.True(t, p.hasRpmData("fan"))
}

func TestRunInitializationIfNeeded_CorruptAnalysisInfo_KeepsData(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	savedCurve := map[int]float64{0: 0, 255: 1000}
	p.rpmData["fan"] = savedCurve
	p.loadAnalysisInfoErrors = []error{persistence.ErrCorruptData}
	controller := newInitTestController(p, fan)

	// WHEN
	_, err := controller.runInitializationIfNeeded(context.Background())

	// THEN: like data without analysis info, it is kept and the fan isn't analyzed
	require.NoError(t, err)
	assert.Empty(t, log.get())
	assert.Equal(t, savedCurve, p.rpmData["fan"])
}

func TestRunInitializationIfNeeded_NoAnalysisInfoAndNoCurve_Analyzes(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: no RPM curve (never analyzed), only a stale set->get map without analysis info
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	p.setPwmToGetPwmMaps["fan"] = map[int]int{0: 0, 255: 255}
	controller := newInitTestController(p, fan)

	// WHEN
	_, err := controller.runInitializationIfNeeded(context.Background())

	// THEN: the fan is analyzed, as without the entry, and the stale map is gone
	require.NoError(t, err)
	assert.Equal(t, persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2, SaturationRule: fans.SaturationRulePeakRatio,
		PwmRange: fans.MaxPwmValue}, p.analysisInfos["fan"])
	assert.NotContains(t, p.setPwmToGetPwmMaps, "fan")
}

func TestRunInitializationIfNeeded_ReadbackFormulaOverriddenByConfig_NoNewAnalysis(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: data from before the entry existed, but the config sets setPwmToGetPwmMap, so the formula isn't used
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	fan.SetPwmToGetPwmMap = &configuration.SetPwmToGetPwmMapConfig{Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{}}
	p := newFakePersistence()
	savedCurve := map[int]float64{0: 0, 255: 1000}
	p.rpmData["fan"] = savedCurve
	controller := newInitTestController(p, fan)

	// WHEN
	_, err := controller.runInitializationIfNeeded(context.Background())

	// THEN
	require.NoError(t, err)
	assert.Equal(t, savedCurve, p.rpmData["fan"])
	assert.Empty(t, log.get())
}

func TestComputeSetPwmToGetPwmMap_QuirksDisabled_ExplicitAutodetectSweeps(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: no entry applies (e.g. quirks.enabled: false), setPwmToGetPwmMap: autodetect
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, nil)
	fan.SetPwmToGetPwmMap = &configuration.SetPwmToGetPwmMapConfig{Autodetect: &configuration.SetPwmToGetPwmMapAutodetectConfig{}}
	controller := newInitTestController(newFakePersistence(), fan)

	// WHEN
	err := controller.computeSetPwmToGetPwmMap(context.Background())

	// THEN: the fan is swept
	require.NoError(t, err)
	assert.NotEmpty(t, log.get())
	assert.Equal(t, 64, controller.setPwmToGetPwmMap[64])
}

func TestRunInitialization_AssumePwmMapIdentity_SavesTheEntryFingerprint(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN: fan init --assume-pwm-map-identity on a fan with a readback formula
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := newFakePersistence()
	initController := newInitTestController(p, fan)
	initController.assumePwmMapIdentity = true

	// WHEN
	_, err := initController.RunInitializationAndRestore(context.Background())
	require.NoError(t, err)

	// THEN: the identity was used for this run, but the record is the entry's,
	// so the daemon (which uses the formula) keeps the data
	assert.Equal(t, 64, initController.setPwmToGetPwmMap[64])
	assert.Equal(t, persistence.FanAnalysisInfo{Quirk: "testdevice", QuirkVersion: 2, SaturationRule: fans.SaturationRulePeakRatio,
		PwmRange: fans.MaxPwmValue}, p.analysisInfos["fan"])
	savedCurve := p.rpmData["fan"]
	daemonController := newInitTestController(p, fan)
	_, err = daemonController.runInitializationIfNeeded(context.Background())
	require.NoError(t, err)
	assert.Contains(t, p.rpmData, "fan")
	assert.Equal(t, savedCurve, p.rpmData["fan"])
}

func TestRunInitialization_SaveRpmDataFails_NoAnalysisInfo(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	log := &writeLog{}
	fan := newQuirkInitTestFan(log, testQuirk)
	p := &failingRpmSavePersistence{fakePersistence: newFakePersistence()}
	controller := newInitTestController(p, fan)

	// WHEN
	_, _ = controller.RunInitializationAndRestore(context.Background())

	// THEN
	assert.NotContains(t, p.analysisInfos, "fan")
}

// failingRpmSavePersistence fails to save the RPM curve data.
type failingRpmSavePersistence struct {
	*fakePersistence
}

func (p *failingRpmSavePersistence) SaveFanRpmData(fans.Fan) error {
	return errors.New("disk full")
}

func (p *failingRpmSavePersistence) ReplaceFanAnalysisData(string, persistence.FanAnalysisData) error {
	return errors.New("disk full")
}

// quirkMockFan is a MockFan with the testQuirk entry.
type quirkMockFan struct {
	*MockFan
	// controlModeWrite makes the fan support writing its control mode (hwmon: pwm_enable)
	controlModeWrite bool
}

func (fan *quirkMockFan) Supports(feature fans.FeatureFlag) bool {
	if feature == fans.FeatureControlModeWrite {
		return fan.controlModeWrite
	}
	return fan.MockFan.Supports(feature)
}

func (fan *quirkMockFan) KnownQuirks() *quirks.Entry {
	return testQuirk
}

func TestSetTargetPwm_FailedWrite_KnownQuirksHintIsAddedToTheError(t *testing.T) {
	tests := []struct {
		name     string
		fan      func(*MockFan) fans.Fan
		wantHint bool
	}{
		// a fan without pwm_enable (e.g. the mainline nct6683 driver) reports no error before the write
		{"known hardware quirk, no pwm_enable", func(fan *MockFan) fans.Fan { return &quirkMockFan{MockFan: fan} }, true},
		// takeManualControl shows the hint of a fan with pwm_enable; it may not be about the write (it87, nzxtsmart2)
		{"known hardware quirk, pwm_enable", func(fan *MockFan) fans.Fan {
			return &quirkMockFan{MockFan: fan, controlModeWrite: true}
		}, false},
		{"no known hardware quirk", func(fan *MockFan) fans.Fan { return fan }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN: a fan whose PWM writes fail
			mockFan := &MockFan{ID: "fan", setPwmAlwaysFails: true}
			controller := newIdentityMappedController(tt.fan(mockFan), 0)

			// WHEN
			err := controller.setTargetPwm(100)

			// THEN
			require.Error(t, err)
			assert.Contains(t, err.Error(), "write rejected by hardware")
			assert.Equal(t, tt.wantHint,
				strings.Contains(err.Error(), "known hardware quirk 'testdevice': load the test driver with control=1"))
		})
	}
}

func TestWithKnownQuirksHint_HintIsAddedOnce(t *testing.T) {
	fan := &hintTestFan{restoreTestFan: newManualModeRejectingFan(fans.ControlModeAutomatic)}

	err := withKnownQuirksHint(fan, withKnownQuirksHint(fan, errors.New("write failed")))

	assert.Equal(t, 1, strings.Count(err.Error(), "known hardware quirk"))
	assert.True(t, strings.HasPrefix(err.Error(), "write failed"))
}
