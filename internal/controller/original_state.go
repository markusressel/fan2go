package controller

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

// The original fan state (FanStateSnapshot) is also saved in the database while fan2go controls a fan:
// it is saved right before fan2go may write to the fan (markMayWriteToFan), and deleted once fan2go handed the
// fan back completely (forgetOriginalFanState). If fan2go is killed in between, the next run finds the saved
// state and restores the fan to it, instead of to the state the killed run left behind
// (useSavedOriginalFanState). All of this is best effort: database errors are logged, and the controller
// continues with the state it read from the fan.
// The saved state also contains the part of the fan config needed to find the fan and hand it back, so every start
// of the daemon hands such fans back before any controller runs, also if the start fails or the fan is not
// configured anymore (HandBackSavedFanState). A controller only uses a saved state if that didn't work.

// originalStateHardwareKey identifies the device a saved original fan state belongs to. It is built from
// the stable config values (not from resolved sysfs paths, which may change between boots), so a saved state
// is not applied to another device if the config of a fan id changes.
func originalStateHardwareKey(cfg configuration.FanConfig) string {
	switch {
	case cfg.HwMon != nil:
		return fmt.Sprintf("hwmon:%s/%d/pwm%d", cfg.HwMon.Platform, cfg.HwMon.Index, cfg.HwMon.PwmChannel)
	case cfg.Nvidia != nil:
		return fmt.Sprintf("nvidia:%s/%d", cfg.Nvidia.Device, cfg.Nvidia.Index)
	case cfg.File != nil:
		return "file:" + cfg.File.Path
	case cfg.Cmd != nil && cfg.Cmd.SetPwm != nil:
		return "cmd:" + strings.Join(append([]string{cfg.Cmd.SetPwm.Exec}, cfg.Cmd.SetPwm.Args...), " ")
	default:
		return "unknown"
	}
}

// useSavedOriginalFanState replaces the snapshot that was just read from the fan with the original state
// saved in the database, if there is one for the same hardware: then an earlier run didn't hand the fan back
// (e.g. it was killed), and the fan is still in the state that run left behind.
func (f *DefaultFanController) useSavedOriginalFanState() {
	if f.persistence == nil {
		return
	}
	fan := f.fan
	saved, err := f.persistence.LoadFanOriginalState(fan.GetId())
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
		case errors.Is(err, persistence.ErrCorruptData):
			// logged by the persistence
		default:
			// the saved state may exist: don't overwrite or delete it, the next run may be able to use it
			f.originalFanStateUnusable = true
			ui.Warning("Fan %s: Cannot load the saved original state, using the current state as original: %v", fan.GetId(), err)
		}
		return
	}

	current := f.originalFanState
	if err := SavedStateMismatch(saved, fan.GetConfig()); err != nil {
		ui.Warning("Fan %s: Ignoring the saved original state (%s) of other hardware (%v), using the current state as original",
			fan.GetId(), FormatFanOriginalState(saved), err)
		f.keepSavedStateOfOtherHardware(saved)
		return
	}

	ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?). Using the saved original state (%s) instead of the current state (%s)",
		fan.GetId(), FormatFanOriginalState(saved), FormatFanOriginalState(toFanOriginalState(current, fan.GetConfig())))
	saved = saveWithCurrentFanConfig(f.persistence, fan, saved)
	f.useOriginalFanState(saved)
}

// saveWithCurrentFanConfig saves the saved original state of fan again with the current config of the fan, if it was
// saved without it: by an older version (or its fan config can't be read), or with the config of the earlier run
// (e.g. another controlMode.onExit or pwmMap). So a hand back without a controller of the fan (e.g. after an
// incomplete restore, see handBackSavedFanStates) does what the current config asks for. The original control mode
// and PWM are kept. Returns the state with the current fan config (also if it can't be saved).
func saveWithCurrentFanConfig(p persistence.Persistence, fan fans.Fan, saved persistence.FanOriginalState) persistence.FanOriginalState {
	fanConfig := newOriginalStateFan(fan.GetConfig())
	if saved.Fan != nil && reflect.DeepEqual(*saved.Fan, *fanConfig) {
		return saved
	}
	saved.Fan = fanConfig
	saved.FanUnreadable = false
	if p == nil {
		return saved
	}
	if err := p.SaveFanOriginalState(fan.GetId(), saved); err != nil {
		ui.Warning("Fan %s: Cannot save the fan config with the saved original state: %v", fan.GetId(), err)
	}
	return saved
}

