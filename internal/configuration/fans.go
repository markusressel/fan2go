package configuration

import (
	"time"

	"github.com/markusressel/fan2go/internal/control_loop"
)

// PwmMapConfig selects how the internal [0..255] PWM range is mapped to hardware PWM values.
// Exactly one sub-config must be non-nil. If PwmMap is nil in FanConfig, autodetect is assumed.
type PwmMapConfig struct {
	Autodetect *PwmMapAutodetectConfig `json:"autodetect,omitempty"`
	Identity   *PwmMapIdentityConfig   `json:"identity,omitempty"`
	Linear     *PwmMapLinearConfig     `json:"linear,omitempty"`
	Values     *PwmMapValuesConfig     `json:"values,omitempty"`
}

// PwmMapAutodetectConfig selects automatic PWM map detection during fan initialization.
type PwmMapAutodetectConfig struct{}

// PwmMapIdentityConfig selects a 1:1 mapping (0→0, 1→1, ..., 255→255).
type PwmMapIdentityConfig struct{}

// PwmMapLinearConfig holds control points for linear interpolation.
// Keys and values must be in [0..255]; values must be strictly monotonically increasing.
type PwmMapLinearConfig map[int]int

// PwmMapValuesConfig holds control points for step interpolation.
// Keys and values must be in [0..255]; values must be strictly monotonically increasing.
type PwmMapValuesConfig map[int]int

// SetPwmToGetPwmMapConfig selects how fan2go determines the set→get PWM mapping.
// Exactly one sub-config must be non-nil. If nil in FanConfig, autodetect is assumed.
type SetPwmToGetPwmMapConfig struct {
	Autodetect *SetPwmToGetPwmMapAutodetectConfig `json:"autodetect,omitempty"`
	Identity   *SetPwmToGetPwmMapIdentityConfig   `json:"identity,omitempty"`
	Linear     *SetPwmToGetPwmMapLinearConfig     `json:"linear,omitempty"`
	Values     *SetPwmToGetPwmMapValuesConfig     `json:"values,omitempty"`
}

// SetPwmToGetPwmMapAutodetectConfig selects automatic set→get PWM detection during initialization.
type SetPwmToGetPwmMapAutodetectConfig struct{}

// SetPwmToGetPwmMapIdentityConfig assumes a 1:1 set→get mapping (X→X for all X in [0..255]).
type SetPwmToGetPwmMapIdentityConfig struct{}

// SetPwmToGetPwmMapLinearConfig holds control points for linear interpolation of set→get mapping.
// Keys and values must be in [0..255]; values must be strictly monotonically increasing.
type SetPwmToGetPwmMapLinearConfig map[int]int

// SetPwmToGetPwmMapValuesConfig holds control points for step interpolation of set→get mapping.
// Keys and values must be in [0..255]; values must be strictly monotonically increasing.
type SetPwmToGetPwmMapValuesConfig map[int]int

// ControlModeConfig groups active and exit control mode settings for a fan.
type ControlModeConfig struct {
	// Active is the control mode to set when fan2go takes control of the fan.
	// Accepts "pwm", "disabled", or an integer. Defaults to "pwm".
	Active *ControlModeValue `json:"active,omitempty"`
	// OnExit configures what fan2go does to the fan when it exits.
	// If omitted, the original control mode is restored (default behavior).
	OnExit *OnExitConfig `json:"onExit,omitempty"`
}

// ControlModeValue represents a control mode as a string name or integer string.
// Accepts: "pwm" / "manual", "disabled", "auto" / "automatic", or integer ("0", "1", "2", ...).
type ControlModeValue string

// OnExitConfig configures what fan2go does to the fan on exit.
// Valid combinations:
//   - restore (alone): restore original control mode — default
//   - none (alone): do nothing, leave fan at last fan2go speed
//   - controlMode and/or speed: set explicit values on exit
type OnExitConfig struct {
	Restore     *OnExitRestoreConfig `json:"restore,omitempty"`
	None        *OnExitNoneConfig    `json:"none,omitempty"`
	ControlMode *ControlModeValue    `mapstructure:"mode" json:"mode,omitempty"`
	// Speed is a speed value in [0..255] that is mapped through the pwmMap of the fan before it is written.
	Speed *int `json:"speed,omitempty"`
}

