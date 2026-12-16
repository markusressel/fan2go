package internal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

// fileFanState returns the path of the PWM file of a file fan, which contains pwm, and the saved original state of
// that fan with the original PWM originalPwm, as a run that was killed while it controlled the fan saved it.
func fileFanState(t *testing.T, id string, pwm int, originalPwm int) (string, persistence.FanOriginalState) {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+"_pwm")
	writeFile(t, path, strconv.Itoa(pwm))
	cfg := configuration.FanConfig{ID: id, File: &configuration.FileFanConfig{Path: path}}
	return path, persistence.FanOriginalState{Hardware: "file:" + path, Pwm: &originalPwm,
		Fan: persistence.NewFanOriginalStateFan(cfg, "")}
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.TrimSpace(string(content))
}

// newHandBackTestDb returns the path of a new database with the given saved original states.
func newHandBackTestDb(t *testing.T, states map[string]persistence.FanOriginalState) (string, persistence.Persistence) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "db", "fan2go.db")
	pers := persistence.NewPersistence(dbPath)
	require.NoError(t, pers.Init())
	for id, state := range states {
		require.NoError(t, pers.SaveFanOriginalState(id, state))
	}
	return dbPath, pers
}

func savedStates(t *testing.T, pers persistence.Persistence) map[string]persistence.FanOriginalState {
	t.Helper()
	states, err := pers.LoadFanOriginalStates()
	require.NoError(t, err)
	return states
}