// keepSavedStateOfOtherHardware moves a saved original state that belongs to other hardware than the fan (e.g. its
// pwmChannel changed in the config, and the earlier run didn't hand the old device back) out of the way, to the key
// otherHardwareStateKeys: the start hands that device back, or forgets it if it isn't found anymore. If that key holds
// the saved state of another device already, the next free key with a number is used. If it
// holds one of the same device, that one is kept: it was saved earlier, so it is the more original state of the
// device. If all of that fails, the state is treated like one that can't be loaded: it is neither overwritten nor
// deleted (see originalFanStateUnusable), so this fan has no saved original state in this Run.
func (f *DefaultFanController) keepSavedStateOfOtherHardware(saved persistence.FanOriginalState) {
	id := f.fan.GetId()
	err := f.moveSavedStateOfOtherHardware(id, saved)
	if err != nil {
		ui.Warning("Fan %s: Cannot move the saved original state of the other hardware out of the way, keeping it: %v", id, err)
		f.originalFanStateUnusable = true
	}
}

// moveSavedStateOfOtherHardware moves the saved original state saved of fan id to a free key, see
// keepSavedStateOfOtherHardware.
func (f *DefaultFanController) moveSavedStateOfOtherHardware(id string, saved persistence.FanOriginalState) error {
	for _, key := range otherHardwareStateKeys(id, saved.Hardware) {
		existing, err := f.persistence.LoadFanOriginalState(key)
		switch {
		case err == nil:
			if !sameDevice(existing, saved) {
				continue
			}
			// keep the earlier state of the device
			ui.Info("Fan %s: The saved original state of the other hardware (%s) is saved under %q already (%s), keeping that earlier one and dropping this one (%s)",
				id, saved.Hardware, key, FormatFanOriginalState(existing), FormatFanOriginalState(saved))
		case errors.Is(err, os.ErrNotExist), errors.Is(err, persistence.ErrCorruptData):
			if err := f.persistence.SaveFanOriginalState(key, saved); err != nil {
				return err
			}
		default:
			return err
		}
		return f.persistence.DeleteFanOriginalState(id)
	}
	return fmt.Errorf("the saved original states of other hardware of fan %s use all keys", id)
}

// maxOtherHardwareStateKeys is the number of keys otherHardwareStateKeys returns.
const maxOtherHardwareStateKeys = 100

// otherHardwareStateKeys returns the keys a saved original state of a fan id is moved to if the fan id now belongs
// to other hardware (see keepSavedStateOfOtherHardware), in the order they are tried: "<id> (<hardware>)", then
// "<id> (<hardware>) #2", "#3", ...
func otherHardwareStateKeys(id string, hardware string) []string {
	key := id + " (" + hardware + ")"
	keys := []string{key}
	for i := 2; i <= maxOtherHardwareStateKeys; i++ {
		keys = append(keys, fmt.Sprintf("%s #%d", key, i))
	}
	return keys
}

// sameDevice returns true if the saved original states a and b belong to the same device: the same hardware key, and
// for hwmon fans the same identity of the hwmon device (see SavedStateMismatch). If the identity of one of them is
// unknown, they don't.
func sameDevice(a persistence.FanOriginalState, b persistence.FanOriginalState) bool {
	if a.Hardware != b.Hardware {
		return false
	}
	if !strings.HasPrefix(a.Hardware, "hwmon:") {
		return true
	}
	if a.Fan == nil || a.Fan.HwMon == nil || b.Fan == nil || b.Fan.HwMon == nil {
		return false
	}
	ha, hb := a.Fan.HwMon, b.Fan.HwMon
	return ha.HwmonName == hb.HwmonName && ha.Modalias == hb.Modalias && ha.DevicePath == hb.DevicePath
}