// OnExitRestoreConfig restores the original control mode (default behavior).
type OnExitRestoreConfig struct{}

// OnExitNoneConfig skips all exit actions, leaving the fan at the last speed set by fan2go.
type OnExitNoneConfig struct{}

type FanConfig struct {
	// ID is the unique identifier for the fan.
	ID        string `json:"id"`
	NeverStop bool   `json:"neverStop"`
	// MinPwm defines the lowest PWM value where the fans are still spinning, when spinning previously
	MinPwm *int `json:"minPwm,omitempty"`
	// StartPwm defines the lowest PWM value where the fans are able to start spinning from a standstill
	StartPwm *int `json:"startPwm,omitempty"`
	// MaxPwm defines the PWM value that curve value 255 (100%) is scaled to. It wins over MaxPwmRule.
	MaxPwm *int `json:"maxPwm,omitempty"`
	// MaxPwmRule says how fan2go determines maxPwm if it isn't configured: fullRange (default) or saturation
	// (see MaxPwmRule). Only hwmon and nvidia fans are analyzed, so it doesn't apply to file and cmd fans.
	MaxPwmRule MaxPwmRule `json:"maxPwmRule,omitempty"`
	// PwmMap is used to adapt how the expected [0..255] range is applied to a fan.
	// Some fans have weird missing sections in their PWM range (e.g. 0, 1, 2, 3, 5, 6, 7, 8, 10, ...),
	// other fans only support a very limited set of PWM values (e.g. 0, 1, 2, 3).
	PwmMap *PwmMapConfig `json:"pwmMap,omitempty"`
	// SetPwmToGetPwmMap configures how fan2go determines the mapping from a set PWM value to the
	// value the fan hardware reports back. If omitted, fan2go auto-detects this during initialization.
	SetPwmToGetPwmMap *SetPwmToGetPwmMapConfig `json:"setPwmToGetPwmMap,omitempty"`
	// ControlMode configures the control mode fan2go uses while active and on exit.
	ControlMode *ControlModeConfig `json:"controlMode,omitempty"`
	// Curve is the id of the speed curve associated with this fan.
	Curve string `json:"curve"`
	// By default speed values from the curve are scaled from 1..255 to MinPwm..MaxPwm
	// before they're mapped with PwmMap (the value looked up in PwmMap is then used to actually
	// set the speed in the fan's controlling device) - 0 is mapped to 0 (unless NeverStop is set).
	// If UseUnscaledCurveValues is set to true, the values from the curve for a specific temperature
	// are directly mapped with PwmMap, **without** scaling them first.
	// Note: Values between 1 and MinPwm are replaced with MinPwm, 0 stops the fan (if NeverStop is also set to true,
	// 0 is replaced with MinPwm too). A configured MaxPwm doesn't limit them.
	UseUnscaledCurveValues bool `json:"useUnscaledCurveValues"`
	// PwmSetDelay overrides the global fanController.pwmSetDelay for this fan.
	PwmSetDelay *time.Duration `json:"pwmSetDelay,omitempty"`
	// ControlAlgorithm defines how the curve target is applied to the fan.
	ControlAlgorithm *ControlAlgorithmConfig `json:"controlAlgorithm,omitempty"`
	// SanityCheck defines Configuration options for sanity checks
	SanityCheck SanityCheckConfig `json:"sanityCheck"`
	// Quirks configures the built-in known hardware quirks for this fan (hwmon fans only).
	Quirks *QuirksConfig `json:"quirks,omitempty"`
	// OnSensorFailure defines what fan2go does with the fan while its curve can't be evaluated
	// (e.g. because a sensor can't be read or its value is stale). Defaults to restore.
	OnSensorFailure OnSensorFailureAction `json:"onSensorFailure,omitempty"`
	// KickStart configures the kick that starts the fan from standstill (see KickStartConfig).
	// nil means the defaults (mode auto).
	KickStart *KickStartConfig `json:"kickStart,omitempty"`
	// HwMon, File and Cmd are the different ways to configure the respective fan types.
	HwMon  *HwMonFanConfig  `json:"hwMon,omitempty"`
	Nvidia *NvidiaFanConfig `json:"nvidia,omitempty"`
	File   *FileFanConfig   `json:"file,omitempty"`
	Cmd    *CmdFanConfig    `json:"cmd,omitempty"`

	// RemovedControlLoop holds the value of the removed controlLoop key (replaced by ControlAlgorithm in 1.0.0),
	// so validation can reject a config that still uses it, with a migration hint. It is never used otherwise.
	RemovedControlLoop interface{} `mapstructure:"controlLoop" json:"-"`
}

