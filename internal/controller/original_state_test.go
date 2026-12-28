package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingModeFan is a panickingFan whose control mode writes fail while failModeWrites is set.
type failingModeFan struct {
	*panickingFan
	failMu         sync.Mutex
	failModeWrites bool
}

func (fan *failingModeFan) setFailModeWrites(fail bool) {
	fan.failMu.Lock()
	defer fan.failMu.Unlock()
	fan.failModeWrites = fail
}

func (fan *failingModeFan) SetControlMode(mode fans.ControlMode) error {
	fan.failMu.Lock()
	fail := fan.failModeWrites
	fan.failMu.Unlock()
	if fail {
		return errors.New("control mode write failed")
	}
	return fan.panickingFan.SetControlMode(mode)
}

// startOriginalStateRun starts Run for fan (see sensorFailureTest) with the persistence p, and waits until
// the update loop set the fan to the curve value (50).
func startOriginalStateRun(t *testing.T, fan fans.Fan, p persistence.Persistence, onSensorFailure configuration.OnSensorFailureAction) *sensorFailureTest {
	t.Helper()
	test := startOriginalStateRunWithoutStartup(t, fan, p, onSensorFailure)
	advanceThroughRunStartup(t, test.clock)
	require.Eventually(t, func() bool {
		test.clock.Advance(time.Millisecond)
		pwm, _ := fan.GetPwm()
		return pwm == 50
	}, 5*time.Second, time.Millisecond)
	return test
}

func startOriginalStateRunWithoutStartup(t *testing.T, fan fans.Fan, p persistence.Persistence, onSensorFailure configuration.OnSensorFailureAction) *sensorFailureTest {
	t.Helper()
	t.Cleanup(setUpRunTestConfig(time.Hour))
	test := &sensorFailureTest{t: t}
	if pf, ok := fan.(*panickingFan); ok {
		test.fan = pf
	} else if ff, ok := fan.(*failingModeFan); ok {
		test.fan = ff.panickingFan
	} else if rf, ok := fan.(*pwmModeRejectingFan); ok {
		test.fan = rf.panickingFan
	}
	test.fan.onSensorFailure = onSensorFailure
	test.curve = &switchableCurve{value: 50}
	test.clock = util.NewFakeClock(time.Unix(1000, 0))
	test.controller = newRunTestController(fan, test.curve, time.Millisecond, test.clock)
	test.controller.persistence = p
	test.controller.errorNotifier = func(title, format string, a ...any) {
		test.notifiedMu.Lock()
		defer test.notifiedMu.Unlock()
		test.notified = append(test.notified, fmt.Sprintf(format, a...))
	}
	ctx, cancel := context.WithCancel(context.Background())
	test.cancel = cancel
	t.Cleanup(cancel)
	test.done = startRun(test.controller, ctx)
	return test
}

func intPointer(v int) *int { return &v }

func TestFanController_Run_SavesOriginalStateWhenTakingControl_DeletesItOnExit(t *testing.T) {
	// GIVEN: a fan in automatic mode at PWM 100
	fan := newPanickingFan()
	p := newFakePersistence()

	// WHEN: fan2go controls the fan
	test := startOriginalStateRun(t, fan, p, "")

	// THEN: its original state is saved
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
		Pwm:         intPointer(100),
		Fan:         newOriginalStateFan(fan.GetConfig()),
	}, saved)

	// WHEN: fan2go stops
	test.stop()

	// THEN: the fan is handed back, and the saved state deleted
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, fan.getControlModeWrites())
	_, ok = p.originalState("fan")
	assert.False(t, ok)
	assert.Equal(t, 1, p.originalStateSaves)
}

func TestFanController_Run_CancelledBeforeTakingControl_SavesNothing(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	p := newFakePersistence()
	test := startOriginalStateRunWithoutStartup(t, fan, p, "")
	test.clock.BlockUntil(1)

	// WHEN: fan2go stops during the warm-up
	test.cancel()
	require.Error(t, awaitRun(t, test.done))

	// THEN: the fan was never touched, nothing was saved
	assert.Empty(t, fan.getWrites())
	assert.Equal(t, 0, p.originalStateSaves)
	assert.Equal(t, 0, p.originalStateDeletes)
}

