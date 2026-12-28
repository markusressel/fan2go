package persistence

import (
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

// The fan config saved with the state survives a save and a load, for every fan type, and gives back the parts of
// the config that are saved.
func TestPersistence_FanOriginalState_FanConfigRoundTrip(t *testing.T) {
	mode := configuration.ControlModeValue("auto")
	speed := 200
	linear := configuration.PwmMapLinearConfig{0: 0, 255: 100}
	values := configuration.PwmMapValuesConfig{0: 0, 50: 170, 255: 255}
	quirksDisabled := &configuration.QuirksConfig{}
	quirksDisabled.Enabled.Value = false
	quirksDisabled.Enabled.Present = true
	tests := map[string]configuration.FanConfig{
		"hwmon, onExit restore, quirks disabled": {
			HwMon: &configuration.HwMonFanConfig{Platform: "nct6798-isa-.*", Index: 2, RpmChannel: 2, PwmChannel: 3},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{
				Restore: &configuration.OnExitRestoreConfig{}}},
			Quirks: quirksDisabled,
		},
		"nvidia, onExit none": {
			Nvidia:      &configuration.NvidiaFanConfig{Device: "nvidia-10DE2489-0800", Index: 1},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}},
		},
		"file, onExit mode and speed, pwmMap values": {
			File:        &configuration.FileFanConfig{Path: "/tmp/pwm", RpmPath: "/tmp/rpm"},
			ControlMode: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{ControlMode: &mode, Speed: &speed}},
			PwmMap:      &configuration.PwmMapConfig{Values: &values},
		},
		"cmd with timeouts, pwmMap linear": {
			Cmd: &configuration.CmdFanConfig{
				SetPwm: &configuration.ExecConfig{Exec: "/usr/bin/set", Args: []string{"--pwm", "%pwm%"}, Timeout: configuration.UnitDuration(5 * time.Second)},
				GetPwm: &configuration.ExecConfig{Exec: "/usr/bin/get", Timeout: configuration.UnitDuration(1500 * time.Millisecond)},
				GetRpm: &configuration.ExecConfig{Exec: "/usr/bin/rpm"},
			},
			PwmMap: &configuration.PwmMapConfig{Linear: &linear},
		},
		"cmd with mode commands": {
			Cmd: &configuration.CmdFanConfig{
				SetPwm:  &configuration.ExecConfig{Exec: "/usr/bin/set", Args: []string{"--pwm", "%pwm%"}},
				SetMode: &configuration.ExecConfig{Exec: "/usr/bin/mode", Args: []string{"%mode%"}, RunAsRoot: true},
				GetMode: &configuration.ExecConfig{Exec: "/usr/bin/mode"},
			},
		},
		"pwmMap identity": {
			File:   &configuration.FileFanConfig{Path: "/tmp/pwm"},
			PwmMap: &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
		},
		"pwmMap autodetect": {
			File:   &configuration.FileFanConfig{Path: "/tmp/pwm"},
			PwmMap: &configuration.PwmMapConfig{Autodetect: &configuration.PwmMapAutodetectConfig{}},
		},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			cfg.ID = "fan"
			p, _ := newTempPersistence(t)
			state := FanOriginalState{Hardware: "key", Pwm: intPtr(120), Fan: NewFanOriginalStateFan(cfg, "")}

			// WHEN
			require.NoError(t, p.SaveFanOriginalState(cfg.ID, state))
			loaded, err := p.LoadFanOriginalState(cfg.ID)

			// THEN
			require.NoError(t, err)
			state.Trusted = true // a database of the user fan2go runs as, see CheckDatabaseTrust
			assert.Equal(t, state, loaded)
			restored := loaded.Fan.FanConfig(cfg.ID)
			if cfg.ControlMode != nil && cfg.ControlMode.OnExit.Restore != nil {
				// restore is the default
				cfg.ControlMode = nil
			}
			assert.Equal(t, cfg, restored)
			assert.Equal(t, cfg.QuirksEnabled(), restored.QuirksEnabled())
		})
	}
}