// A run is killed while it controls a fan, and the next start fails because the config is invalid: the fan is
// handed back anyway (the config is unknown, the saved state has the fan config).
func TestHandBackFansOfEarlierRun_CrashThenInvalidConfig_RestoresTheFan(t *testing.T) {
	// GIVEN: the killed run left the fan at PWM 30, its original PWM was 120
	path, state := fileFanState(t, "fan", 30, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN: the next start can't use the config
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN: the fan is back at its original PWM, and the saved state is deleted
	assert.Equal(t, "120", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// A fan without PWM readback (original PWM unknown) is set to full speed, not left at the last speed of the
// killed run.
func TestHandBackFansOfEarlierRun_UnknownOriginalPwm_SetsFullSpeed(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 0, 0)
	state.Pwm = nil
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, "255", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// onExit.speed of the saved config is mapped through the saved pwmMap of the fan, like on exit.
func TestHandBackFansOfEarlierRun_OnExitSpeed_IsMappedThroughTheSavedPwmMap(t *testing.T) {
	// GIVEN: the killed run was configured with onExit.speed: 50, and the saved pwmMap maps 50 to 170
	path, state := fileFanState(t, "fan", 30, 120)
	speed := 50
	state.Fan.OnExit = &persistence.FanOriginalStateOnExit{Speed: &speed}
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	pwmMap := make([]int, 256)
	for i := range pwmMap {
		pwmMap[i] = i
	}
	pwmMap[50] = 170
	require.NoError(t, pers.SaveFanPwmMap("fan", pwmMap))

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, "170", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// The full speed fallback (original PWM unknown) goes through the configured pwmMap of the saved config: a driver
// with a smaller raw range gets its maximum, not 255.
func TestHandBackFansOfEarlierRun_FullSpeed_IsMappedThroughTheConfiguredPwmMap(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 0)
	state.Pwm = nil
	state.Fan.PwmMap = &persistence.FanOriginalStatePwmMap{Linear: map[int]int{0: 0, 255: 100}}
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, "100", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// Without a known pwmMap, onExit.speed can't be mapped: full speed (raw 255) is never lower than the mapped value.
func TestHandBackFansOfEarlierRun_OnExitSpeed_NoPwmMapKnown_SetsFullSpeed(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 120)
	speed := 50
	state.Fan.OnExit = &persistence.FanOriginalStateOnExit{Speed: &speed}
	dbPath, _ := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, "255", readFile(t, path))
}

// The fans belong to the process that holds the lock (e.g. a running daemon): nothing is touched.
func TestHandBackFansOfEarlierRun_LockedByAnotherProcess_DoesNothing(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	release, err := persistence.AcquireProcessLock(dbPath)
	require.NoError(t, err)
	defer release()

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, "30", readFile(t, path))
	assert.Len(t, savedStates(t, pers), 1)
}

func TestHandBackFansOfEarlierRun_NoDatabase_CreatesNothing(t *testing.T) {
	// GIVEN
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fan2go.db")

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// A panic (e.g. bbolt on a corrupt page) is logged, it doesn't change how fan2go exits.
func TestHandBackFansOfEarlierRun_Panic_IsRecovered(t *testing.T) {
	// GIVEN
	_, state := fileFanState(t, "fan", 30, 120)
	dbPath, _ := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	previous := createFanForHandBack
	createFanForHandBack = func(persistence.FanOriginalStateFan, string, func() []*hwmon.HwMonController) (fans.Fan, error) {
		panic("test panic")
	}
	t.Cleanup(func() { createFanForHandBack = previous })

	// WHEN / THEN
	assert.NotPanics(t, func() { HandBackFansOfEarlierRun(dbPath, nil) })
	assert.NotPanics(t, func() { handBackSavedFanStates(panickingPersistence{}, nil, nil) })
}

// panickingPersistence panics when the saved original states are loaded.
type panickingPersistence struct {
	persistence.Persistence
}

func (panickingPersistence) LoadFanOriginalStates() (map[string]persistence.FanOriginalState, error) {
	panic("corrupt page")
}

// A run is killed while it controls a fan, and the fan is removed from the config (or renamed) before the next
// start: the fan is handed back before its saved state is deleted.
func TestHandBackSavedFanStates_CrashThenFanRemovedFromConfig_RestoresTheFan(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "removed", 30, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"removed": state})

	// WHEN: started with a config without the fan (e.g. it was renamed to "renamed")
	handBackSavedFanStates(pers, map[string]bool{"renamed": true}, nil)

	// THEN
	assert.Equal(t, "120", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// The startup doesn't hand back a configured fan whose controller uses the saved state like on exit: it only sets the
// fan to its saved original state, and keeps the saved state, so the controller keeps the true original state. Until
// the controller takes over, the fan isn't left at the last PWM of the earlier run, also with onExit none: its original
// PWM is known.
func TestHandBackSavedFanStates_FanAdoptedByItsController_IsSetToItsOriginalStateAndTheStateIsKept(t *testing.T) {
	// GIVEN: two configured fans with saved states. "moved" now has another PWM file in the config.
	path, state := fileFanState(t, "fan", 0, 120)
	movedPath, movedState := fileFanState(t, "moved", 40, 150)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state, "moved": movedState})
	fanMap := map[configuration.FanConfig]fans.Fan{}
	none := configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}}
	for _, cfg := range []configuration.FanConfig{
		{ID: "fan", File: &configuration.FileFanConfig{Path: path}, ControlMode: &none},
		{ID: "moved", File: &configuration.FileFanConfig{Path: filepath.Join(t.TempDir(), "new_pwm")}},
	} {
		fan, err := fans.NewFan(cfg)
		require.NoError(t, err)
		fanMap[cfg] = fan
	}

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"fan": true, "moved": true}, adoptedByControllerOf(fanMap))

	// THEN: "fan" is set to its known original state (not left at 0, although its onExit is none), its saved state is
	// kept for its controller. The old device of "moved" is handed back.
	assert.Equal(t, "120", readFile(t, path))
	assert.Equal(t, "150", readFile(t, movedPath))
	states := savedStates(t, pers)
	require.Contains(t, states, "fan")
	assert.Equal(t, state.Pwm, states["fan"].Pwm)
	require.NotNil(t, states["fan"].Fan)
	assert.Equal(t, &persistence.FanOriginalStateOnExit{None: true}, states["fan"].Fan.OnExit,
		"saved again with the current fan config")
	assert.NotContains(t, states, "moved")
}

// A configured fan whose controller uses the saved state, with the default onExit, is set to its saved original state.
func TestHandBackSavedFanStates_FanAdoptedByItsController_DefaultOnExit_IsSetToItsOriginalState(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 0, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	cfg := configuration.FanConfig{ID: "fan", File: &configuration.FileFanConfig{Path: path}}
	fan, err := fans.NewFan(cfg)
	require.NoError(t, err)

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"fan": true}, adoptedByControllerOf(map[configuration.FanConfig]fans.Fan{cfg: fan}))

	// THEN
	assert.Equal(t, "120", readFile(t, path))
	assert.Contains(t, savedStates(t, pers), "fan")
}