// OnSensorFailureAction is what fan2go does with a fan while its curve can't be evaluated.
type OnSensorFailureAction string

const (
	// OnSensorFailureMax drives the fan to its maxPwm.
	OnSensorFailureMax OnSensorFailureAction = "max"
	// OnSensorFailureRestore hands the fan back like on exit (see controlMode.onExit), the default.
	// If that doesn't hand the fan over to a control mode other than manual PWM, the fan is driven
	// to its maxPwm like with OnSensorFailureMax.
	OnSensorFailureRestore OnSensorFailureAction = "restore"
)

// MaxPwmRule says how fan2go determines the maxPwm of a fan that has no configured maxPwm.
type MaxPwmRule string

const (
	// MaxPwmFullRange uses the highest value of the fan (255) as maxPwm, so curve value 255 is full
	// speed. The default.
	MaxPwmFullRange MaxPwmRule = "fullRange"
	// MaxPwmSaturation uses the saturation point of the fan as maxPwm: the lowest PWM value at which the fan reaches
	// 98% of its peak RPM, derived from the RPM curve measured by the fan analysis (see docs/development/max-pwm.md). The
	// fan uses the full range if the analysis found no saturation point it could rely on.
	MaxPwmSaturation MaxPwmRule = "saturation"
)

// KickStartMode selects how fan2go starts a fan from standstill.
type KickStartMode string

const (
	// KickStartAuto supervises fans whose RPM sensor works when they start from standstill, kicks them at a PWM
	// value learned from the fan analysis (or a default), and raises it while the fan doesn't start. Fans without a
	// working RPM sensor are only kicked if a kick value is configured (kickStart.pwm, or startPwm above minPwm).
	KickStartAuto KickStartMode = "auto"
	// KickStartFixed kicks the fan at the configured pwm, also fans without an RPM sensor.
	KickStartFixed KickStartMode = "fixed"
	// KickStartOff never kicks the fan: it gets its target PWM value right away.
	KickStartOff KickStartMode = "off"
)

const (
	// MinKickStartDuration is the shortest time a kick is held: a shorter kickStart.duration is raised to it
	MinKickStartDuration = UnitDuration(time.Second)
	// MaxKickStartDuration is the longest kickStart.duration that is accepted
	MaxKickStartDuration = UnitDuration(60 * time.Second)
)

// KickStartConfig configures the kick that starts a fan from standstill: when fan2go sets a PWM value that
// should make a stopped fan spin, it first sets a higher PWM value (the kick), because a fan needs more power
// to start than to keep spinning (see docs/development/fan-controller.md).
type KickStartConfig struct {
	// Mode is auto (default), fixed or off.
	Mode KickStartMode `json:"mode,omitempty"`
	// Pwm is the PWM value (before the pwmMap) of the kick. Required for mode fixed. With mode auto, it is the first
	// kick value (raised if it doesn't start the fan), and makes auto kick fans without a working RPM sensor.
	Pwm *int `json:"pwm,omitempty"`
	// Duration (0: default 3s, at least 1s) is the time a kick is held when fan2go can't read the RPM of the fan (no
	// RPM sensor, or one that hasn't been seen working). With a working RPM sensor, a kick is held until the fan
	// spins, and counts as failed after a time derived from the measured timing of the fan: Duration doesn't apply.
	// Requires a unit.
	Duration UnitDuration `json:"duration,omitempty"`
}

