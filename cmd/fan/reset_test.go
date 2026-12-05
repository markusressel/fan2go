package fan

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveOriginalState saves the original state of a file fan with the PWM file pwmPath under id, as a run that was
// killed while it controlled the fan would have left it.
func saveOriginalState(t *testing.T, dbDir string, id string, pwmPath string, originalPwm int) persistence.Persistence {
	t.Helper()
	cfg := configuration.FanConfig{ID: id, File: &configuration.FileFanConfig{Path: pwmPath}}
	return saveOriginalStateOf(t, dbDir, cfg, persistence.FanOriginalState{Hardware: "file:" + pwmPath, Pwm: &originalPwm})
}

// saveOriginalStateOf saves state, with the fan config cfg, as the saved original state of the fan cfg.ID.
func saveOriginalStateOf(t *testing.T, dbDir string, cfg configuration.FanConfig, state persistence.FanOriginalState) persistence.Persistence {
	t.Helper()
	p := persistence.NewPersistence(filepath.Join(dbDir, "fan2go.db"))
	require.NoError(t, p.Init())
	state.Fan = persistence.NewFanOriginalStateFan(cfg, "")
	require.NoError(t, p.SaveFanOriginalState(cfg.ID, state))
	return p
}

func hasOriginalState(t *testing.T, p persistence.Persistence, id string) bool {
	t.Helper()
	states, err := p.LoadFanOriginalStates()
	require.NoError(t, err)
	_, ok := states[id]
	return ok
}

// fan reset hands a fan with a saved original state back to it, and deletes the state with the analysis data.
func TestFanReset_SavedOriginalState_HandsTheFanBackAndDeletesIt(t *testing.T) {
	// GIVEN: the killed run left the fan at 50, its original PWM was 120
	dbDir := t.TempDir()
	pwmPath := useFileFanConfig(t, dbDir)
	p := saveOriginalState(t, dbDir, "file_fan", pwmPath, 120)
	require.NoError(t, p.SaveFanPwmMap("file_fan", make([]int, 256)))

	// WHEN
	require.NoError(t, resetCmd.RunE(resetCmd, []string{}))

	// THEN
	assert.Equal(t, "120", readPwm(t, pwmPath))
	assert.False(t, hasOriginalState(t, p, "file_fan"))
	_, err := p.LoadFanPwmMap("file_fan")
	assert.Error(t, err, "the analysis data is deleted too")
}

// The saved state of a fan that is not configured anymore, and that can't be handed back (here: its PWM file is gone),
// would be kept and warned about on every start: fan reset deletes it.
func TestFanReset_FanNotConfiguredAnymore_DeletesItsSavedState(t *testing.T) {
	// GIVEN
	dbDir := t.TempDir()
	useFileFanConfig(t, dbDir)
	p := saveOriginalState(t, dbDir, "removed", filepath.Join(t.TempDir(), "missing", "pwm"), 120)
	fanId = "removed"

	// WHEN
	require.NoError(t, resetCmd.RunE(resetCmd, []string{}))

	// THEN
	assert.False(t, hasOriginalState(t, p, "removed"))
}

func TestFanReset_FanNotConfiguredAndNoSavedState_Fails(t *testing.T) {
	dbDir := t.TempDir()
	useFileFanConfig(t, dbDir)
	fanId = "unknown"

	err := resetCmd.RunE(resetCmd, []string{})

	assert.ErrorIs(t, err, errFanNotConfigured)
}

func TestFanReset_DaemonRunning_RefusesAndKeepsTheSavedState(t *testing.T) {
	// GIVEN
	dbDir := t.TempDir()
	pwmPath := useFileFanConfig(t, dbDir)
	p := saveOriginalState(t, dbDir, "file_fan", pwmPath, 120)
	holdDaemonLock(t, dbDir)

	// WHEN
	err := resetCmd.RunE(resetCmd, []string{})

	// THEN
	assert.ErrorContains(t, err, "Stop it first")
	assert.Equal(t, "50", readPwm(t, pwmPath))
	assert.True(t, hasOriginalState(t, p, "file_fan"))
}