func TestHandBackSavedFanStates_DeviceNotFound(t *testing.T) {
	hwmonState := func(platform string) persistence.FanOriginalState {
		pwm := 120
		return persistence.FanOriginalState{
			Hardware: "hwmon:" + platform + "/1/pwm1",
			Pwm:      &pwm,
			Fan: &persistence.FanOriginalStateFan{Version: persistence.FanOriginalStateFanVersion,
				HwMon: &persistence.FanOriginalStateHwMon{Platform: platform, Index: 1, RpmChannel: 1, PwmChannel: 1}},
		}
	}
	// GIVEN: the hwmon chips of the fans weren't found (e.g. the driver isn't loaded yet)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"late": hwmonState("nct6798"),
		"gone": hwmonState("it8665"),
	})

	// WHEN: "late" is configured, "gone" isn't
	handBackSavedFanStates(pers, map[string]bool{"late": true}, nil)

	// THEN: the state of the configured fan is kept for the next start or its controller,
	// the one of the fan that is neither configured nor found is deleted
	states := savedStates(t, pers)
	assert.Contains(t, states, "late")
	assert.NotContains(t, states, "gone")

	// WHEN: the config is unknown
	handBackSavedFanStates(pers, nil, nil)

	// THEN
	assert.Contains(t, savedStates(t, pers), "late")
}

// fakeHwmonChip is an hwmon chip in a temp dir with one fan (pwm1, pwm1_enable in manual mode), whose device link
// points to device.
type fakeHwmonChip struct {
	controller *hwmon.HwMonController
	pwmEnable  string
}

func newFakeHwmonChip(t *testing.T, platform string, name string, device string) fakeHwmonChip {
	t.Helper()
	dir := t.TempDir()
	sysfsPath := filepath.Join(dir, "hwmon")
	require.NoError(t, os.MkdirAll(sysfsPath, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, device), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, device), filepath.Join(sysfsPath, "device")))
	writeFile(t, filepath.Join(sysfsPath, "pwm1"), "30")
	writeFile(t, filepath.Join(sysfsPath, "pwm1_enable"), "1")
	fan := &fans.HwMonFan{Config: configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{
		Platform: platform, Index: 1, RpmChannel: 1, PwmChannel: 1, SysfsPath: sysfsPath, HwmonName: name}}}
	return fakeHwmonChip{
		controller: &hwmon.HwMonController{Platform: platform, HwmonName: name, Path: sysfsPath, Fans: []*fans.HwMonFan{fan}},
		pwmEnable:  filepath.Join(sysfsPath, "pwm1_enable"),
	}
}

// savedHwmonState returns the state a run saves for the fan of chip (in automatic mode before).
func savedHwmonState(chip fakeHwmonChip, platform string) persistence.FanOriginalState {
	cfg := chip.controller.Fans[0].Config
	cfg.HwMon.Platform = platform
	auto := int(fans.ControlModeAutomatic)
	return persistence.FanOriginalState{
		Hardware:    "hwmon:" + platform + "/1/pwm1",
		ControlMode: &auto,
		Fan:         persistence.NewFanOriginalStateFan(cfg, hwmon.DevicePath(cfg.HwMon.SysfsPath)),
	}
}

func useHwmonChips(t *testing.T, chips ...fakeHwmonChip) {
	previous := getHwmonChips
	getHwmonChips = func() []*hwmon.HwMonController {
		var controllers []*hwmon.HwMonController
		for _, chip := range chips {
			controllers = append(controllers, chip.controller)
		}
		return controllers
	}
	t.Cleanup(func() { getHwmonChips = previous })
}

// A platform regex matches several chips: a new chip that appears before the saved one doesn't get the state.
func TestHandBackSavedFanStates_PlatformMatchesSeveralChips_HandsBackTheSavedDevice(t *testing.T) {
	// GIVEN: the state was saved for chip "b", a new chip "a" with the same name appeared before it
	a := newFakeHwmonChip(t, "nct6798-isa-0290", "nct6798", "platform/nct6775.656")
	b := newFakeHwmonChip(t, "nct6798-isa-02a0", "nct6798", "platform/nct6775.672")
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": savedHwmonState(b, "nct6798-isa-.*")})
	useHwmonChips(t, a, b)

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{}, nil)

	// THEN
	assert.Equal(t, "1", readFile(t, a.pwmEnable), "the other chip must not be touched")
	assert.Equal(t, "2", readFile(t, b.pwmEnable))
	assert.Empty(t, savedStates(t, pers))
}