// SavedStateMismatch returns why the saved original state doesn't belong to the device of the fan with the given
// (resolved) config, or nil if it does: the hardware key differs, or for hwmon fans, the identity of the hwmon
// device (name, modalias, device path) differs from the saved one.
func SavedStateMismatch(saved persistence.FanOriginalState, cfg configuration.FanConfig) error {
	if key := originalStateHardwareKey(cfg); key != saved.Hardware {
		return fmt.Errorf("saved for %s, the fan is %s", saved.Hardware, key)
	}
	if saved.Fan == nil || saved.Fan.HwMon == nil || cfg.HwMon == nil {
		return nil
	}
	return saved.Fan.HwMon.IdentityMismatch(cfg.HwMon.HwmonName, cfg.HwMon.Modalias, hwmon.DevicePath(cfg.HwMon.SysfsPath))
}

// newOriginalStateFan returns the part of the (resolved) fan config cfg that is saved with its original state.
func newOriginalStateFan(cfg configuration.FanConfig) *persistence.FanOriginalStateFan {
	devicePath := ""
	if cfg.HwMon != nil {
		devicePath = hwmon.DevicePath(cfg.HwMon.SysfsPath)
	}
	return persistence.NewFanOriginalStateFan(cfg, devicePath)
}

// useOriginalFanState makes the saved original state the original state of the fan, and marks the fan as
// not handed back: it is presumably still in the state an earlier run left behind.
func (f *DefaultFanController) useOriginalFanState(saved persistence.FanOriginalState) {
	f.originalFanState = fromFanOriginalState(saved)
	if keeper, ok := f.fan.(fans.AutomaticControlModeKeeper); ok && saved.AutomaticControlMode != nil &&
		saved.ControlMode != nil && fans.ControlMode(*saved.ControlMode) == fans.ControlModeAutomatic {
		keeper.SetLastKnownAutomaticControlMode(saved.AutomaticControlMode)
	}
	f.originalFanStateSaved = true
	// the fan is presumably still in the state of the earlier run
	f.handbackPending = true
}

// HandBackSavedFanState hands the fan back to the original state saved under its id (see markMayWriteToFan),
// without controlling it: an earlier run didn't hand it back (e.g. it was killed). It does what that run would
// have done on exit (see restoreControlMode, with the controlMode.onExit of fan), and deletes the saved state if
// the restore was complete. Returns whether it was complete.
// fan must be the device the state was saved for (see SavedStateMismatch), created from a config with the
// configured pwmMap of the fan. onExit.speed and the full speed fallback are mapped like on exit before the pwmMap
// was computed (see ResolveRestorePwmMap): through the configured pwmMap, else the saved maps of the fan id (loaded
// with the short database timeout), else full speed (raw 255).
func HandBackSavedFanState(p persistence.Persistence, fan fans.Fan, saved persistence.FanOriginalState) (complete bool) {
	f := &DefaultFanController{persistence: p, fan: fan, clock: util.RealClock}
	f.useOriginalFanState(saved)
	f.loadSavedPwmMapsForRestore()
	f.restoreControlModeOnce()
	return !f.handbackPending
}

