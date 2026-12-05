package internal

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fileFanState returns a file fan config whose PWM file contains pwm, and the saved original state of that fan
// with the original PWM originalPwm, like a run that was killed while it controlled the fan saves it.
func fileFanState(t *testing.T, id string, pwm int, originalPwm int) (string, persistence.FanOriginalState) {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+"_pwm")
	writePwmFile(t, path, pwm)
	saved := persistence.FanOriginalStateFan{File: &configuration.FileFanConfig{Path: path}}
	return path, persistence.FanOriginalState{Hardware: "file:" + path, Pwm: &originalPwm, Fan: &saved}
}

func writePwmFile(t *testing.T, path string, pwm int) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(strconv.Itoa(pwm)), 0o600))
}

func readPwmFile(t *testing.T, path string) string {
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

// noHwmonFans makes the hand back find no hwmon device, instead of scanning the hwmon chips of the machine.
func noHwmonFans(t *testing.T) {
	previous := createFanForHandBack
	createFanForHandBack = func(cfg configuration.FanConfig, getChips func() []*hwmon.HwMonController) (fans.Fan, error) {
		if cfg.HwMon != nil {
			return nil, errors.New("no hwmon fan matched")
		}
		return previous(cfg, getChips)
	}
	t.Cleanup(func() { createFanForHandBack = previous })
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
	assert.Equal(t, "120", readPwmFile(t, path))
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
	assert.Equal(t, "255", readPwmFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

func TestHandBackFansOfEarlierRun_OnExitOfTheSavedConfigApplies(t *testing.T) {
	// GIVEN: the killed run was configured with onExit.speed: 200
	path, state := fileFanState(t, "fan", 30, 120)
	speed := 200
	state.Fan.OnExit = &persistence.FanOriginalStateOnExit{Speed: &speed}
	dbPath, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	HandBackFansOfEarlierRun(dbPath, nil)

	// THEN: like on exit (without the pwmMap, which isn't known here)
	assert.Equal(t, "200", readPwmFile(t, path))
	assert.Empty(t, savedStates(t, pers))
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
	assert.Equal(t, "30", readPwmFile(t, path))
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

// A run is killed while it controls a fan, and the fan is removed from the config (or renamed) before the next
// start: the fan is handed back before its saved state is deleted.
func TestHandBackSavedFanStates_CrashThenFanRemovedFromConfig_RestoresTheFan(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "removed", 30, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"removed": state})

	// WHEN: started with a config without the fan (e.g. it was renamed to "renamed")
	handBackSavedFanStates(pers, map[string]bool{"renamed": true})

	// THEN
	assert.Equal(t, "120", readPwmFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

func TestHandBackSavedFanStates_ConfiguredFan_IsRestoredBeforeItsControllerStarts(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 120)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"fan": true})

	// THEN: the controller then takes the restored state as the original one
	assert.Equal(t, "120", readPwmFile(t, path))
	assert.Empty(t, savedStates(t, pers))
}

func TestHandBackSavedFanStates_DeviceNotFound(t *testing.T) {
	noHwmonFans(t)
	hwmonState := func(platform string) persistence.FanOriginalState {
		pwm := 120
		return persistence.FanOriginalState{
			Hardware: "hwmon:" + platform + "/1/pwm1",
			Pwm:      &pwm,
			Fan: &persistence.FanOriginalStateFan{HwMon: &configuration.HwMonFanConfig{
				Platform: platform, Index: 1, RpmChannel: 1, PwmChannel: 1}},
		}
	}
	// GIVEN: the hwmon chips of the fans weren't found (e.g. the driver isn't loaded yet)
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"late": hwmonState("nct6798"),
		"gone": hwmonState("it8665"),
	})

	// WHEN: "late" is configured, "gone" isn't
	handBackSavedFanStates(pers, map[string]bool{"late": true})

	// THEN: the state of the configured fan is kept for the next start or its controller,
	// the one of the fan that is neither configured nor found is deleted
	states := savedStates(t, pers)
	assert.Contains(t, states, "late")
	assert.NotContains(t, states, "gone")
}

func TestHandBackSavedFanStates_DeviceNotFound_ConfigUnknown_KeepsTheState(t *testing.T) {
	noHwmonFans(t)
	pwm := 120
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"fan": {Hardware: "hwmon:nct6798/1/pwm1", Pwm: &pwm, Fan: &persistence.FanOriginalStateFan{
			HwMon: &configuration.HwMonFanConfig{Platform: "nct6798", Index: 1, PwmChannel: 1}}},
	})

	// WHEN
	handBackSavedFanStates(pers, nil)

	// THEN
	assert.Contains(t, savedStates(t, pers), "fan")
}

// The fan found with the saved config is not the device the state was saved for: it is not touched.
func TestHandBackSavedFanStates_OtherHardware_IsNotTouched(t *testing.T) {
	// GIVEN
	path, state := fileFanState(t, "fan", 30, 120)
	state.Hardware = "file:/somewhere/else"
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{"fan": state})

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"fan": true})

	// THEN
	assert.Equal(t, "30", readPwmFile(t, path))
	assert.Contains(t, savedStates(t, pers), "fan")
}

// States saved by older versions don't contain the fan config: they are left to the controller of a configured
// fan, the ones of other fans are deleted (with a warning) like before.
func TestHandBackSavedFanStates_StatesWithoutFanConfig(t *testing.T) {
	// GIVEN
	_, pers := newHandBackTestDb(t, map[string]persistence.FanOriginalState{
		"cpu":     {Hardware: "file:/cpu"},
		"removed": {Hardware: "file:/removed"},
	})

	// WHEN
	handBackSavedFanStates(pers, map[string]bool{"cpu": true})

	// THEN
	assert.Equal(t, map[string]persistence.FanOriginalState{"cpu": {Hardware: "file:/cpu"}}, savedStates(t, pers))
}