// The saved device is gone, and the platform of the saved config now matches another device: it is not touched.
func TestHandBackSavedFanStates_OtherDevice_IsNotTouched(t *testing.T) {
	// GIVEN: the state was saved for chip "b", only "a" exists now
	a := newFakeHwmonChip(t, "nct6798-isa-0290", "nct6798", "platform/nct6775.656")
	b := newFakeHwmonChip(t, "nct6798-isa-02a0", "nct6798", "platform/nct6775.672")
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": savedHwmonState(b, "nct6798-isa-.*")})
	useHwmonChips(t, a)

	// WHEN: the fan is configured
	handBackSavedFanStates(pers, map[string]bool{"fan": true}, nil)

	// THEN
	assert.Equal(t, "1", readFile(t, a.pwmEnable))
	assert.Contains(t, savedStates(t, pers), "fan")
}

// A fan whose pwm and pwm_enable are read-only (e.g. corsair-psu): fan2go can't have changed it, so the hand back
// writes nothing and deletes the saved state. The test checks the file modes, not a failed write, so it also holds
// as root, who can write a 0444 regular file (sysfs refuses it also to root).
func TestHandBackSavedFanStates_ReadOnlyFan_DeletesTheStateWithoutWriting(t *testing.T) {
	// GIVEN
	chip := newFakeHwmonChip(t, "corsairpsu-hid-3-1", "corsairpsu", "hid/0003:1B1C:1C05.0001")
	pwm := filepath.Join(chip.controller.Path, "pwm1")
	require.NoError(t, os.Chmod(pwm, 0o444))
	require.NoError(t, os.Chmod(chip.pwmEnable, 0o444))
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"psu": savedHwmonState(chip, "corsairpsu-hid-3-1")})
	useHwmonChips(t, chip)

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{}, nil)

	// THEN
	assert.Equal(t, "1", readFile(t, chip.pwmEnable))
	assert.Equal(t, "30", readFile(t, pwm))
	assert.Empty(t, savedStates(t, pers))
}

// States saved by older versions don't contain the fan config: they are left to the controller of a configured
// fan, the ones of other fans are deleted (with a warning) like before. A state whose saved fan config can't be
// read is kept.
func TestHandBackSavedFanStates_StatesWithoutFanConfig(t *testing.T) {
	// GIVEN
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"cpu":     {Hardware: "file:/cpu"},
		"removed": {Hardware: "file:/removed"},
	})

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"cpu": true}, nil)

	// THEN
	assert.Equal(t, map[string]persistence.FanOriginalState{"cpu": {Hardware: "file:/cpu", Trusted: true}}, savedStates(t, pers))

	// WHEN: an unconfigured fan whose saved fan config can't be read
	require.NoError(t, pers.SaveFanOriginalState("newer", persistence.FanOriginalState{Hardware: "file:/newer"}))
	handBackSavedFanState(pers, "newer", persistence.FanOriginalState{Hardware: "file:/newer", FanUnreadable: true}, map[string]bool{}, nil)

	// THEN: it is kept
	assert.Contains(t, savedStates(t, pers), "newer")
}

// fakeSignals returns a subscribe function for runDaemon that subscribes to no signals.
func fakeSignals() func() <-chan os.Signal {
	return func() <-chan os.Signal { return make(chan os.Signal, 1) }
}