// After a kill, the fan is still in manual mode at the last PWM fan2go set. The next run restores the state
// the fan had before the killed run took control of it.
func TestFanController_Run_SavedOriginalStateWinsOverCurrentState(t *testing.T) {
	// GIVEN: a fan left in manual mode at PWM 80, and its saved original state (automatic)
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	fan.PWM = 80
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
		Pwm:         intPointer(120),
		Fan:         newOriginalStateFan(fan.GetConfig()),
	}

	// WHEN: fan2go runs and stops
	test := startOriginalStateRun(t, fan, p, "")
	test.stop()

	// THEN: the fan is handed back to automatic control, and the saved state is deleted
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, fan.getControlModeWrites())
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
	_, ok := p.originalState("fan")
	assert.False(t, ok)
	assert.Equal(t, 0, p.originalStateSaves, "the saved state is not overwritten")
}

// A saved state without the fan config (saved by an older version) is saved again with it when a controller uses
// it, so it can be handed back without the config of the fan.
func TestFanController_Run_SavedOriginalStateWithoutFanConfig_IsSavedWithIt(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
		Pwm:         intPointer(120),
	}

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")

	// THEN
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
		Pwm:         intPointer(120),
		Fan:         newOriginalStateFan(fan.GetConfig()),
	}, saved)
	test.stop()
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
}

// A saved state with the fan config of the earlier run (here: without onExit) is saved again with the current fan
// config (onExit.speed 200) when a controller uses it, keeping the original control mode and PWM: a hand back without
// the controller (e.g. after an incomplete restore on exit) then uses the current onExit, not the one of the killed
// run.
func TestFanController_Run_SavedOriginalStateWithOldFanConfig_IsSavedWithTheCurrentOne(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModePWM)),
		Pwm:         intPointer(0),
		Fan:         newOriginalStateFan(fan.GetConfig()),
	}
	speed := 200
	fan.ControlModeConfig = &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")
	defer test.stop()

	// THEN
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModePWM)),
		Pwm:         intPointer(0),
		Fan:         newOriginalStateFan(fan.GetConfig()),
	}, saved)
	require.NotNil(t, saved.Fan.OnExit)
	assert.Equal(t, &speed, saved.Fan.OnExit.Speed)
}

// unreadableModeFan is a fan whose control mode can't be read.
type unreadableModeFan struct {
	*MockFan
}

func (fan unreadableModeFan) GetControlMode() (fans.ControlMode, error) {
	return 0, errors.New("read failed")
}

// The startup sets a fan whose controller uses its saved state to that state, but never lowers a fan in manual control
// that runs at least as fast as its manual original state (e.g. the killed run left it at 230 under load).
func TestWriteSavedOriginalFanState(t *testing.T) {
	manual, automatic := int(fans.ControlModePWM), int(fans.ControlModeAutomatic)
	tests := []struct {
		name         string
		mode         fans.ControlMode
		pwm          int
		unreadable   bool
		originalMode *int
		wantMode     fans.ControlMode
		wantPwm      int
	}{
		{name: "manual, faster than the manual original: not lowered", mode: fans.ControlModePWM, pwm: 230, originalMode: &manual, wantMode: fans.ControlModePWM, wantPwm: 230},
		{name: "manual, as fast as the manual original: not touched", mode: fans.ControlModePWM, pwm: 60, originalMode: &manual, wantMode: fans.ControlModePWM, wantPwm: 60},
		{name: "manual, slower than the manual original: raised", mode: fans.ControlModePWM, pwm: 0, originalMode: &manual, wantMode: fans.ControlModePWM, wantPwm: 60},
		{name: "automatic original: written also if the fan is faster", mode: fans.ControlModePWM, pwm: 230, originalMode: &automatic, wantMode: fans.ControlModeAutomatic, wantPwm: 230},
		{name: "unknown original mode: handed back to automatic control", mode: fans.ControlModePWM, pwm: 230, originalMode: nil, wantMode: fans.ControlModeAutomatic, wantPwm: 230},
		{name: "fan not in manual control now: written", mode: fans.ControlModeAutomatic, pwm: 230, originalMode: &manual, wantMode: fans.ControlModePWM, wantPwm: 60},
		{name: "current control mode unreadable: written", mode: fans.ControlModePWM, pwm: 230, unreadable: true, originalMode: &manual, wantMode: fans.ControlModePWM, wantPwm: 60},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			mock := &MockFan{ID: "fan", ControlMode: tt.mode, PWM: tt.pwm, MaxPWM: 255}
			var fan fans.Fan = mock
			if tt.unreadable {
				fan = unreadableModeFan{mock}
			}
			saved := persistence.FanOriginalState{Hardware: originalStateHardwareKey(fan.GetConfig()),
				ControlMode: tt.originalMode, Pwm: intPointer(60)}
			p := newFakePersistence()
			p.originalStates["fan"] = saved

			// WHEN
			complete := WriteSavedOriginalFanState(p, fan, saved)

			// THEN
			assert.True(t, complete)
			assert.Equal(t, tt.wantMode, mock.ControlMode)
			assert.Equal(t, tt.wantPwm, mock.PWM)
			stored, ok := p.originalState("fan")
			require.True(t, ok, "the saved state is kept")
			assert.Equal(t, saved.Pwm, stored.Pwm)
			assert.Equal(t, newOriginalStateFan(fan.GetConfig()), stored.Fan)
		})
	}
}

