//go:build !disable_nvml

package fans

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/nvidia_base"
	"github.com/markusressel/fan2go/internal/ui"
)

type NvidiaFan struct {
	Label        string                  `json:"label"`
	Index        int                     `json:"index"`
	RpmMovingAvg *float64                `json:"rpmMovingAvg"`
	Config       configuration.FanConfig `json:"config"`
	MinPwm       *int                    `json:"minPwm"`
	StartPwm     *int                    `json:"startPwm"`
	MaxPwm       *int                    `json:"maxPwm"`
	FanCurveData *map[int]float64        `json:"fanCurveData"`
	Rpm          *int                    `json:"rpm"`
	Pwm          *int                    `json:"pwm"`

	RunAtMaxSpeed     bool // to emulate PWM mode 0
	CanReadRPM        bool
	CanReadPWM        bool
	CanSetControlMode bool

	device    nvml.Device
	rawDevice nvidia_base.RawNvmlDevice

	// mu protects the mutable fields above (everything except the device handles and the
	// Can* flags, which are only written by Init before the fan is shared), since the fan is
	// accessed from different goroutines.
	// It is a leaf lock: no nvml calls and no calls to other fan methods while holding it.
	mu sync.RWMutex
}

// nvidiaFanJson has the same fields and json tags as NvidiaFan, without the mutex and device handles.
type nvidiaFanJson struct {
	Label        string                  `json:"label"`
	Index        int                     `json:"index"`
	RpmMovingAvg *float64                `json:"rpmMovingAvg"`
	Config       configuration.FanConfig `json:"config"`
	MinPwm       *int                    `json:"minPwm"`
	StartPwm     *int                    `json:"startPwm"`
	MaxPwm       *int                    `json:"maxPwm"`
	FanCurveData *map[int]float64        `json:"fanCurveData"`
	Rpm          *int                    `json:"rpm"`
	Pwm          *int                    `json:"pwm"`

	RunAtMaxSpeed     bool
	CanReadRPM        bool
	CanReadPWM        bool
	CanSetControlMode bool
}

// LastReadings returns the PWM and RPM values the fan read last and the RPM moving average, without reading the fan.
func (fan *NvidiaFan) LastReadings() LastReadings {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return LastReadings{Pwm: copyIntPtr(fan.Pwm), Rpm: copyIntPtr(fan.Rpm), RpmMovingAvg: copyFloatPtr(fan.RpmMovingAvg)}
}

// PwmLimits returns the PWM limits of the fan, nil while it has none of its own (see PwmLimits).
func (fan *NvidiaFan) PwmLimits() PwmLimits {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return PwmLimits{Min: copyIntPtr(fan.MinPwm), Start: copyIntPtr(fan.StartPwm), Max: copyIntPtr(fan.MaxPwm)}
}

// MarshalJSON serializes a snapshot of the fan that is taken under its lock.
func (fan *NvidiaFan) MarshalJSON() ([]byte, error) {
	fan.mu.RLock()
	snapshot := nvidiaFanJson{
		Label:             fan.Label,
		Index:             fan.Index,
		RpmMovingAvg:      copyFloatPtr(fan.RpmMovingAvg),
		Config:            fan.Config,
		MinPwm:            copyIntPtr(fan.MinPwm),
		StartPwm:          copyIntPtr(fan.StartPwm),
		MaxPwm:            copyIntPtr(fan.MaxPwm),
		FanCurveData:      copyCurveData(fan.FanCurveData),
		Rpm:               copyIntPtr(fan.Rpm),
		Pwm:               copyIntPtr(fan.Pwm),
		RunAtMaxSpeed:     fan.RunAtMaxSpeed,
		CanReadRPM:        fan.CanReadRPM,
		CanReadPWM:        fan.CanReadPWM,
		CanSetControlMode: fan.CanSetControlMode,
	}
	fan.mu.RUnlock()
	return json.Marshal(snapshot)
}

func CreateNvidiaFan(config configuration.FanConfig) (Fan, error) {
	ret := &NvidiaFan{
		Label:    config.ID,
		Index:    config.Nvidia.Index,
		MinPwm:   config.MinPwm,
		StartPwm: config.StartPwm,
		MaxPwm:   config.MaxPwm,
		Config:   config,
	}
	err := ret.Init()
	if err != nil {
		return nil, err
	}
	return ret, nil
}

// helper function to turn a nvml error/return code into a go error
// (also handles success by returning nil)
func nvError(errCode nvml.Return) error {
	if errCode == nvml.SUCCESS {
		return nil
	}
	return errors.New(nvml.ErrorString(errCode))
}

// getNvFanIndex reads Index without the lock: it is only written before the fan is shared.
func (fan *NvidiaFan) getNvFanIndex() int {
	// fan indices in fan2go are 1-based, here we start at 0.
	return fan.Index - 1
}