// RunDaemon fails after it took the lock (here: a curve that can't be created): the fans of an earlier run are
// handed back before it returns.
func TestRunDaemon_StartFails_HandsBackTheFansOfAnEarlierRun(t *testing.T) {
	keepCurrentConfig(t)
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	configuration.CurrentConfig = configuration.Configuration{
		DbPath: dbPath,
		Fans:   []configuration.FanConfig{{ID: "fan", File: &configuration.FileFanConfig{Path: path}, Curve: "curve"}},
		Curves: []configuration.CurveConfig{{ID: "curve"}},
	}

	// WHEN
	err := runDaemon(context.Background(), fakeSignals())

	// THEN
	require.Error(t, err)
	assert.True(t, configuration.IsConfigError(err), "%v", err)
	assert.Equal(t, "120", readFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

// useValidDaemonConfig makes a valid config with the configured file fan "fan" (PWM file fanPath) the current config.
func useValidDaemonConfig(t *testing.T, dbPath string, fanPath string) {
	t.Helper()
	keepCurrentConfig(t)
	sensorPath := filepath.Join(t.TempDir(), "sensor")
	writeFile(t, sensorPath, "50000")
	configuration.CurrentConfig = configuration.Configuration{
		DbPath:                dbPath,
		TempSensorPollingRate: time.Hour,
		FanController:         configuration.FanControllerConfig{AdjustmentTickRate: time.Hour},
		Sensors:               []configuration.SensorConfig{{ID: "sensor", File: &configuration.FileSensorConfig{Path: sensorPath}}},
		Curves: []configuration.CurveConfig{{ID: "curve", Linear: &configuration.LinearCurveConfig{Sensor: "sensor",
			Steps: map[int]float64{40: 0, 80: 255}}}},
		Fans: []configuration.FanConfig{{ID: "fan", Curve: "curve", File: &configuration.FileFanConfig{Path: fanPath}}},
	}
}

// The startup hands back the fans of an earlier run that no controller of this run uses (here: a fan that is not
// configured anymore) before it returns, so before any fan controller runs.
func TestStartDaemon_HandsBackTheFansOfAnEarlierRunBeforeTheControllersRun(t *testing.T) {
	// GIVEN: a valid config, and the saved state of a fan that is not configured anymore
	removedPath, removedState := fileFanState(t, "removed", 0, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"removed": removedState})
	fanPath := filepath.Join(t.TempDir(), "fan_pwm")
	writeFile(t, fanPath, "80")
	useValidDaemonConfig(t, dbPath, fanPath)

	// WHEN
	_, fanControllers, _, err := startDaemon(pers, configuredFanIds(configuration.CurrentConfig.Fans))

	// THEN: no controller has run yet, the removed fan is handed back already
	require.NoError(t, err)
	require.Len(t, fanControllers, 1)
	assert.Equal(t, "120", readFile(t, removedPath))
	assert.Empty(t, savedStates(t, pers))
	assert.Equal(t, "80", readFile(t, fanPath))
}

// The daemon stops before the orchestrator started a fan controller (here: its context is done already): the fan
// whose controller would have used the saved state is handed back before the daemon returns.
func TestRunDaemon_StoppedBeforeTheControllersRan_HandsBackTheFans(t *testing.T) {
	// GIVEN: a configured fan with a saved state
	fanPath, state := fileFanState(t, "fan", 0, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	useValidDaemonConfig(t, dbPath, fanPath)
	// the config file watcher can't watch a config file (there is none): don't send a desktop notification
	captureNotifications(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// WHEN
	err := runDaemon(ctx, fakeSignals())

	// THEN
	require.NoError(t, err)
	assert.Equal(t, "120", readFile(t, fanPath))
	assert.Empty(t, savedStates(t, pers))
}

// A fan that a config reload added counts as configured when the daemon exits: its saved state is kept if its
// device can't be found (e.g. its driver was unloaded), so the next start or its controller can still use it.
func TestHandBackSavedFanStatesOnExit_FanOfReloadedConfig_DeviceGone_KeepsTheState(t *testing.T) {
	keepCurrentConfig(t)
	// GIVEN: the daemon was started with "fan", a reload added "added", whose hwmon device is gone now (no chips)
	chip := newFakeHwmonChip(t, "it87", "it87", "devices/platform/it87")
	removedPath, removedState := fileFanState(t, "removed", 0, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"added":   savedHwmonState(chip, "it87"),
		"removed": removedState,
	})
	configuration.CurrentConfig = configuration.Configuration{Fans: []configuration.FanConfig{
		{ID: "fan"}, {ID: "added", HwMon: &configuration.HwMonFanConfig{Platform: "it87", Index: 1, PwmChannel: 1}},
	}}

	// WHEN
	handBackSavedFanStatesOnExit(pers, map[string]bool{"fan": true})

	// THEN: the state of "added" is kept, the fan in neither config is handed back
	states := savedStates(t, pers)
	assert.Contains(t, states, "added")
	assert.NotContains(t, states, "removed")
	assert.Equal(t, "120", readFile(t, removedPath))
}

// A fan whose controller uses its saved state, and that runs faster than its manual original state already (here: a
// file fan the killed run left at 230 under load), is not lowered while it waits for its controller.
func TestHandBackSavedFanStates_AdoptedFanFasterThanItsOriginalState_IsNotLowered(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 230, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	cfg := configuration.FanConfig{ID: "fan", File: &configuration.FileFanConfig{Path: path}}
	fan, err := fans.NewFan(cfg)
	require.NoError(t, err)

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"fan": true}, adoptedByControllerOf(map[configuration.FanConfig]fans.Fan{cfg: fan}))

	// THEN
	assert.Equal(t, "230", readFile(t, path))
	assert.Contains(t, savedStates(t, pers), "fan")
}