// GetKickStart returns the kickStart config of the fan with the default mode filled in.
func (c FanConfig) GetKickStart() KickStartConfig {
	result := KickStartConfig{}
	if c.KickStart != nil {
		result = *c.KickStart
		if result.Pwm != nil {
			pwm := *result.Pwm
			result.Pwm = &pwm
		}
	}
	if result.Mode == "" {
		result.Mode = KickStartAuto
	}
	return result
}

// UsesSaturationMaxPwm returns whether the maxPwm of the fan is its saturation point (maxPwmRule: saturation, see
// MaxPwmSaturation): it has no configured maxPwm, which always wins, and is analyzed (hwmon and nvidia fans).
func (c FanConfig) UsesSaturationMaxPwm() bool {
	return c.MaxPwmRule == MaxPwmSaturation && c.MaxPwm == nil && (c.HwMon != nil || c.Nvidia != nil)
}

// GetOnSensorFailure returns the configured onSensorFailure action, or OnSensorFailureRestore if it is not set.
func (c FanConfig) GetOnSensorFailure() OnSensorFailureAction {
	if c.OnSensorFailure == "" {
		return OnSensorFailureRestore
	}
	return c.OnSensorFailure
}

// GetControlAlgorithm returns the configured control algorithm (pid takes precedence if both are set,
// which the validation rejects), or DefaultControlAlgorithmConfig if none is configured.
// Exactly one of Pid and Direct is set in the result.
func (c FanConfig) GetControlAlgorithm() ControlAlgorithmConfig {
	if c.ControlAlgorithm != nil {
		if c.ControlAlgorithm.Pid != nil {
			return ControlAlgorithmConfig{Pid: c.ControlAlgorithm.Pid}
		}
		if c.ControlAlgorithm.Direct != nil {
			return ControlAlgorithmConfig{Direct: c.ControlAlgorithm.Direct}
		}
	}
	return DefaultControlAlgorithmConfig()
}

type ControlAlgorithm string

const (
	Pid    ControlAlgorithm = "pid"
	Direct ControlAlgorithm = "direct"
)

type ControlAlgorithmConfig struct {
	Direct *DirectControlAlgorithmConfig `json:"direct,omitempty"`
	Pid    *PidControlAlgorithmConfig    `json:"pid,omitempty"`
}

type DirectControlAlgorithmConfig struct {
	// RemovedMaxPwmChangePerCycle holds the value of the removed maxPwmChangePerCycle key (replaced by RampUp and
	// RampDown in 1.0.0), so that the config validation can reject it with the per-second equivalent. Its JSON name
	// is kept, so the REST API output doesn't change; it is always nil in a valid config.
	RemovedMaxPwmChangePerCycle *int `mapstructure:"maxPwmChangePerCycle" json:"-"`
	// TimeConstant is the time constant of a first-order low-pass filter on the output (0 = off).
	// Requires a unit.
	TimeConstant UnitDuration `json:"timeConstant,omitempty"`
	// RampUp is the maximum increase of the output per second, in curve units (0 = unlimited).
	RampUp CurveUnits `json:"rampUp,omitempty"`
	// RampDown is the maximum decrease of the output per second, in curve units (0 = unlimited).
	RampDown CurveUnits `json:"rampDown,omitempty"`
	// Deadband is the smallest change of the output that is applied, in curve units (0 = off).
	// Changes that reach 0 or 255, or that start or stop the fan, are always applied.
	Deadband CurveUnits `json:"deadband,omitempty"`
}

const (
	// DefaultDirectTimeConstant is the timeConstant of the default control algorithm
	DefaultDirectTimeConstant = UnitDuration(2 * time.Second)
	// DefaultDirectDeadband is the deadband of the default control algorithm: 1%
	DefaultDirectDeadband CurveUnits = 2.55
)

