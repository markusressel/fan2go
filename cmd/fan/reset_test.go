package fan

import (
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveOriginalState saves the original state of a file fan with the PWM file pwmPath under id, as a run that was
// killed while it controlled the fan would have left it.
func saveOriginalState(t *testing.T, dbDir string, id string, pwmPath string, originalPwm int) persistence.Persistence {
	t.Helper()
	p := persistence.NewPersistence(filepath.Join(dbDir, "fan2go.db"))
	require.NoError(t, p.Init())
	cfg := configuration.FanConfig{ID: id, File: &configuration.FileFanConfig{Path: pwmPath}}
	require.NoError(t, p.SaveFanOriginalState(id, persistence.FanOriginalState{Hardware: "file:" + pwmPath,
		Pwm: &originalPwm, Fan: persistence.NewFanOriginalStateFan(cfg, "")}))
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