// recordCreatedHandBackFans records the ids of the fans the hand back creates from their saved fan config. With
// unrestricted, cmd fans are created too (see TestMain): their commands run.
func recordCreatedHandBackFans(t *testing.T, unrestricted bool) *[]string {
	t.Helper()
	var created []string
	previous := createFanForHandBack
	create := previous
	if unrestricted {
		create = unrestrictedCreateFanForHandBack
	}
	createFanForHandBack = func(saved persistence.FanOriginalStateFan, id string, getChips func() []*hwmon.HwMonController) (fans.Fan, error) {
		created = append(created, id)
		return create(saved, id, getChips)
	}
	t.Cleanup(func() { createFanForHandBack = previous })
	return &created
}

// markerCmdFanState returns the saved original state of a cmd fan whose setPwm command creates the file marker, so
// a test can see whether it ran. The command runs /bin/sh, which must pass the permission check of executables
// (owned by root), else the test is skipped.
func markerCmdFanState(t *testing.T, marker string) persistence.FanOriginalState {
	t.Helper()
	if ok, err := util.CheckFilePermissionsForExecution("/bin/sh"); !ok {
		t.Skipf("/bin/sh can't be used for the test: %v", err)
	}
	pwm := 120
	cfg := configuration.FanConfig{ID: "cmd", Cmd: &configuration.CmdFanConfig{
		SetPwm: &configuration.ExecConfig{Exec: "/bin/sh", Args: []string{"-c", `touch "$1"`, "sh", marker}},
	}}
	return persistence.FanOriginalState{Hardware: `cmd:/bin/sh -c touch "$1" sh ` + marker, Pwm: &pwm, Fan: persistence.NewFanOriginalStateFan(cfg, "")}
}

// The saved configs of cmd and file fans in a database that others can write are never used: such a database could
// make fan2go run any command, or write any file, as root. Their saved states are kept. hwmon fans are still handed
// back: the database can only make fan2go touch a fan.
func TestHandBackFansOfEarlierRun_DbWritableByOthers_SkipsCmdAndFileFans(t *testing.T) {
	// GIVEN: the saved states of a cmd, a file and an hwmon fan. The cmd fan would run its command if it was created.
	created := recordCreatedHandBackFans(t, true)
	marker := filepath.Join(t.TempDir(), "ran")
	filePath, fileState := fileFanState(t, "file", 30, 120)
	chip := newFakeHwmonChip(t, "it87", "it87", "devices/platform/it87")
	useHwmonChips(t, chip)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"cmd": markerCmdFanState(t, marker), "file": fileState, "hwmon": savedHwmonState(chip, "it87"),
	})
	require.NoError(t, os.Chmod(dbPath, 0o666))

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN: only the hwmon fan is created and handed back, the states of the others are kept
	assert.Equal(t, []string{"hwmon"}, *created)
	assert.NoFileExists(t, marker)
	assert.Equal(t, "30", readFile(t, filePath))
	assert.Equal(t, "2", readFile(t, chip.pwmEnable))
	states := savedStates(t, pers)
	assert.Contains(t, states, "cmd")
	assert.Contains(t, states, "file")
	assert.NotContains(t, states, "hwmon")
}

// Others can write the directory of the database: they could replace the database file. Its saved configs of cmd and
// file fans are not used.
func TestHandBackFansOfEarlierRun_DbDirectoryWritableByOthers_SkipsCmdAndFileFans(t *testing.T) {
	// GIVEN
	created := recordCreatedHandBackFans(t, true)
	marker := filepath.Join(t.TempDir(), "ran")
	filePath, fileState := fileFanState(t, "file", 30, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"cmd": markerCmdFanState(t, marker), "file": fileState,
	})
	require.NoError(t, os.Chmod(filepath.Dir(dbPath), 0o777))

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Empty(t, *created)
	assert.NoFileExists(t, marker)
	assert.Equal(t, "30", readFile(t, filePath))
	assert.Len(t, savedStates(t, pers), 2)
}

// A database of the user fan2go runs as (here: not root), not writable by others, passes the check: the cmd and file
// fans are handed back, the command runs.
func TestHandBackFansOfEarlierRun_DbOfTheUserFan2goRunsAs_HandsBackCmdAndFileFans(t *testing.T) {
	// GIVEN
	created := recordCreatedHandBackFans(t, true)
	marker := filepath.Join(t.TempDir(), "ran")
	filePath, fileState := fileFanState(t, "file", 30, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"cmd": markerCmdFanState(t, marker), "file": fileState,
	})

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN
	assert.Equal(t, []string{"cmd", "file"}, *created)
	assert.FileExists(t, marker)
	assert.Equal(t, "120", readFile(t, filePath))
	assert.Empty(t, savedStates(t, pers))
}