// controlMode.onExit decides what the startup writes where the saved state doesn't say it: with none, a fan with an
// unknown original PWM that wouldn't be handed back to automatic control is not touched (instead of full speed), a known
// original state is still written; with a speed, an unknown original PWM is written as that speed (mapped through the
// pwmMap) instead of full speed. A fan that is faster than that already is not lowered.
func TestWriteSavedOriginalFanState_OnExit(t *testing.T) {
	manual, automatic := int(fans.ControlModePWM), int(fans.ControlModeAutomatic)
	speed := 100
	none := &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}}
	withSpeed := &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}
	tests := []struct {
		name         string
		onExit       *configuration.ControlModeConfig
		originalMode *int
		wantMode     fans.ControlMode
		pwm          int
		originalPwm  *int
		savedPwmMap  bool
		wantPwm      int
	}{
		{name: "none, unknown original PWM: not touched", onExit: none, pwm: 0, wantPwm: 0},
		{name: "none, known original PWM: written", onExit: none, pwm: 0, originalPwm: intPointer(60), wantPwm: 60},
		{name: "none, known original PWM, fan faster: not lowered", onExit: none, pwm: 230, originalPwm: intPointer(60), wantPwm: 230},
		{name: "none, unknown original PWM, automatic original: handed back", onExit: none, pwm: 0, originalMode: &automatic, wantMode: fans.ControlModeAutomatic, wantPwm: 0},
		{name: "speed, unknown original PWM: the speed mapped through the saved pwmMap", onExit: withSpeed, pwm: 0, savedPwmMap: true, wantPwm: 50},
		{name: "speed, unknown original PWM, pwmMap unknown: full speed", onExit: withSpeed, pwm: 0, wantPwm: 255},
		{name: "speed, unknown original PWM, fan faster: not lowered", onExit: withSpeed, pwm: 230, savedPwmMap: true, wantPwm: 230},
		{name: "speed, known original PWM: the original PWM", onExit: withSpeed, pwm: 0, originalPwm: intPointer(60), savedPwmMap: true, wantPwm: 60},
		{name: "restore, unknown original PWM: full speed", pwm: 0, savedPwmMap: true, wantPwm: 255},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			fan := &MockFan{ID: "fan", ControlMode: fans.ControlModePWM, PWM: tt.pwm, MaxPWM: 255, ControlModeConfig: tt.onExit}
			originalMode, wantMode := tt.originalMode, tt.wantMode
			if originalMode == nil {
				originalMode, wantMode = &manual, fans.ControlModePWM
			}
			saved := persistence.FanOriginalState{Hardware: originalStateHardwareKey(fan.GetConfig()),
				ControlMode: originalMode, Pwm: tt.originalPwm}
			p := newFakePersistence()
			p.originalStates["fan"] = saved
			if tt.savedPwmMap {
				halved := make([]int, 256)
				for i := range halved {
					halved[i] = i / 2
				}
				p.pwmMaps["fan"] = halved
			}

			// WHEN
			complete := WriteSavedOriginalFanState(p, fan, saved)

			// THEN
			assert.True(t, complete)
			assert.Equal(t, wantMode, fan.ControlMode)
			assert.Equal(t, tt.wantPwm, fan.PWM)
			stored, ok := p.originalState("fan")
			require.True(t, ok, "the saved state is kept")
			assert.Equal(t, tt.originalPwm, stored.Pwm, "the saved original PWM is not changed")
		})
	}
}