// WriteSavedOriginalFanState sets fan to the original state saved under its id, without controlling it, and without
// deleting the saved state: a controller of this run uses it (see useSavedOriginalFanState) and takes over the fan
// later. Until then, the fan is not left in the state an earlier run left behind (e.g. it was killed while it set a
// low PWM). It is a plain restore (see restoreControlMode with controlMode.onExit restore): the original state is what
// the fan had before fan2go took it over. controlMode.onExit is only used where the original state doesn't say what
// to write:
//   - none: a fan whose original PWM is unknown, and that the restore wouldn't hand back to automatic control, is
//     not touched, like on exit, instead of being set to full speed. A known original state is still written: the
//     earlier run may have left the fan at a low PWM (e.g. 0 during an analysis), and it may take minutes until the
//     controller takes over.
//   - speed: an unknown original PWM is written as this speed (mapped like on exit, see restorePwmMapper), instead of
//     full speed.
//
// Otherwise, an unknown original PWM is written as full speed (raw 255), like on a restore before the pwmMap is known.
// A fan that is not slower than what would be written is not touched (see notSlowerThanOriginal).
// fan must be the device the state was saved for (see SavedStateMismatch). Returns whether the restore was complete
// (true if the fan wasn't touched).
//
// The saved state is saved again with the current config of the fan (see saveWithCurrentFanConfig) in p, so a hand
// back before its controller ran (e.g. the daemon is stopped right after the start) uses the current onExit.
func WriteSavedOriginalFanState(p persistence.Persistence, fan fans.Fan, saved persistence.FanOriginalState) (complete bool) {
	saveWithCurrentFanConfig(p, fan, saved)
	var onExit *configuration.OnExitConfig
	if cfg := fan.GetConfig().ControlMode; cfg != nil {
		onExit = cfg.OnExit
	}
	if onExit != nil && onExit.None != nil && saved.Pwm == nil && !restoreHandsBackToAutomatic(fan, saved) {
		ui.Info("Fan %s: Original PWM value is unknown, leaving the fan as it is until its controller takes over (controlMode.onExit: none) instead of setting it to full speed, its saved original state is: %s",
			fan.GetId(), FormatFanOriginalState(saved))
		return true
	}
	f := &DefaultFanController{persistence: p, fan: fan, clock: util.RealClock, ignoreOnExit: true}
	toWrite := saved
	if saved.Pwm == nil && onExit != nil && onExit.Speed != nil {
		// written by restoreControlMode where it needs the original PWM; the saved state itself is not changed
		f.loadSavedPwmMapsForRestore()
		raw := f.restorePwmMapper()(*onExit.Speed)
		ui.Info("Fan %s: Original PWM value is unknown, using controlMode.onExit.speed %d (PWM %d) for it until its controller takes over",
			fan.GetId(), *onExit.Speed, raw)
		toWrite.Pwm = &raw
	}
	if pwm, ok := notSlowerThanOriginal(fan, toWrite); ok {
		ui.Info("Fan %s: Leaving the fan at PWM %d until its controller takes over, its saved original state (%s) is not faster",
			fan.GetId(), pwm, FormatFanOriginalState(toWrite))
		return true
	}
	f.useOriginalFanState(toWrite)
	_, complete = f.restoreControlMode()
	return complete
}

// restoreHandsBackToAutomatic returns true if a plain restore of the saved original state hands fan back to automatic
// control without writing a PWM (see restoreControlMode and restoreUnknownControlMode): fan can write its control mode,
// and the original one is automatic or unknown.
func restoreHandsBackToAutomatic(fan fans.Fan, saved persistence.FanOriginalState) bool {
	if !fan.Supports(fans.FeatureControlModeWrite) {
		// e.g. the state was saved while the cmd fan had a setMode command
		return false
	}
	return saved.ControlMode == nil || fans.ControlMode(*saved.ControlMode) == fans.ControlModeAutomatic
}

// notSlowerThanOriginal returns true, and the current PWM, if the fan doesn't need to be set to its saved original
// state to run at least as fast as in it: the original state is manual control at a known PWM, and the fan is in
// manual control at a PWM at or above it now (e.g. the earlier run was killed under load). An original automatic or
// other control mode is always written, and so is the original state if the current state can't be read.
func notSlowerThanOriginal(fan fans.Fan, saved persistence.FanOriginalState) (pwm int, ok bool) {
	if saved.Pwm == nil || !fan.Supports(fans.FeaturePwmSensor) {
		return 0, false
	}
	if saved.ControlMode != nil {
		if fans.ControlMode(*saved.ControlMode) != fans.ControlModePWM {
			return 0, false
		}
	} else if fan.Supports(fans.FeatureControlModeWrite) {
		// the restore hands the fan back to automatic control (see restoreUnknownControlMode)
		return 0, false
	}
	if fan.Supports(fans.FeatureControlModeRead) {
		mode, err := fan.GetControlMode()
		if err != nil || mode != fans.ControlModePWM {
			return 0, false
		}
	} else if fan.Supports(fans.FeatureControlModeWrite) {
		// the current control mode is unknown
		return 0, false
	}
	pwm, err := fan.GetPwm()
	if err != nil || pwm < *saved.Pwm {
		return 0, false
	}
	return pwm, true
}