// Every hand back creates its fan with createFanFromSavedConfig, which checks the result of the permission check of
// the database. Only hwmon and nvidia fans are created from a saved config that wasn't read from a trusted database.
func TestCreateFanFromSavedConfig_OnlyHwmonAndNvidiaFromAnUntrustedDatabase(t *testing.T) {
	created := recordCreatedHandBackFans(t, false)
	_, fileState := fileFanState(t, "file", 30, 120)
	chip := newFakeHwmonChip(t, "it87", "it87", "devices/platform/it87")
	getChips := func() []*hwmon.HwMonController { return []*hwmon.HwMonController{chip.controller} }

	// a state that wasn't read by the persistence (Trusted unset), and one that failed the check
	untrustedFile := fileState
	untrustedFile.UntrustedReason = errors.New("others have write permission")
	for name, state := range map[string]persistence.FanOriginalState{"unchecked": fileState, "check failed": untrustedFile} {
		_, err := createFanFromSavedConfig("file", state, getChips)
		assert.ErrorIs(t, err, persistence.ErrUntrustedDatabase, name)
	}
	// a file fan config that also names an hwmon device is no hwmon fan
	mixed := fileState
	mixed.Fan = &persistence.FanOriginalStateFan{Version: fileState.Fan.Version, File: fileState.Fan.File,
		HwMon: savedHwmonState(chip, "it87").Fan.HwMon}
	_, err := createFanFromSavedConfig("file", mixed, getChips)
	assert.ErrorIs(t, err, persistence.ErrUntrustedDatabase)
	assert.Empty(t, *created)

	// hwmon: created
	_, err = createFanFromSavedConfig("hwmon", savedHwmonState(chip, "it87"), getChips)
	assert.NoError(t, err)
	// trusted file fan: created
	fileState.Trusted = true
	_, err = createFanFromSavedConfig("file", fileState, getChips)
	assert.NoError(t, err)
	assert.Equal(t, []string{"hwmon", "file"}, *created)
}

// The startup with a database that fails the check: a configured fan whose controller uses its saved state is still
// set to it (the fan of the config is used, not the saved config), a fan that is not configured anymore is not
// handed back from the saved config.
func TestStartDaemon_UntrustedDb_AdoptsConfiguredFansAndSkipsOthers(t *testing.T) {
	// GIVEN
	fanPath, state := fileFanState(t, "fan", 0, 120)
	removedPath, removedState := fileFanState(t, "removed", 0, 150)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state, "removed": removedState})
	require.NoError(t, os.Chmod(dbPath, 0o666))
	useValidDaemonConfig(t, dbPath, fanPath)

	// WHEN
	_, _, _, err := startDaemon(pers, configuredFanIds(configuration.CurrentConfig.Fans))

	// THEN
	require.NoError(t, err)
	assert.Equal(t, "120", readFile(t, fanPath), "adopted: set to its original state")
	assert.Equal(t, "0", readFile(t, removedPath), "not handed back from the untrusted database")
	states := savedStates(t, pers)
	assert.Contains(t, states, "fan")
	assert.Contains(t, states, "removed")
}

// The hand back on exit with a database that fails the check doesn't use the saved config of a file fan either.
func TestHandBackSavedFanStatesOnExit_UntrustedDb_SkipsFileFans(t *testing.T) {
	keepCurrentConfig(t)
	// GIVEN
	path, state := fileFanState(t, "fan", 0, 120)
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})
	require.NoError(t, os.Chmod(dbPath, 0o666))
	configuration.CurrentConfig = configuration.Configuration{}

	// WHEN
	handBackSavedFanStatesOnExit(pers, map[string]bool{"fan": true})

	// THEN
	assert.Equal(t, "0", readFile(t, path))
	assert.Contains(t, savedStates(t, pers), "fan")
}

// Another process holds the lock of the database: the daemon doesn't start and asks to stop the other process. A
// restart may help (the other process may finish), so it is not a config error.
func TestRunDaemon_DatabaseLockedByAnotherProcess(t *testing.T) {
	// GIVEN
	fanPath := filepath.Join(t.TempDir(), "fan_pwm")
	writeFile(t, fanPath, "80")
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	useValidDaemonConfig(t, dbPath, fanPath)
	release, err := persistence.AcquireProcessLock(dbPath)
	require.NoError(t, err)
	defer release()

	// WHEN
	err = runDaemon(context.Background(), fakeSignals())

	// THEN
	require.Error(t, err)
	var locked *persistence.ProcessLockedError
	assert.ErrorAs(t, err, &locked)
	assert.Contains(t, err.Error(), "stop it first")
	assert.False(t, configuration.IsConfigError(err), "%v", err)
	assert.Equal(t, "80", readFile(t, fanPath))
}