// The state was saved while the cmd fan had a setMode command, which was removed since: it can't be handed back.
func TestWriteSavedOriginalFanState_OnExitNone_AutomaticOriginalNotWritable_NotTouched(t *testing.T) {
	// GIVEN
	automatic := int(fans.ControlModeAutomatic)
	fan := &restoreTestFan{MockFan: MockFan{ID: "fan", PWM: 40}, features: map[fans.FeatureFlag]bool{}}
	fan.ControlModeConfig = &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}}
	saved := persistence.FanOriginalState{Hardware: originalStateHardwareKey(fan.GetConfig()), ControlMode: &automatic}

	// WHEN
	complete := WriteSavedOriginalFanState(newFakePersistence(), fan, saved)

	// THEN
	assert.True(t, complete)
	assert.Empty(t, fan.pwmWrites)
	assert.Empty(t, fan.controlModeWrites)
}

// The saved state of a fan id belongs to other hardware (e.g. the pwmChannel changed, and the old device wasn't
// handed back): it is moved out of the way instead of being overwritten by the state of the new device.
func TestFanController_Run_SavedOriginalStateOfOtherHardware_IsKept(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	p := newFakePersistence()
	other := persistence.FanOriginalState{Hardware: "file:/other", Pwm: intPointer(30),
		Fan: &persistence.FanOriginalStateFan{Version: persistence.FanOriginalStateFanVersion,
			File: &persistence.FanOriginalStateFile{Path: "/other"}}}
	p.originalStates["fan"] = other

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")

	// THEN: the state of the other hardware is kept under another key, the fan saves its own
	moved, ok := p.originalState(otherHardwareStateKeys("fan", "file:/other")[0])
	require.True(t, ok)
	assert.Equal(t, other, moved)
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, originalStateHardwareKey(fan.GetConfig()), saved.Hardware)

	// WHEN
	test.stop()

	// THEN
	_, ok = p.originalState(otherHardwareStateKeys("fan", "file:/other")[0])
	assert.True(t, ok, "the state of the other hardware is not deleted by this fan")
}

// The moved state of the other hardware exists already (e.g. its hand back was incomplete), for the same device: it
// is kept (it is the earlier, more original state), and the fan saves its own state.
func TestFanController_Run_SavedOriginalStateOfOtherHardware_MovedStateOfSameDeviceExists_KeepsTheEarlierOne(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{Hardware: "file:/other", Pwm: intPointer(30)}
	movedKey := otherHardwareStateKeys("fan", "file:/other")[0]
	earlier := persistence.FanOriginalState{Hardware: "file:/other", Pwm: intPointer(120)}
	p.originalStates[movedKey] = earlier

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")

	// THEN
	assert.Equal(t, earlier, p.originalStates[movedKey])
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, originalStateHardwareKey(fan.GetConfig()), saved.Hardware)
	test.stop()
	assert.Len(t, p.originalStates, 1, "%v", p.originalStates)
}

