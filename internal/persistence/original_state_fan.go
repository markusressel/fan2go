package persistence

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
)

// FanOriginalStateFanVersion is the version of the format of FanOriginalStateFan. A saved fan config with another
// version can't be read (see FanOriginalState.FanUnreadable).
const FanOriginalStateFanVersion = 1

// FanOriginalStateFan is the part of a fan config that is saved with its original state (see FanOriginalState.Fan):
// what is needed to find the device again and to hand it back. It has its own JSON types with explicit tags instead
// of the config types, whose decoding is made for the config file (YAML through viper): the saved format must not
// change with the config types.
type FanOriginalStateFan struct {
	Version int                     `json:"version"`
	HwMon   *FanOriginalStateHwMon  `json:"hwMon,omitempty"`
	Nvidia  *FanOriginalStateNvidia `json:"nvidia,omitempty"`
	File    *FanOriginalStateFile   `json:"file,omitempty"`
	Cmd     *FanOriginalStateCmd    `json:"cmd,omitempty"`
	OnExit  *FanOriginalStateOnExit `json:"onExit,omitempty"`
	PwmMap  *FanOriginalStatePwmMap `json:"pwmMap,omitempty"`
	Quirks  *FanOriginalStateQuirks `json:"quirks,omitempty"`
}

// FanOriginalStateHwMon is the config of an hwmon fan, and the identity of the device it was resolved to.
type FanOriginalStateHwMon struct {
	Platform   string `json:"platform"`
	Index      int    `json:"index"`
	RpmChannel int    `json:"rpmChannel"`
	PwmChannel int    `json:"pwmChannel"`
	// HwmonName is the content of the name file of the hwmon device
	HwmonName string `json:"hwmonName,omitempty"`
	// Modalias is the content of the device/modalias file of the hwmon device
	Modalias string `json:"modalias,omitempty"`
	// DevicePath is the resolved path of the device of the hwmon device (see hwmon.DevicePath)
	DevicePath string `json:"devicePath,omitempty"`
}

// FanOriginalStateNvidia is the config of an nvidia fan.
type FanOriginalStateNvidia struct {
	Device string `json:"device"`
	Index  int    `json:"index"`
}

// FanOriginalStateFile is the config of a file fan.
type FanOriginalStateFile struct {
	Path    string `json:"path"`
	RpmPath string `json:"rpmPath,omitempty"`
}

// FanOriginalStateCmd is the config of a cmd fan.
type FanOriginalStateCmd struct {
	SetPwm *FanOriginalStateExec `json:"setPwm,omitempty"`
	GetPwm *FanOriginalStateExec `json:"getPwm,omitempty"`
	GetRpm *FanOriginalStateExec `json:"getRpm,omitempty"`
	// SetMode and GetMode are needed to hand the fan back to the control mode it had
	SetMode *FanOriginalStateExec `json:"setMode,omitempty"`
	GetMode *FanOriginalStateExec `json:"getMode,omitempty"`
}

// FanOriginalStateExec is a command of a cmd fan.
type FanOriginalStateExec struct {
	Exec string   `json:"exec"`
	Args []string `json:"args,omitempty"`
	// TimeoutMs is the timeout in milliseconds, 0 for the default
	TimeoutMs int64 `json:"timeoutMs,omitempty"`
	// RunAsRoot is the runAsRoot of the command: without it, the command runs as the cmdUser
	RunAsRoot bool `json:"runAsRoot,omitempty"`
}

// FanOriginalStateOnExit is a controlMode.onExit other than restore (see configuration.OnExitConfig).
type FanOriginalStateOnExit struct {
	None  bool    `json:"none,omitempty"`
	Mode  *string `json:"mode,omitempty"`
	Speed *int    `json:"speed,omitempty"`
}

// FanOriginalStatePwmMap is the configured pwmMap (see configuration.PwmMapConfig).
type FanOriginalStatePwmMap struct {
	Autodetect bool        `json:"autodetect,omitempty"`
	Identity   bool        `json:"identity,omitempty"`
	Linear     map[int]int `json:"linear,omitempty"`
	Values     map[int]int `json:"values,omitempty"`
}