// markMayWriteToFan is called right before fan2go may write to the fan (it takes control of it):
// it sets mayHaveWrittenToFan, and saves the original fan state in the database, unless it is saved already.
//
// It accesses the database, which may take up to the lock timeout of the original state functions (5 s).
// That's acceptable also in the update loop (on recovery after onSensorFailure: restore): it happens rarely,
// at most once per Run if the database is unusable, and the fan is handed back meanwhile.
func (f *DefaultFanController) markMayWriteToFan() {
	f.mayHaveWrittenToFan = true
	if f.originalFanStateSaved || f.originalFanStateSaveFailed || f.originalFanState == nil || f.persistence == nil {
		return
	}
	if f.originalFanStateUnusable {
		// loading failed before (e.g. the database was locked): try again, a saved state may exist. The fan is
		// still in the state the snapshot was taken in, or fan2go handed it back since.
		f.originalFanStateUnusable = false
		f.useSavedOriginalFanState()
		if f.originalFanStateUnusable {
			// don't try (and log) again in this Run
			f.originalFanStateSaveFailed = true
			return
		}
		if f.originalFanStateSaved {
			// found a saved state, it is in use now
			return
		}
	}
	fan := f.fan
	state := toFanOriginalState(f.originalFanState, fan.GetConfig())
	if err := f.persistence.SaveFanOriginalState(fan.GetId(), state); err != nil {
		ui.Warning("Fan %s: Cannot save the original state, it can't be restored if fan2go is killed: %v", fan.GetId(), err)
		f.originalFanStateSaveFailed = true
		return
	}
	f.originalFanStateSaved = true
}

// forgetOriginalFanState deletes the saved original fan state, after fan2go handed the fan back completely.
func (f *DefaultFanController) forgetOriginalFanState() {
	if !f.originalFanStateSaved || f.persistence == nil {
		return
	}
	f.originalFanStateSaved = false
	if err := f.persistence.DeleteFanOriginalState(f.fan.GetId()); err != nil {
		ui.Warning("Fan %s: Cannot delete the saved original state, the next run will use it again: %v", f.fan.GetId(), err)
	}
}

// toFanOriginalState returns the state to save for the snapshot of the fan with the config cfg.
func toFanOriginalState(snapshot *FanStateSnapshot, cfg configuration.FanConfig) persistence.FanOriginalState {
	state := persistence.FanOriginalState{Hardware: originalStateHardwareKey(cfg), Fan: newOriginalStateFan(cfg)}
	if snapshot == nil {
		return state
	}
	if snapshot.ControlMode != nil {
		mode := int(*snapshot.ControlMode)
		state.ControlMode = &mode
	}
	state.AutomaticControlMode = copyInt(snapshot.AutomaticControlModeValue)
	state.Pwm = copyInt(snapshot.PwmValue)
	return state
}

func fromFanOriginalState(state persistence.FanOriginalState) *FanStateSnapshot {
	snapshot := &FanStateSnapshot{
		PwmValue:                  copyInt(state.Pwm),
		AutomaticControlModeValue: copyInt(state.AutomaticControlMode),
	}
	if state.ControlMode != nil {
		mode := fans.ControlMode(*state.ControlMode)
		snapshot.ControlMode = &mode
	}
	return snapshot
}

// FormatFanOriginalState formats a saved original fan state for log messages.
func FormatFanOriginalState(state persistence.FanOriginalState) string {
	format := func(v *int) string {
		if v == nil {
			return "unknown"
		}
		return strconv.Itoa(*v)
	}
	mode := format(state.ControlMode)
	if state.AutomaticControlMode != nil {
		mode += " (driver value " + format(state.AutomaticControlMode) + ")"
	}
	return "control mode " + mode + ", PWM " + format(state.Pwm)
}

func copyInt(v *int) *int {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