// The key of the moved state holds the state of another device with the same hardware key (another hwmon device):
// the state is moved to the next free key.
func TestFanController_Run_SavedOriginalStateOfOtherHardware_MovedStateOfOtherDeviceExists_UsesTheNextKey(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	p := newFakePersistence()
	hwmonState := func(devicePath string, pwm int) persistence.FanOriginalState {
		return persistence.FanOriginalState{Hardware: "hwmon:it87/0/pwm1", Pwm: intPointer(pwm),
			Fan: &persistence.FanOriginalStateFan{Version: persistence.FanOriginalStateFanVersion,
				HwMon: &persistence.FanOriginalStateHwMon{Platform: "it87", PwmChannel: 1, HwmonName: "it87", DevicePath: devicePath}}}
	}
	other := hwmonState("/sys/devices/platform/it87.2", 30)
	existing := hwmonState("/sys/devices/platform/it87.1", 120)
	keys := otherHardwareStateKeys("fan", other.Hardware)
	p.originalStates["fan"] = other
	p.originalStates[keys[0]] = existing

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")
	test.stop()

	// THEN
	assert.Equal(t, existing, p.originalStates[keys[0]])
	assert.Equal(t, other, p.originalStates[keys[1]])
	assert.Equal(t, "fan (hwmon:it87/0/pwm1) #2", keys[1])
}

func TestFanController_Run_SavedOriginalStateOfOtherHardware_CannotBeMoved_IsNotOverwritten(t *testing.T) {
	// GIVEN: a state of other hardware, and the key it is moved to can't be loaded (in both attempts of the Run)
	fan := newPanickingFan()
	p := newFakePersistence()
	other := persistence.FanOriginalState{Hardware: "file:/other", Pwm: intPointer(30)}
	p.originalStates["fan"] = other
	locked := errors.New("database is locked")
	p.loadOriginalStateErrors = []error{nil, locked, nil, locked}

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")
	test.stop()

	// THEN
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, other, saved)
	assert.Len(t, p.originalStates, 1)
}

func TestFanController_Run_SavedOriginalState_RestoredAlsoWhenStoppedBeforeTakingControl(t *testing.T) {
	// GIVEN: a fan left in manual mode by a killed run, and its saved original state (automatic)
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	fan.PWM = 80
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{
		Hardware:    originalStateHardwareKey(fan.GetConfig()),
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
	}
	test := startOriginalStateRunWithoutStartup(t, fan, p, "")
	test.clock.BlockUntil(1)

	// WHEN: fan2go stops during the warm-up
	test.cancel()
	require.Error(t, awaitRun(t, test.done))

	// THEN: the fan is handed back anyway, it is not in its original state
	assert.Equal(t, []fans.ControlMode{fans.ControlModeAutomatic}, fan.getControlModeWrites())
	_, ok := p.originalState("fan")
	assert.False(t, ok)
}

func TestFanController_Run_SavedOriginalStateOfOtherHardware_IsIgnoredAndDeleted(t *testing.T) {
	// GIVEN: a saved state of another device with the same fan id
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	fan.PWM = 80
	p := newFakePersistence()
	p.originalStates["fan"] = persistence.FanOriginalState{
		Hardware:    "hwmon:other/0/pwm1",
		ControlMode: intPointer(int(fans.ControlModeAutomatic)),
	}

	// WHEN
	test := startOriginalStateRun(t, fan, p, "")

	// THEN: the current state is the original one, and saved for this hardware
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, originalStateHardwareKey(fan.GetConfig()), saved.Hardware)
	assert.Equal(t, intPointer(int(fans.ControlModePWM)), saved.ControlMode)
	assert.Equal(t, intPointer(80), saved.Pwm)

	test.stop()
	assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModePWM}, fan.getControlModeWrites())
	assert.Equal(t, 80, fan.PWM)
	_, ok = p.originalState("fan")
	assert.False(t, ok)
}