// FanOriginalStateQuirks is the quirks config of a fan.
type FanOriginalStateQuirks struct {
	Enabled bool `json:"enabled"`
}

// NewFanOriginalStateFan returns the part of cfg that is saved with the original state of the fan. The paths of
// hwmon fans that are resolved at runtime are left out: they may change between boots, and are resolved again
// from platform, index and channels. The identity of the hwmon device (name, modalias, device path) is saved, so a
// resolved device can be checked (devicePath is the resolved path of its device, see hwmon.DevicePath).
func NewFanOriginalStateFan(cfg configuration.FanConfig, devicePath string) *FanOriginalStateFan {
	saved := &FanOriginalStateFan{Version: FanOriginalStateFanVersion}
	if cfg.HwMon != nil {
		saved.HwMon = &FanOriginalStateHwMon{
			Platform:   cfg.HwMon.Platform,
			Index:      cfg.HwMon.Index,
			RpmChannel: cfg.HwMon.RpmChannel,
			PwmChannel: cfg.HwMon.PwmChannel,
			HwmonName:  cfg.HwMon.HwmonName,
			Modalias:   cfg.HwMon.Modalias,
			DevicePath: devicePath,
		}
	}
	if cfg.Nvidia != nil {
		saved.Nvidia = &FanOriginalStateNvidia{Device: cfg.Nvidia.Device, Index: cfg.Nvidia.Index}
	}
	if cfg.File != nil {
		saved.File = &FanOriginalStateFile{Path: cfg.File.Path, RpmPath: cfg.File.RpmPath}
	}
	if cfg.Cmd != nil {
		saved.Cmd = &FanOriginalStateCmd{
			SetPwm:  newExec(cfg.Cmd.SetPwm),
			GetPwm:  newExec(cfg.Cmd.GetPwm),
			GetRpm:  newExec(cfg.Cmd.GetRpm),
			SetMode: newExec(cfg.Cmd.SetMode),
			GetMode: newExec(cfg.Cmd.GetMode),
		}
	}
	if cfg.ControlMode != nil && cfg.ControlMode.OnExit != nil && cfg.ControlMode.OnExit.Restore == nil {
		onExit := cfg.ControlMode.OnExit
		saved.OnExit = &FanOriginalStateOnExit{None: onExit.None != nil, Mode: (*string)(onExit.ControlMode), Speed: onExit.Speed}
	}
	if cfg.PwmMap != nil {
		saved.PwmMap = &FanOriginalStatePwmMap{
			Autodetect: cfg.PwmMap.Autodetect != nil,
			Identity:   cfg.PwmMap.Identity != nil,
		}
		if cfg.PwmMap.Linear != nil {
			saved.PwmMap.Linear = map[int]int(*cfg.PwmMap.Linear)
		}
		if cfg.PwmMap.Values != nil {
			saved.PwmMap.Values = map[int]int(*cfg.PwmMap.Values)
		}
	}
	if cfg.Quirks != nil {
		saved.Quirks = &FanOriginalStateQuirks{Enabled: cfg.QuirksEnabled()}
	}
	return saved
}

func newExec(e *configuration.ExecConfig) *FanOriginalStateExec {
	if e == nil {
		return nil
	}
	return &FanOriginalStateExec{Exec: e.Exec, Args: e.Args, TimeoutMs: e.Timeout.Duration().Milliseconds(), RunAsRoot: e.RunAsRoot}
}

func (e *FanOriginalStateExec) config() *configuration.ExecConfig {
	if e == nil {
		return nil
	}
	return &configuration.ExecConfig{Exec: e.Exec, Args: e.Args, Timeout: configuration.UnitDuration(time.Duration(e.TimeoutMs) * time.Millisecond), RunAsRoot: e.RunAsRoot}
}