// DefaultControlAlgorithmConfig returns the control algorithm of a fan without controlAlgorithm:
// direct with a time constant of 2s and a deadband of 1%.
func DefaultControlAlgorithmConfig() ControlAlgorithmConfig {
	return ControlAlgorithmConfig{
		Direct: &DirectControlAlgorithmConfig{
			TimeConstant: DefaultDirectTimeConstant,
			Deadband:     DefaultDirectDeadband,
		},
	}
}

// PidControlAlgorithmConfig are the gains of the pid control algorithm. In the config, an omitted gain takes its
// default (see DefaultPidControlAlgorithmConfig and pidControlAlgorithmDefaultsHookFunc).
type PidControlAlgorithmConfig struct {
	// P is the proportional gain.
	P float64 `json:"p"`
	// I is the integral gain.
	I float64 `json:"i"`
	// D is the derivative gain.
	D float64 `json:"d"`
	// DefaultedGains are the names of the gains ("p", "i", "d") that were omitted in the object form of the
	// config and filled with their defaults (set by pidControlAlgorithmDefaultsHookFunc, not a config key).
	// Before 1.0.0 an omitted gain was 0, validation uses this to explain errors caused by a filled default.
	DefaultedGains []string `mapstructure:"__defaulted_gains" json:"-"`
}

// defaultedGainsKey is the internal key of PidControlAlgorithmConfig.DefaultedGains.
const defaultedGainsKey = "__defaulted_gains"

// DefaultPidControlAlgorithmConfig returns the default gains of the pid control algorithm, used for the string
// form "pid" and for each gain omitted in the object form.
func DefaultPidControlAlgorithmConfig() PidControlAlgorithmConfig {
	return PidControlAlgorithmConfig{
		P: control_loop.DefaultPidConfig.P,
		I: control_loop.DefaultPidConfig.I,
		D: control_loop.DefaultPidConfig.D,
	}
}

type SanityCheckConfig struct {
	// Enabled defines whether the sanity check is enabled.
	PwmValueChangedByThirdParty PwmValueChangedByThirdPartyConfig `json:"pwmValueChangedByThirdParty,omitempty"`
	FanModeChangedByThirdParty  FanModeChangedByThirdPartyConfig  `json:"fanModeChangedByThirdParty,omitempty"`
	FanStalled                  FanStalledConfig                  `json:"fanStalled,omitempty"`
}

// FanStalledConfig configures the check that warns when a fan without neverStop doesn't spin although fan2go
// sets a PWM value of at least its minPwm.
type FanStalledConfig struct {
	// Enabled defines whether the check is enabled (default true).
	Enabled DefaultTrueBool `json:"enabled,omitempty"`
}

// PwmValueChangedByThirdPartyConfig configures the check that reports PWM values that fan2go didn't set.
// fan2go restores its value whether the check is enabled or not.
type PwmValueChangedByThirdPartyConfig struct {
	// Enabled defines whether the check is enabled (default true).
	Enabled DefaultTrueBool `json:"enabled,omitempty"`
}

// FanModeChangedByThirdPartyConfig configures the check that sets the control mode (controlMode.active) again when
// something else changed it. Can be used to work around buggy BIOS and similar that overwrites fan2go's settings.
type FanModeChangedByThirdPartyConfig struct {
	// Enabled defines whether the check is enabled (default true).
	Enabled DefaultTrueBool `json:"enabled,omitempty"`

	// ThrottleDuration defines a duration to wait after each sanity check execution.
	// This is used to avoid bombarding the system with mode writes in a very short amount of time.
	ThrottleDuration time.Duration `json:"throttleDuration,omitempty" default:"10s"`
}

// QuirksConfig configures the built-in known hardware quirks of a fan (see docs/reference/hardware-quirks.md).
type QuirksConfig struct {
	// Enabled defines whether the built-in known quirks of the device are applied to the fan (default true).
	Enabled DefaultTrueBool `json:"enabled,omitempty"`
}

// QuirksEnabled returns whether the built-in known hardware quirks are applied to the fan.
func (c FanConfig) QuirksEnabled() bool {
	return c.Quirks == nil || c.Quirks.Enabled.Get()
}