// An incomplete restore keeps the saved state, so the next controller (after a reload or restart) restores the
// original state, not the state the incomplete restore left behind.
func TestFanController_Run_IncompleteRestore_KeepsSavedStateForTheNextController(t *testing.T) {
	// GIVEN: a fan in automatic mode, whose control mode can't be written when fan2go stops
	fan := &failingModeFan{panickingFan: newPanickingFan()}
	p := newFakePersistence()
	test := startOriginalStateRun(t, fan, p, "")
	fan.setFailModeWrites(true)

	// WHEN
	test.stop()

	// THEN: the fan is set to full speed instead, and the saved state is kept
	assert.Equal(t, status.StateStopped, test.controller.GetStatus().State)
	assert.Equal(t, errHandbackIncomplete.Error(), test.controller.GetStatus().Error)
	assert.Equal(t, 255, fan.PWM)
	assert.Equal(t, fans.ControlModePWM, fan.ControlMode)
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, intPointer(int(fans.ControlModeAutomatic)), saved.ControlMode)

	// WHEN: a new controller (e.g. after a reload) controls the fan, and stops
	fan.setFailModeWrites(false)
	test = startOriginalStateRun(t, fan, p, "")
	test.stop()

	// THEN: the fan is restored to the original (automatic) mode, not to manual mode at full speed
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
	assert.Empty(t, test.controller.GetStatus().Error)
	_, ok = p.originalState("fan")
	assert.False(t, ok)
}

func TestFanController_Run_DatabaseErrors_FanIsControlledAndRestoredAsBefore(t *testing.T) {
	dbErr := errors.New("timeout")
	for name, setUp := range map[string]func(p *fakePersistence){
		"load fails":   func(p *fakePersistence) { p.loadOriginalStateErrors = []error{dbErr} },
		"save fails":   func(p *fakePersistence) { p.saveOriginalStateErrors = []error{dbErr} },
		"delete fails": func(p *fakePersistence) { p.deleteOriginalStateErrors = []error{dbErr} },
	} {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			fan := newPanickingFan()
			p := newFakePersistence()
			setUp(p)

			// WHEN
			test := startOriginalStateRun(t, fan, p, "")
			test.stop()

			// THEN
			assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, fan.getControlModeWrites())
		})
	}

	t.Run("load fails twice: an existing saved state is neither overwritten nor deleted", func(t *testing.T) {
		fan := newPanickingFan()
		p := newFakePersistence()
		// at the snapshot, and when it is retried before fan2go takes control
		p.loadOriginalStateErrors = []error{dbErr, dbErr}
		p.originalStates["fan"] = persistence.FanOriginalState{Hardware: originalStateHardwareKey(fan.GetConfig())}

		test := startOriginalStateRun(t, fan, p, "")
		test.stop()

		assert.Equal(t, 0, p.originalStateSaves)
		assert.Equal(t, 0, p.originalStateDeletes)
		assert.Equal(t, []fans.ControlMode{fans.ControlModePWM, fans.ControlModeAutomatic}, fan.getControlModeWrites())
	})

	t.Run("load fails once: the load is retried before fan2go takes control, the saved state wins", func(t *testing.T) {
		// GIVEN: a fan left in manual mode by a killed run, and its saved original state (automatic)
		fan := newPanickingFan()
		fan.ControlMode = fans.ControlModePWM
		p := newFakePersistence()
		p.loadOriginalStateErrors = []error{dbErr}
		p.originalStates["fan"] = persistence.FanOriginalState{
			Hardware:    originalStateHardwareKey(fan.GetConfig()),
			ControlMode: intPointer(int(fans.ControlModeAutomatic)),
			Fan:         newOriginalStateFan(fan.GetConfig()),
		}

		test := startOriginalStateRun(t, fan, p, "")
		test.stop()

		assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
		assert.Equal(t, 0, p.originalStateSaves)
		_, ok := p.originalState("fan")
		assert.False(t, ok)
	})

	t.Run("load fails once, no saved state: the read state is saved at takeover", func(t *testing.T) {
		fan := newPanickingFan()
		p := newFakePersistence()
		p.loadOriginalStateErrors = []error{dbErr}

		test := startOriginalStateRun(t, fan, p, "")
		_, ok := p.originalState("fan")
		assert.True(t, ok)
		test.stop()

		assert.Equal(t, 1, p.originalStateSaves)
		_, ok = p.originalState("fan")
		assert.False(t, ok)
	})
}