func TestNewFanOriginalStateFan_SavesTheHwmonIdentityInsteadOfResolvedPaths(t *testing.T) {
	saved := NewFanOriginalStateFan(configuration.FanConfig{HwMon: &configuration.HwMonFanConfig{
		Platform: "nct6798", Index: 1, RpmChannel: 1, PwmChannel: 1, HwmonName: "nct6798", Modalias: "platform:nct6775",
		SysfsPath: "/sys/class/hwmon/hwmon3", PwmPath: "/sys/class/hwmon/hwmon3/pwm1"}}, "/sys/devices/platform/nct6775.656")
	assert.Equal(t, &FanOriginalStateHwMon{Platform: "nct6798", Index: 1, RpmChannel: 1, PwmChannel: 1,
		HwmonName: "nct6798", Modalias: "platform:nct6775", DevicePath: "/sys/devices/platform/nct6775.656"}, saved.HwMon)
}

func TestFanOriginalStateHwMon_IdentityMismatch(t *testing.T) {
	saved := FanOriginalStateHwMon{HwmonName: "nct6798", Modalias: "platform:nct6775", DevicePath: "/sys/devices/platform/nct6775.656"}
	assert.NoError(t, saved.IdentityMismatch("nct6798", "platform:nct6775", "/sys/devices/platform/nct6775.656"))
	assert.ErrorContains(t, saved.IdentityMismatch("it8665", "platform:nct6775", "/sys/devices/platform/nct6775.656"), "hwmon name")
	assert.ErrorContains(t, saved.IdentityMismatch("nct6798", "pci:x", "/sys/devices/platform/nct6775.656"), "modalias")
	assert.ErrorContains(t, saved.IdentityMismatch("nct6798", "platform:nct6775", "/sys/devices/platform/other"), "device path")
	// parts that weren't saved are not compared
	assert.NoError(t, FanOriginalStateHwMon{}.IdentityMismatch("it8665", "", ""))
}

// putRawOriginalState writes an entry as it is.
func putRawOriginalState(t *testing.T, p Persistence, dbPath string, key string, value string) {
	t.Helper()
	require.NoError(t, p.Init())
	db, err := bolt.Open(dbPath, 0o600, nil)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(BucketFanOriginalState))
		if err != nil {
			return err
		}
		return b.Put([]byte(key), []byte(value))
	}))
}

// A saved fan config that can't be read doesn't make the saved state unreadable: the entry is kept, without the fan
// config.
func TestPersistence_FanOriginalState_UnreadableFanConfig_KeepsTheState(t *testing.T) {
	tests := map[string]string{
		"wrong type":          `{"version":1,"cmd":{"setPwm":{"exec":"/usr/bin/set","timeoutMs":"5s"}}}`,
		"newer version":       `{"version":2,"file":{"path":"/tmp/pwm"}}`,
		"no version":          `{"file":{"path":"/tmp/pwm"}}`,
		"not an object":       `"fan"`,
		"older format (time)": `{"cmd":{"setPwm":{"exec":"/usr/bin/set","timeout":"5s"}}}`,
	}
	for name, fan := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p, dbPath := newTempPersistence(t)
			putRawOriginalState(t, p, dbPath, "fan", `{"hardware":"cmd:/usr/bin/set","controlMode":null,"pwm":120,"fan":`+fan+`}`)

			// WHEN
			loaded, err := p.LoadFanOriginalState("fan")
			all, allErr := p.LoadFanOriginalStates()

			// THEN
			require.NoError(t, err)
			expected := FanOriginalState{Hardware: "cmd:/usr/bin/set", Pwm: intPtr(120), FanUnreadable: true, Trusted: true}
			assert.Equal(t, expected, loaded)
			require.NoError(t, allErr)
			assert.Equal(t, map[string]FanOriginalState{"fan": expected}, all)
		})
	}
}