type HwMonFanConfig struct {
	// Platform is a regex for the platform of the fan as printed by 'fan2go detect'
	Platform string `json:"platform"`
	// Index is the 1-based position of the fan among the fans of its chip, set by fan2go when the fan is resolved. The
	// config key was removed in 1.0.0 (use RpmChannel or PwmChannel); it is still decoded, so that the config
	// validation can reject it.
	Index int `json:"index"`
	// RpmChannel is the N of the fanN_input file of the fan. It is not set for a fan without an RPM sensor, which is
	// found by its PwmChannel, and -1 once such a fan is resolved.
	RpmChannel int `json:"rpmChannel"`
	// PwmChannel is the N of the pwmN file that controls the fan (default: RpmChannel)
	PwmChannel int `json:"pwmChannel"`
	// SysfsPath, RpmInputPath, PwmPath and PwmEnablePath are the sysfs paths of the hwmon device and the fan's files
	// (set by fan2go, not configurable)
	SysfsPath     string `json:"sysfsPath"`
	RpmInputPath  string `json:"rpmInputPath"`
	PwmPath       string `json:"pwmPath"`
	PwmEnablePath string `json:"pwmEnablePath"`
	// HwmonName is the content of the name file of the hwmon device (set by fan2go, not configurable)
	HwmonName string `json:"hwmonName"`
	// Modalias is the content of the device/modalias file of the hwmon device (set by fan2go, not configurable)
	Modalias string `json:"modalias"`
}

type NvidiaFanConfig struct {
	Device string `json:"device"` // e.g. "nvidia-10DE2489-0800"
	Index  int    `json:"index"`
}

type FileFanConfig struct {
	// Path is the sysfs path to the PWM output/input
	Path string `json:"path"`
	// PwmPath is the sysfs path to the PWM input
	RpmPath string `json:"rpmPath"`
}

type CmdFanConfig struct {
	// SetPwm is the command to set a PWM value
	SetPwm *ExecConfig `json:"setPwm,omitempty"`
	// GetPwm is the command to get the current PWM value
	GetPwm *ExecConfig `json:"getPwm,omitempty"`
	// GetRpm is the command to get the current RPM value
	GetRpm *ExecConfig `json:"getRpm,omitempty"`
	// SetMode is the command to set the control mode, "%mode%" in its args is replaced with pwm, auto or disabled
	SetMode *ExecConfig `json:"setMode,omitempty"`
	// GetMode is the command to get the current control mode. Requires SetMode.
	GetMode *ExecConfig `json:"getMode,omitempty"`
}

// CmdFanModePlaceholder is replaced with the name of the control mode in the args of CmdFanConfig.SetMode.
const CmdFanModePlaceholder = "%mode%"

// Commands returns all configured commands of the fan.
func (c *CmdFanConfig) Commands() []NamedExecConfig {
	var commands []NamedExecConfig
	for _, command := range []NamedExecConfig{
		{"setPwm", c.SetPwm},
		{"getPwm", c.GetPwm},
		{"getRpm", c.GetRpm},
		{"setMode", c.SetMode},
		{"getMode", c.GetMode},
	} {
		if command.Exec != nil {
			commands = append(commands, command)
		}
	}
	return commands
}

// NamedExecConfig is a command and its config key.
type NamedExecConfig struct {
	Key  string
	Exec *ExecConfig
}

type ExecConfig struct {
	// Exec is the command to execute
	Exec string `json:"exec"`
	// Args is a list of arguments to pass to the command
	Args []string `json:"args"`
	// Timeout is the maximum time the command may run (0 means DefaultCmdTimeout). Requires a unit.
	Timeout UnitDuration `json:"timeout,omitempty"`
	// RunAsRoot runs the command as root instead of the CmdUser
	RunAsRoot bool `json:"runAsRoot,omitempty"`
}

// GetTimeout returns the configured timeout, or DefaultCmdTimeout if none is set.
func (c *ExecConfig) GetTimeout() time.Duration {
	return cmdTimeoutOrDefault(c.Timeout)
}

// RunAs returns the user the command runs as, see CmdRunAs.
func (c *ExecConfig) RunAs() string {
	return CmdRunAs(c.RunAsRoot)
}