func TestFanController_SensorFailure_Restore_DeletesSavedStateWhileHandedBack(t *testing.T) {
	// GIVEN
	fan := newPanickingFan()
	p := newFakePersistence()
	test := startOriginalStateRun(t, fan, p, configuration.OnSensorFailureRestore)

	// WHEN: the curve fails, the fan is handed back
	test.curve.set(0, errStale)
	test.awaitNotified(1)

	// THEN: fan2go doesn't control the fan, there is nothing to restore after a kill
	_, ok := p.originalState("fan")
	assert.False(t, ok)

	// WHEN: the curve recovers, fan2go takes control again
	test.curve.set(80, nil)
	test.awaitPwm(80)

	// THEN: the original state is saved again
	_, ok = p.originalState("fan")
	assert.True(t, ok)
	assert.Equal(t, 2, p.originalStateSaves)

	test.stop()
	_, ok = p.originalState("fan")
	assert.False(t, ok)
}

func TestFanController_SensorFailure_RestoreFallsBackToMax_KeepsSavedState(t *testing.T) {
	// GIVEN: a fan whose original mode is manual PWM, so restoring doesn't hand it over
	fan := newPanickingFan()
	fan.ControlMode = fans.ControlModePWM
	p := newFakePersistence()
	test := startOriginalStateRun(t, fan, p, configuration.OnSensorFailureRestore)

	// WHEN: the curve fails
	test.curve.set(0, errStale)
	test.awaitPwm(255)

	// THEN: fan2go still controls the fan, at full speed
	_, ok := p.originalState("fan")
	assert.True(t, ok)
	assert.Equal(t, 0, p.originalStateDeletes)

	test.stop()
	_, ok = p.originalState("fan")
	assert.False(t, ok)
}

func TestRunInitializationAndRestore_SavesAndDeletesOriginalState(t *testing.T) {
	defer setUpInitTestConfig(true)()

	// GIVEN
	log := &writeLog{}
	fan := newInitTestFan("fan", log)
	p := newFakePersistence()
	controller := newInitTestController(p, fan)

	// WHEN: e.g. `fan2go fan init`
	_, err := controller.RunInitializationAndRestore(context.Background())

	// THEN: the state was saved while fan2go controlled the fan, and deleted after the restore
	require.NoError(t, err)
	assert.Equal(t, 1, p.originalStateSaves)
	assert.Equal(t, 1, p.originalStateDeletes)
	_, ok := p.originalState("fan")
	assert.False(t, ok)
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
}

// newHwMonFanWithPwmEnable returns a HwMonFan whose pwm1 and pwm1_enable are files in a temp dir.
func newHwMonFanWithPwmEnable(t *testing.T, pwmEnable string, pwm string) (*fans.HwMonFan, string) {
	fan, pwmEnablePath := newFileBackedHwMonFan(t, pwmEnable, nil)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(pwmEnablePath), "pwm1"), []byte(pwm), 0o644))
	fan.Config.HwMon.Platform = "nct6798"
	fan.Config.HwMon.PwmChannel = 1
	return fan, pwmEnablePath
}

func TestOriginalState_HwMonFan_SavesTheDriverValueOfTheAutomaticMode(t *testing.T) {
	// GIVEN: a hwmon fan in automatic mode 5 (e.g. "Smart Fan IV" of nct6775)
	fan, _ := newHwMonFanWithPwmEnable(t, "5", "120")
	p := newFakePersistence()
	controller := &DefaultFanController{fan: fan, persistence: p}

	// WHEN
	require.NoError(t, controller.storeInitialFanState())
	controller.markMayWriteToFan()

	// THEN
	saved, ok := p.originalState("hwmon_fan")
	require.True(t, ok)
	assert.Equal(t, persistence.FanOriginalState{
		Hardware:             "hwmon:nct6798/0/pwm1",
		ControlMode:          intPointer(int(fans.ControlModeAutomatic)),
		AutomaticControlMode: intPointer(5),
		Pwm:                  intPointer(120),
		Fan: &persistence.FanOriginalStateFan{
			Version: persistence.FanOriginalStateFanVersion,
			HwMon:   &persistence.FanOriginalStateHwMon{Platform: "nct6798", PwmChannel: 1},
		},
	}, saved)
}