// The database was written by a newer fan2go (a newer format version): the daemon doesn't start and doesn't touch the
// fans or the database. A restart can't help, so it is a config error (systemd doesn't restart fan2go).
func TestRunDaemon_NewerDatabaseFormat_IsAConfigError(t *testing.T) {
	// GIVEN
	fanPath := filepath.Join(t.TempDir(), "fan_pwm")
	writeFile(t, fanPath, "80")
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	useValidDaemonConfig(t, dbPath, fanPath)
	db, err := bolt.Open(dbPath, 0600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(persistence.BucketMeta))
		if err != nil {
			return err
		}
		return b.Put([]byte("formatVersion"), []byte("999"))
	}))
	require.NoError(t, db.Close())

	// WHEN
	err = runDaemon(context.Background(), fakeSignals())

	// THEN
	require.Error(t, err)
	assert.ErrorIs(t, err, persistence.ErrUnsupportedFormat)
	assert.True(t, configuration.IsConfigError(err), "%v", err)
	assert.Equal(t, "80", readFile(t, fanPath))
}

// The directory of dbPath isn't writable (or can't be created): the daemon doesn't start, with a config error that
// names the directory instead of asking to stop another process.
func TestRunDaemon_DatabaseDirectoryNotWritable_IsAConfigError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories")
	}
	tests := []struct {
		name   string
		dbPath func(readOnlyDir string) string
	}{
		{"existing directory", func(dir string) string { return filepath.Join(dir, "fan2go.db") }},
		{"directory to create", func(dir string) string { return filepath.Join(dir, "sub", "fan2go.db") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			fanPath := filepath.Join(t.TempDir(), "fan_pwm")
			writeFile(t, fanPath, "80")
			readOnlyDir := t.TempDir()
			require.NoError(t, os.Chmod(readOnlyDir, 0o555))
			t.Cleanup(func() { _ = os.Chmod(readOnlyDir, 0o755) })
			dbPath := tt.dbPath(readOnlyDir)
			useValidDaemonConfig(t, dbPath, fanPath)

			// WHEN
			err := runDaemon(context.Background(), fakeSignals())

			// THEN
			require.Error(t, err)
			assert.True(t, configuration.IsConfigError(err), "%v", err)
			assert.ErrorIs(t, err, os.ErrPermission)
			assert.NotContains(t, err.Error(), "stop it first")
			assert.Contains(t, err.Error(), filepath.Dir(dbPath))
			assert.Contains(t, err.Error(), "ReadWritePaths="+filepath.Dir(dbPath))
			// systemd can't set up ReadWritePaths= for a directory that doesn't exist
			assert.Contains(t, err.Error(), "sudo mkdir -p "+filepath.Dir(dbPath))
			assert.Equal(t, "80", readFile(t, fanPath))
		})
	}
}

// A read-only file system (e.g. ProtectSystem=strict of the systemd unit) and permission errors are config errors,
// other errors (e.g. a full disk) are not, since a restart may help.
func TestDatabaseAccessError(t *testing.T) {
	keepCurrentConfig(t)
	configuration.CurrentConfig = configuration.Configuration{DbPath: "/srv/fan2go/fan2go.db"}

	for _, errno := range []syscall.Errno{syscall.EROFS, syscall.EACCES, syscall.EPERM} {
		err := databaseAccessError(fmt.Errorf("unable to start: %w", &os.PathError{Op: "open", Path: "/srv/fan2go/fan2go.db.lock", Err: errno}))
		assert.True(t, configuration.IsConfigError(err), "%v", errno)
		assert.ErrorIs(t, err, errno)
		assert.Contains(t, err.Error(), "(/srv/fan2go)")
		assert.Contains(t, err.Error(), "ReadWritePaths=")
	}

	err := databaseAccessError(fmt.Errorf("unable to start: %w", &os.PathError{Op: "open", Path: "/srv/fan2go/fan2go.db.lock", Err: syscall.ENOSPC}))
	assert.False(t, configuration.IsConfigError(err))
	assert.NotContains(t, err.Error(), "ReadWritePaths=")
}