func (fan *NvidiaFan) Init() error {
	fan.device, fan.rawDevice = nvidia_base.GetDevice(fan.Config.Nvidia.Device)
	if fan.device == nil {
		return fmt.Errorf("couldn't get handle for nvidia device %s - does it exist?", fan.Config.Nvidia.Device)
	}
	fanIdx := fan.getNvFanIndex()
	numFans, ret := fan.device.GetNumFans()
	if ret != nvml.SUCCESS {
		return fmt.Errorf("couldn't get number of fans from device %s: %s", fan.Config.Nvidia.Device, nvml.ErrorString(ret))
	}
	if fanIdx >= numFans {
		return fmt.Errorf("fan %s has invalid index (%s only has %d fans)", fan.GetId(), fan.Config.Nvidia.Device, numFans)
	}

	// check available features
	_, ret = fan.device.GetFanControlPolicy_v2(fanIdx)
	fan.CanSetControlMode = (ret == nvml.SUCCESS)

	_, ret = fan.device.GetFanSpeed_v2(fanIdx)
	fan.CanReadPWM = (ret == nvml.SUCCESS)

	fan.CanReadRPM = false
	if fan.rawDevice != nil {
		_, ret = nvidia_base.NvmlGetFanSpeedRPM(fan.rawDevice, fanIdx)
		fan.CanReadRPM = (ret == nvml.SUCCESS)
	}

	return nil
}

func (fan *NvidiaFan) GetId() string {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Config.ID
}

func (fan *NvidiaFan) GetLabel() string {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Label
}

func (fan *NvidiaFan) GetIndex() int {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Index
}

// GetMinPwm returns the configured minPwm, else the one derived from the RPM curve data, else (no RPM curve data,
// e.g. no RPM sensor) the configured startPwm or MinPwmValue (see unanalyzedMinPwm).
func (fan *NvidiaFan) GetMinPwm() int {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	if fan.MinPwm != nil {
		return *fan.MinPwm
	}

	return unanalyzedMinPwm(fan.Config)
}

func (fan *NvidiaFan) SetMinPwm(pwm int, force bool) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.Config.MinPwm == nil || force {
		fan.MinPwm = &pwm
	}
}

func (fan *NvidiaFan) GetStartPwm() int {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	if fan.StartPwm != nil {
		return *fan.StartPwm
	} else {
		// not computed from curve data yet, and not configured
		return MaxPwmValue
	}
}

func (fan *NvidiaFan) SetStartPwm(pwm int, force bool) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.Config.StartPwm == nil || force {
		fan.StartPwm = &pwm
	}
}

func (fan *NvidiaFan) GetMaxPwm() int {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	if fan.MaxPwm != nil {
		return *fan.MaxPwm
	} else {
		return MaxPwmValue
	}
}

func (fan *NvidiaFan) SetMaxPwm(pwm int, force bool) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.Config.MaxPwm == nil || force {
		fan.MaxPwm = &pwm
	}
}

func (fan *NvidiaFan) GetRpm() (int, error) {
	if !fan.CanReadRPM {
		return -1, fmt.Errorf("fan %d (%s) doesn't support reading RPM", fan.GetIndex(), fan.GetId())
	}
	rpm, ret := nvidia_base.NvmlGetFanSpeedRPM(fan.rawDevice, fan.getNvFanIndex())
	if err := nvError(ret); err != nil {
		return rpm, err
	}
	// kept for LastReadings and the REST API, like HwMonFan does
	fan.mu.Lock()
	fan.Rpm = &rpm
	fan.mu.Unlock()
	return rpm, nil
}

func (fan *NvidiaFan) GetRpmAvg() float64 {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return valueOrZero(fan.RpmMovingAvg)
}

func (fan *NvidiaFan) SetRpmAvg(rpm float64) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.RpmMovingAvg = &rpm
}

// GetPwm returns the fan speed NVML reports (the measured speed in percent, see Supports), converted to the
// PWM range 0..255 (see NvidiaPercentToPwm).
func (fan *NvidiaFan) GetPwm() (int, error) {
	fanIdx := fan.getNvFanIndex()
	speed, ret := fan.device.GetFanSpeed_v2(fanIdx)
	if ret != nvml.SUCCESS {
		return MinPwmValue, nvError(ret) // this is what HwMonFan does
	}
	// not kept for LastReadings: it is the measured speed, not the PWM value (see Supports), so the fan has no PWM
	// readback
	return NvidiaPercentToPwm(int(speed)), nil
}

// SetPwm sets the fan speed to the given PWM value (0..255), which NVML takes in percent (see NvidiaPwmToPercent:
// rounded up, so only 0 becomes 0 %).
func (fan *NvidiaFan) SetPwm(pwm int) (err error) {
	percent := NvidiaPwmToPercent(pwm)
	ui.Debug("Setting Fan PWM of '%s' to %d (%d %%) ...", fan.GetId(), pwm, percent)

	fanIdx := fan.getNvFanIndex()
	ret := fan.device.SetFanSpeed_v2(fanIdx, percent)
	return nvError(ret)
}

