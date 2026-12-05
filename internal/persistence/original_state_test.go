package persistence

import (
	"errors"
	berrors "go.etcd.io/bbolt/errors"
	"os"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

func intPtr(v int) *int { return &v }

func TestPersistence_FanOriginalState_SaveLoadDelete(t *testing.T) {
	// GIVEN
	p, _ := newTempPersistence(t)
	state := FanOriginalState{
		Hardware:             "hwmon:nct6798/0/pwm1",
		ControlMode:          intPtr(2),
		AutomaticControlMode: intPtr(5),
		Pwm:                  intPtr(120),
	}

	// WHEN
	_, err := p.LoadFanOriginalState("cpu")
	// THEN
	assert.ErrorIs(t, err, os.ErrNotExist)

	// WHEN
	require.NoError(t, p.SaveFanOriginalState("cpu", state))
	require.NoError(t, p.SaveFanOriginalState("gpu", FanOriginalState{Hardware: "nvidia:x/0"}))
	loaded, err := p.LoadFanOriginalState("cpu")
	// THEN
	require.NoError(t, err)
	assert.Equal(t, state, loaded)
	all, err := p.LoadFanOriginalStates()
	require.NoError(t, err)
	assert.Equal(t, map[string]FanOriginalState{"cpu": state, "gpu": {Hardware: "nvidia:x/0"}}, all)

	// WHEN
	require.NoError(t, p.DeleteFanOriginalState("cpu"))
	require.NoError(t, p.DeleteFanOriginalState("cpu"), "deleting a missing entry is a no-op")
	// THEN
	_, err = p.LoadFanOriginalState("cpu")
	assert.ErrorIs(t, err, os.ErrNotExist)
	all, err = p.LoadFanOriginalStates()
	require.NoError(t, err)
	assert.Len(t, all, 1)
}

func TestPersistence_FanOriginalState_NoBucket(t *testing.T) {
	p, _ := newTempPersistence(t)

	all, err := p.LoadFanOriginalStates()
	require.NoError(t, err)
	assert.Empty(t, all)
	assert.NoError(t, p.DeleteFanOriginalState("cpu"))
}

func TestPersistence_LoadFanOriginalState_CorruptData(t *testing.T) {
	for name, value := range map[string]string{
		"not json":     "{",
		"invalid pwm":  `{"hardware":"x","controlMode":2,"pwm":300}`,
		"invalid mode": `{"hardware":"x","controlMode":-1,"pwm":10}`,
		"driver mode":  `{"hardware":"x","controlMode":5,"pwm":10}`,
	} {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p, dbPath := newTempPersistence(t)
			putRaw(t, dbPath, BucketFanOriginalState, "cpu", []byte(value))
			putRaw(t, dbPath, BucketFanOriginalState, "gpu", []byte(`{"hardware":"y","controlMode":null,"pwm":null}`))

			// WHEN
			_, err := p.LoadFanOriginalState("cpu")
			// THEN: reported as corrupt and deleted
			assert.ErrorIs(t, err, ErrCorruptData)
			assert.True(t, IsMissingOrCorrupt(err))
			assert.Nil(t, getRaw(t, dbPath, BucketFanOriginalState, "cpu"))

			// WHEN
			putRaw(t, dbPath, BucketFanOriginalState, "cpu", []byte(value))
			all, err := p.LoadFanOriginalStates()
			// THEN: the corrupt entry is skipped and deleted
			require.NoError(t, err)
			assert.Equal(t, map[string]FanOriginalState{"gpu": {Hardware: "y"}}, all)
			assert.Nil(t, getRaw(t, dbPath, BucketFanOriginalState, "cpu"))
		})
	}
}

func TestPersistence_FanOriginalState_LockedDatabase(t *testing.T) {
	// GIVEN: another process holds the database
	p, dbPath := newTempPersistence(t)
	require.NoError(t, p.SaveFanOriginalState("cpu", FanOriginalState{Hardware: "x"}))
	db, err := bolt.Open(dbPath, 0600, nil)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	oldTimeout := originalStateDbTimeout
	originalStateDbTimeout = 10 * time.Millisecond
	defer func() { originalStateDbTimeout = oldTimeout }()

	// WHEN
	_, loadErr := p.LoadFanOriginalState("cpu")
	saveErr := p.SaveFanOriginalState("cpu", FanOriginalState{})
	deleteErr := p.DeleteFanOriginalState("cpu")

	// THEN: an error that doesn't mean "missing"
	for _, err := range []error{loadErr, saveErr, deleteErr} {
		assert.Error(t, err)
		assert.False(t, IsMissingOrCorrupt(err))
		assert.True(t, errors.Is(err, berrors.ErrTimeout), "%v", err)
	}
}

// The fan config saved with the state must be decodable: an entry that can't be decoded is deleted as corrupt.
func TestPersistence_FanOriginalState_FanConfigRoundTrip(t *testing.T) {
	mode := configuration.ControlModeValue("auto")
	speed := 200
	timeout := 3 * time.Second
	tests := map[string]configuration.FanConfig{
		"hwmon, onExit restore": {ID: "hwmon", HwMon: &configuration.HwMonFanConfig{Platform: "nct6798-isa-.*", Index: 2, RpmChannel: 2, PwmChannel: 3},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{Restore: &configuration.OnExitRestoreConfig{}}}},
		"nvidia, onExit none": {ID: "nvidia", Nvidia: &configuration.NvidiaFanConfig{Device: "nvidia-10DE2489-0800", Index: 1},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}}},
		"file, onExit mode and speed": {ID: "file", File: &configuration.FileFanConfig{Path: "/tmp/pwm", RpmPath: "/tmp/rpm"},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{ControlMode: &mode, Speed: &speed}}},
		"cmd": {ID: "cmd", Cmd: &configuration.CmdFanConfig{
			SetPwm: &configuration.ExecConfig{Exec: "/usr/bin/set", Args: []string{"--pwm", "%pwm%"}, Timeout: timeout},
			GetPwm: &configuration.ExecConfig{Exec: "/usr/bin/get"}}},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p, _ := newTempPersistence(t)
			state := FanOriginalState{Hardware: "key", Pwm: intPtr(120), Fan: NewFanOriginalStateFan(cfg)}

			// WHEN
			require.NoError(t, p.SaveFanOriginalState(cfg.ID, state))
			loaded, err := p.LoadFanOriginalState(cfg.ID)

			// THEN
			require.NoError(t, err)
			assert.Equal(t, state, loaded)
			restored := loaded.Fan.FanConfig(cfg.ID)
			assert.Equal(t, cfg.HwMon, restored.HwMon)
			assert.Equal(t, cfg.Nvidia, restored.Nvidia)
			assert.Equal(t, cfg.File, restored.File)
			assert.Equal(t, cfg.Cmd, restored.Cmd)
			if cfg.ControlMode != nil && cfg.ControlMode.OnExit.Restore == nil {
				assert.Equal(t, cfg.ControlMode, restored.ControlMode)
			} else {
				// restore is the default
				assert.Nil(t, restored.ControlMode)
			}
		})
	}
}

func TestNewFanOriginalStateFan_LeavesOutResolvedHwmonPaths(t *testing.T) {
	saved := NewFanOriginalStateFan(configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{
		Platform: "nct6798", Index: 1, RpmChannel: 1, PwmChannel: 1,
		SysfsPath: "/sys/class/hwmon/hwmon3", PwmPath: "/sys/class/hwmon/hwmon3/pwm1"}})
	assert.Equal(t, &configuration.HwMonFanConfig{Platform: "nct6798", Index: 1, RpmChannel: 1, PwmChannel: 1}, saved.HwMon)
}