// FanConfig returns a fan config with the given id and the saved parts. The hwmon config is not resolved yet.
func (f FanOriginalStateFan) FanConfig(id string) configuration.FanConfig {
	cfg := configuration.FanConfig{ID: id}
	if f.HwMon != nil {
		cfg.HwMon = &configuration.HwMonFanConfig{
			Platform:   f.HwMon.Platform,
			Index:      f.HwMon.Index,
			RpmChannel: f.HwMon.RpmChannel,
			PwmChannel: f.HwMon.PwmChannel,
		}
	}
	if f.Nvidia != nil {
		cfg.Nvidia = &configuration.NvidiaFanConfig{Device: f.Nvidia.Device, Index: f.Nvidia.Index}
	}
	if f.File != nil {
		cfg.File = &configuration.FileFanConfig{Path: f.File.Path, RpmPath: f.File.RpmPath}
	}
	if f.Cmd != nil {
		cfg.Cmd = &configuration.CmdFanConfig{
			SetPwm:  f.Cmd.SetPwm.config(),
			GetPwm:  f.Cmd.GetPwm.config(),
			GetRpm:  f.Cmd.GetRpm.config(),
			SetMode: f.Cmd.SetMode.config(),
			GetMode: f.Cmd.GetMode.config(),
		}
	}
	if f.OnExit != nil {
		onExit := &configuration.OnExitConfig{ControlMode: (*configuration.ControlModeValue)(f.OnExit.Mode), Speed: f.OnExit.Speed}
		if f.OnExit.None {
			onExit.None = &configuration.OnExitNoneConfig{}
		}
		cfg.ControlMode = &configuration.ControlModeConfig{OnExit: onExit}
	}
	if f.PwmMap != nil {
		pwmMap := &configuration.PwmMapConfig{}
		if f.PwmMap.Autodetect {
			pwmMap.Autodetect = &configuration.PwmMapAutodetectConfig{}
		}
		if f.PwmMap.Identity {
			pwmMap.Identity = &configuration.PwmMapIdentityConfig{}
		}
		if f.PwmMap.Linear != nil {
			linear := configuration.PwmMapLinearConfig(f.PwmMap.Linear)
			pwmMap.Linear = &linear
		}
		if f.PwmMap.Values != nil {
			values := configuration.PwmMapValuesConfig(f.PwmMap.Values)
			pwmMap.Values = &values
		}
		cfg.PwmMap = pwmMap
	}
	if f.Quirks != nil {
		cfg.Quirks = &configuration.QuirksConfig{}
		cfg.Quirks.Enabled.Value = f.Quirks.Enabled
		cfg.Quirks.Enabled.Present = true
	}
	return cfg
}

// decodeFanOriginalStateFan decodes a saved fan config (FanOriginalState.Fan).
func decodeFanOriginalStateFan(data []byte) (*FanOriginalStateFan, error) {
	var fan FanOriginalStateFan
	if err := json.Unmarshal(data, &fan); err != nil {
		return nil, err
	}
	if fan.Version != FanOriginalStateFanVersion {
		return nil, fmt.Errorf("unsupported version %d (this version of fan2go reads version %d)", fan.Version, FanOriginalStateFanVersion)
	}
	return &fan, nil
}

// IdentityMismatch returns why the hwmon device with the given name, modalias and device path (see
// hwmon.DevicePath) is not the device that was saved, or nil if it is. Parts that weren't saved are not compared.
func (h FanOriginalStateHwMon) IdentityMismatch(name string, modalias string, devicePath string) error {
	compare := func(what string, saved string, actual string) error {
		if saved != "" && saved != actual {
			return fmt.Errorf("%s is %q instead of %q", what, actual, saved)
		}
		return nil
	}
	if err := compare("hwmon name", h.HwmonName, name); err != nil {
		return err
	}
	if err := compare("modalias", h.Modalias, modalias); err != nil {
		return err
	}
	return compare("device path", h.DevicePath, devicePath)
}