// GetFanRpmCurveData returns a copy of the fan curve data, so callers can read it
// while the fan is updated from another goroutine.
func (fan *NvidiaFan) GetFanRpmCurveData() *map[int]float64 {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return copyCurveData(fan.FanCurveData)
}

func (fan *NvidiaFan) AttachFanRpmCurveData(curveData *map[int]float64) (err error) {
	// no curve data (e.g. the fan has no RPM sensor, so it can't be measured): like HwMonFan,
	// keep the configured (or default) PWM boundaries
	fan.mu.Lock()
	if curveData == nil || len(*curveData) <= 0 {
		fan.FanCurveData = nil
		fan.mu.Unlock()
		return nil
	}

	data := copyCurveData(curveData)
	fan.FanCurveData = data
	fan.mu.Unlock()

	applyPwmBoundariesFromCurveData(fan, *data)

	return err
}

func (fan *NvidiaFan) UpdateFanRpmCurveValue(pwm int, rpm float64) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.FanCurveData == nil {
		fan.FanCurveData = &map[int]float64{}
	}
	(*fan.FanCurveData)[pwm] = rpm
}

func (fan *NvidiaFan) GetCurveId() string {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Config.Curve
}

func (fan *NvidiaFan) ShouldNeverStop() bool {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Config.NeverStop
}

func (fan *NvidiaFan) GetControlMode() (ControlMode, error) {
	fanIdx := fan.getNvFanIndex()
	policy, err := fan.device.GetFanControlPolicy_v2(fanIdx)
	if err != nvml.SUCCESS {
		return ControlModeUnknown, nvError(err)
	}
	ctrlMode := ControlModeAutomatic // "hardware auto pwm control" as default assumption
	if policy == nvml.FAN_POLICY_MANUAL {
		fan.mu.RLock()
		runAtMaxSpeed := fan.RunAtMaxSpeed
		fan.mu.RUnlock()
		if runAtMaxSpeed {
			ctrlMode = ControlModeDisabled // "max speed" - "no control" in hwmon backend
		} else {
			ctrlMode = ControlModePWM // manual PWM control
		}
	}
	return ctrlMode, nil
}

// setRunAtMaxSpeed records whether the fan runs at full speed to emulate ControlModeDisabled, which
// GetControlMode reports for a fan with the manual policy. Every other mode clears it.
func (fan *NvidiaFan) setRunAtMaxSpeed(value bool) {
	fan.mu.Lock()
	fan.RunAtMaxSpeed = value
	fan.mu.Unlock()
}

func (fan *NvidiaFan) SetControlMode(value ControlMode) (err error) {
	device := fan.device
	fanIdx := fan.getNvFanIndex()
	var ret nvml.Return
	switch value {
	case ControlModeDisabled:
		fan.setRunAtMaxSpeed(true)
		ret = nvml.DeviceSetFanSpeed_v2(device, fanIdx, 100) // NVML speeds are percent: full speed
	case ControlModePWM:
		fan.setRunAtMaxSpeed(false)
		ret = device.SetFanControlPolicy(fanIdx, nvml.FAN_POLICY_MANUAL)
		// fan2go starts setting a curve-based PWM value very soon
		// after calling this, but out of an abundance of caution,
		// set a speed that makes the fans turn
		_ = fan.SetPwm(fan.GetStartPwm())
	case ControlModeUnknown:
		fallthrough // auto is a safe default
	case ControlModeAutomatic:
		fan.setRunAtMaxSpeed(false)
		ret = nvml.DeviceSetDefaultFanSpeed_v2(device, fanIdx)
	default:
		return fmt.Errorf("fan %s: control mode %d is not supported by nvidia fans", fan.GetId(), value)
	}
	return nvError(ret)
}

func (fan *NvidiaFan) GetConfig() configuration.FanConfig {
	fan.mu.RLock()
	defer fan.mu.RUnlock()
	return fan.Config
}

func (fan *NvidiaFan) SetConfig(config configuration.FanConfig) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.Config = config
}

func (fan *NvidiaFan) DisableSanityCheck(check SanityCheck) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	disableSanityCheck(&fan.Config, check)
}

// Supports reads the Can* flags without the lock: they are only written by Init, before the fan is shared.
func (fan *NvidiaFan) Supports(feature FeatureFlag) bool {
	switch feature {
	case FeatureControlModeWrite:
		return fan.CanSetControlMode
	case FeatureControlModeRead:
		return fan.CanSetControlMode
	case FeaturePwmSensor:
		// As of today, Nvidia's driver implementation returns a dynamic PWM value based on the
		// current RPM value of the fan (the current approximate measured fan speed in percent). This is not useful
		// for fan2go, because it expects the PWM value to reflect the value that has last been set. This is necessary
		// for the calculation of the setPwmToGetPwmMap, and the "pwmValueChangedByThirdParty" sanity check.
		// Since the value is not useful for fan2go, we ignore it, even though it technically exists and contains
		// actual data.
		return false
	case FeatureRpmSensor:
		return fan.CanReadRPM
	}
	return false
}