// The original PWM is unknown, and the saved onExit.speed is mapped through the saved pwmMap (not the identity): reset
// hands the fan back before it deletes the analysis data, so the mapped value is written.
func TestFanReset_UnknownOriginalPwm_WritesOnExitSpeedThroughTheSavedPwmMap(t *testing.T) {
	// GIVEN
	dbDir := t.TempDir()
	pwmPath := useFileFanConfig(t, dbDir)
	speed := 100
	cfg := configuration.FanConfig{ID: "file_fan", File: &configuration.FileFanConfig{Path: pwmPath},
		ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Speed: &speed}}}
	p := saveOriginalStateOf(t, dbDir, cfg, persistence.FanOriginalState{Hardware: "file:" + pwmPath})
	halved := make([]int, 256)
	for i := range halved {
		halved[i] = i / 2
	}
	require.NoError(t, p.SaveFanPwmMap("file_fan", halved))

	// WHEN
	require.NoError(t, resetCmd.RunE(resetCmd, []string{}))

	// THEN
	assert.Equal(t, "50", readPwm(t, pwmPath))
	assert.False(t, hasOriginalState(t, p, "file_fan"))
}

// A configured hwmon fan whose device is gone: its saved state would be kept and warned about on every start. reset
// deletes it, and reports that it can't find the fan for the analysis data.
func TestFanReset_ConfiguredHwmonFanNotFound_DeletesItsSavedStateAndFails(t *testing.T) {
	// GIVEN
	dbDir := t.TempDir()
	useConfigFile(t, fmt.Sprintf(`
dbPath: %s
fans:
  - id: missing_fan
    hwmon:
      platform: fan2go-test-platform-that-does-not-exist
      rpmChannel: 1
    curve: curve
sensors:
  - id: sensor
    file:
      path: /tmp/fan2go-test-sensor
curves:
  - id: curve
    linear:
      sensor: sensor
      min: 40
      max: 80
`, filepath.Join(dbDir, "fan2go.db")))
	previousFanId := fanId
	fanId = "missing_fan"
	t.Cleanup(func() { fanId = previousFanId })
	pwm := 120
	cfg := configuration.FanConfig{ID: "missing_fan", HwMon: &configuration.HwMonFanConfig{
		Platform: "fan2go-test-platform-that-does-not-exist", RpmChannel: 1, PwmChannel: 1}}
	p := saveOriginalStateOf(t, dbDir, cfg, persistence.FanOriginalState{
		Hardware: "hwmon:fan2go-test-platform-that-does-not-exist/0/pwm1", Pwm: &pwm})

	// WHEN
	err := resetCmd.RunE(resetCmd, []string{})

	// THEN
	assert.ErrorContains(t, err, "couldn't find the hwmon fan")
	assert.False(t, hasOriginalState(t, p, "missing_fan"))
}

// The database fails the permission check (others can write its directory): reset doesn't use the saved configs of
// cmd and file fans in it (the command doesn't run, the file isn't written), but deletes the states, as asked.
func TestFanReset_UntrustedDatabase_DoesNotUseSavedCmdOrFileConfigButDeletesTheState(t *testing.T) {
	if ok, err := util.CheckFilePermissionsForExecution("/bin/sh"); !ok {
		t.Skipf("/bin/sh can't be used for the test: %v", err)
	}
	// GIVEN: saved states of a cmd fan and a file fan that are not configured anymore
	dbDir := t.TempDir()
	useFileFanConfig(t, dbDir)
	marker := filepath.Join(t.TempDir(), "ran")
	cmdCfg := configuration.FanConfig{ID: "cmd", Cmd: &configuration.CmdFanConfig{
		SetPwm: &configuration.ExecConfig{Exec: "/bin/sh", Args: []string{"-c", `touch "$1"`, "sh", marker}}}}
	pwm := 120
	p := saveOriginalStateOf(t, dbDir, cmdCfg, persistence.FanOriginalState{
		Hardware: `cmd:/bin/sh -c touch "$1" sh ` + marker, Pwm: &pwm})
	filePath := filepath.Join(t.TempDir(), "pwm")
	require.NoError(t, os.WriteFile(filePath, []byte("30"), 0o600))
	saveOriginalState(t, dbDir, "file", filePath, 120)
	require.NoError(t, os.Chmod(dbDir, 0o777))

	for _, id := range []string{"cmd", "file"} {
		// WHEN
		fanId = id
		require.NoError(t, resetCmd.RunE(resetCmd, []string{}), id)

		// THEN
		assert.False(t, hasOriginalState(t, p, id), id)
	}
	assert.NoFileExists(t, marker)
	assert.Equal(t, "30", readPwm(t, filePath))
}