func TestOriginalState_HwMonFan_RestoresTheSavedDriverValueOfTheAutomaticMode(t *testing.T) {
	// GIVEN: a hwmon fan left in manual mode by a killed run, whose original mode was pwm_enable=5
	fan, pwmEnablePath := newHwMonFanWithPwmEnable(t, "1", "80")
	p := newFakePersistence()
	p.originalStates["hwmon_fan"] = persistence.FanOriginalState{
		Hardware:             "hwmon:nct6798/0/pwm1",
		ControlMode:          intPointer(int(fans.ControlModeAutomatic)),
		AutomaticControlMode: intPointer(5),
		Pwm:                  intPointer(120),
	}
	controller := &DefaultFanController{fan: fan, persistence: p}

	// WHEN
	require.NoError(t, controller.storeInitialFanState())
	controller.restoreControlModeOnce()

	// THEN: pwm_enable is 5 again (not 2, which is another mode on nct6775)
	assert.Equal(t, "5", readPwmEnableFile(t, pwmEnablePath))
	_, ok := p.originalState("hwmon_fan")
	assert.False(t, ok)
}

func TestOriginalStateHardwareKey(t *testing.T) {
	assert.Equal(t, "hwmon:nct6798/1/pwm2", originalStateHardwareKey(configuration.FanConfig{
		HwMon: &configuration.HwMonFanConfig{Platform: "nct6798", Index: 1, PwmChannel: 2, SysfsPath: "/sys/class/hwmon/hwmon3"},
	}))
	assert.Equal(t, "nvidia:nvidia-10DE2489-0800/0", originalStateHardwareKey(configuration.FanConfig{
		Nvidia: &configuration.NvidiaFanConfig{Device: "nvidia-10DE2489-0800"},
	}))
	assert.Equal(t, "file:/tmp/pwm", originalStateHardwareKey(configuration.FanConfig{
		File: &configuration.FileFanConfig{Path: "/tmp/pwm"},
	}))
	assert.Equal(t, "cmd:/usr/bin/set --fan 1", originalStateHardwareKey(configuration.FanConfig{
		Cmd: &configuration.CmdFanConfig{SetPwm: &configuration.ExecConfig{Exec: "/usr/bin/set", Args: []string{"--fan", "1"}}},
	}))
}

// After a failed reload, the daemon runs the same controller objects again.
func TestFanController_RunAgainAfterIncompleteRestore_KeepsAndUsesSavedState(t *testing.T) {
	// GIVEN: a run whose restore was incomplete
	fan := &failingModeFan{panickingFan: newPanickingFan()}
	p := newFakePersistence()
	test := startOriginalStateRun(t, fan, p, "")
	fan.setFailModeWrites(true)
	test.stop()
	fan.setFailModeWrites(false)
	_, ok := p.originalState("fan")
	require.True(t, ok)

	// WHEN: the same controller runs again, and stops during the warm-up
	ctx, cancel := context.WithCancel(context.Background())
	done := startRun(test.controller, ctx)
	test.clock.BlockUntil(1)
	cancel()
	require.Error(t, awaitRun(t, done))

	// THEN: the fan isn't in its original state, so it is restored anyway, and the entry deleted
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
	_, ok = p.originalState("fan")
	assert.False(t, ok)
	assert.Equal(t, 1, p.originalStateSaves)
}

func TestFanController_RunAgainAfterCompleteRestore_SavesStateAgain(t *testing.T) {
	// GIVEN: a run whose restore was complete
	fan := newPanickingFan()
	p := newFakePersistence()
	test := startOriginalStateRun(t, fan, p, "")
	test.stop()
	_, ok := p.originalState("fan")
	require.False(t, ok)

	// WHEN: the same controller runs again
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	test.done = startRun(test.controller, ctx)
	test.cancel = cancel
	advanceThroughRunStartup(t, test.clock)
	test.curve.set(60, nil)
	test.awaitPwm(60)

	// THEN: the original state is saved again before fan2go takes control
	saved, ok := p.originalState("fan")
	require.True(t, ok)
	assert.Equal(t, intPointer(int(fans.ControlModeAutomatic)), saved.ControlMode)
	assert.Equal(t, 2, p.originalStateSaves)

	test.stop()
	_, ok = p.originalState("fan")
	assert.False(t, ok)
}
