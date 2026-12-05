package controller

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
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
	hardware := originalStateHardwareKey(fan.GetConfig())
	if saved.Hardware != hardware {
		ui.Warning("Fan %s: Ignoring the saved original state (%s) of other hardware (%s, now %s), using the current state as original",
			fan.GetId(), FormatFanOriginalState(saved), saved.Hardware, hardware)
		if err := f.persistence.DeleteFanOriginalState(fan.GetId()); err != nil {
			ui.Warning("Fan %s: Cannot delete the saved original state: %v", fan.GetId(), err)
		}
		return
	}

	ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?). Using the saved original state (%s) instead of the current state (%s)",
		fan.GetId(), FormatFanOriginalState(saved), FormatFanOriginalState(toFanOriginalState(current, fan.GetConfig())))
	f.useOriginalFanState(saved)
}

// useOriginalFanState makes the saved original state the original state of the fan, and marks the fan as
// not handed back: it is presumably still in the state an earlier run left behind.
func (f *DefaultFanController) useOriginalFanState(saved persistence.FanOriginalState) {
	f.originalFanState = fromFanOriginalState(saved)
	if keeper, ok := f.fan.(fans.AutomaticControlModeKeeper); ok && saved.AutomaticControlMode != nil &&
		saved.ControlMode != nil && fans.ControlMode(*saved.ControlMode) == fans.ControlModeAutomatic {
		keeper.SetLastKnownAutomaticControlMode(*saved.AutomaticControlMode)
	}
	f.originalFanStateSaved = true
	// the fan is presumably still in the state of the earlier run
	f.handbackPending = true
}

// HandBackSavedFanState hands the fan back to the original state saved under its id (see markMayWriteToFan),
// without controlling it: an earlier run didn't hand it back (e.g. it was killed). It does what that run would
// have done on exit (see restoreControlMode, with the controlMode.onExit of fan), and deletes the saved state if
// the restore was complete. Returns whether it was complete.
// fan must be created from the config the state was saved with (FanOriginalState.Fan), or from a config with
// the same hardware key. The pwmMap of the fan is not known here: onExit.speed and the full speed fallback are
// written as they are (see applyPwmMapForRestore).
func HandBackSavedFanState(p persistence.Persistence, fan fans.Fan, saved persistence.FanOriginalState) (complete bool) {
	f := &DefaultFanController{persistence: p, fan: fan, clock: util.RealClock}
	f.useOriginalFanState(saved)
	f.restoreControlModeOnce()
	return !f.handbackPending
}

// OriginalStateHardwareKey returns the hardware key of a fan config (see originalStateHardwareKey).
// cfg must be resolved like the config of a created fan (hwmon: see hwmon.UpdateFanConfigFromHwMonControllers).
func OriginalStateHardwareKey(cfg configuration.FanConfig) string {
	return originalStateHardwareKey(cfg)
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
	state := persistence.FanOriginalState{Hardware: originalStateHardwareKey(cfg), Fan: persistence.NewFanOriginalStateFan(cfg)}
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
