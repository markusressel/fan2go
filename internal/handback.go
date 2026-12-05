package internal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime/debug"
	"sort"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
)

// HandBackFansOfEarlierRun hands back the fans that an earlier run of fan2go didn't hand back (see
// handBackSavedFanStates), for a start that fails before RunDaemon, e.g. because the config is invalid.
// dbPath is the database to use: the caller must make sure that a config that failed validation doesn't decide it
// (see cmd/root.go). configured are the ids of the configured fans, nil if they are unknown. It takes the process lock of the database while it works, and does
// nothing if another process holds it (that process controls the fans) or if there is no database.
// Best effort: errors and panics are logged.
func HandBackFansOfEarlierRun(dbPath string, configured map[string]bool) {
	defer recoverHandBackPanic()
	if dbPath == "" {
		return
	}
	if _, err := os.Stat(dbPath); err != nil {
		// no database: no saved original states (don't create one)
		if !errors.Is(err, fs.ErrNotExist) {
			ui.Warning("Cannot check for fans that an earlier run of fan2go didn't hand back: %v", err)
		}
		return
	}
	release, err := persistence.AcquireProcessLock(dbPath)
	if err != nil {
		var locked *persistence.ProcessLockedError
		if errors.As(err, &locked) {
			// e.g. the daemon runs: the fans are its
			ui.Info("Not checking for fans that an earlier run of fan2go didn't hand back: %v", err)
		} else if errors.Is(err, fs.ErrPermission) {
			// e.g. a user that can't write the database of the daemon: it can't have controlled its fans either
			ui.Debug("Cannot check for fans that an earlier run of fan2go didn't hand back: %v", err)
		} else {
			ui.Warning("Cannot check for fans that an earlier run of fan2go didn't hand back: %v", err)
		}
		return
	}
	defer release()
	handBackSavedFanStates(persistence.NewPersistence(dbPath), configured, nil)
}

// recoverHandBackPanic logs a panic of the hand back (e.g. bbolt panics on a corrupt database page): it must not
// change how fan2go exits, or keep the daemon from starting.
func recoverHandBackPanic() {
	if r := recover(); r != nil {
		ui.Error("Panic while handing back the fans of an earlier run of fan2go: %v\n%s", r, debug.Stack())
	}
}

// configuredFanIds returns the ids of the given fan configs.
func configuredFanIds(fanConfigs []configuration.FanConfig) map[string]bool {
	ids := map[string]bool{}
	for _, fanConfig := range fanConfigs {
		ids[fanConfig.ID] = true
	}
	return ids
}

// getHwmonChips scans the hwmon chips, replaceable in tests
var getHwmonChips = hwmon.GetChips

// createFanForHandBack creates the fan of a saved original state (with the given id) from the fan config it was
// saved with, replaceable in tests. getChips scans the hwmon chips (once, on first use). An hwmon fan is only
// resolved among the hwmon devices with the saved identity (name, modalias, device path), so a platform regex that
// matches several chips doesn't resolve to another device.
var createFanForHandBack = func(saved persistence.FanOriginalStateFan, id string, getChips func() []*hwmon.HwMonController) (fans.Fan, error) {
	cfg := saved.FanConfig(id)
	if cfg.HwMon != nil {
		var chips []*hwmon.HwMonController
		for _, chip := range getChips() {
			if saved.HwMon.IdentityMismatch(chip.HwmonName, chip.Modalias, hwmon.DevicePath(chip.Path)) == nil {
				chips = append(chips, chip)
			}
		}
		if err := hwmon.UpdateFanConfigFromHwMonControllers(chips, &cfg); err != nil {
			return nil, err
		}
	}
	return fans.NewFan(cfg)
}

// handBackSavedFanStates hands back the fans with a saved original state (see controller.FanStateSnapshot): an
// earlier run of fan2go didn't hand them back completely (it was killed, crashed, or its restore failed), so they
// may still be in manual mode at the last PWM value of that run. It runs at startup, before any fan controller runs.
// The caller must hold the process lock of the database.
//
// adoptedByController returns the fan of a state that a fan controller of this run uses (see
// DefaultFanController.useSavedOriginalFanState), nil for other states. Such a fan is not handed back like on exit
// here: it is set to its saved original state (controller.WriteSavedOriginalFanState, a plain restore that uses
// controlMode.onExit only where the saved state doesn't say what to write: none leaves the fan untouched, a speed
// replaces an unknown original PWM; it doesn't lower a fan in manual control that is at least as fast as what it would
// write), and the saved state is kept (saved again with the current fan config), so its controller still uses the
// true original state. Until the controller takes over the fan (after the sensor warmup, or the analysis), it is not
// left at the last PWM of the earlier run, which may be low or 0. nil hands back all fans (e.g. when the start fails).
//
// The fan is found again with the config saved with the state (FanOriginalState.Fan), and only touched if it is the
// device the state was saved for (controller.SavedStateMismatch). It is handed back like on exit
// (controller.HandBackSavedFanState), and its saved state is deleted if that was complete. Otherwise it is kept:
//   - the device can't be found (e.g. its driver isn't loaded yet), but the fan is configured (or configured is nil,
//     the config is unknown): the next start tries again, and a controller of the fan uses it.
//   - the restore was incomplete (e.g. a write failed).
//
// The state of a fan that is not configured anymore and whose device can't be found is logged and deleted. A state
// without a fan config (saved by an older version) is left to the controller of a configured fan with the same id,
// else it is logged and deleted. A state whose saved fan config can't be read (e.g. saved by a newer version) is
// logged and kept.
//
// A cmd or file fan is only created from its saved fan config if the database passed its permission check
// (FanOriginalState.Trusted, see createFanFromSavedConfig). Otherwise it is skipped with a warning, and its saved
// state is kept: a controller of the fan still uses it (it uses the fan of the config, not the saved one).
// Best effort: errors and panics are logged.
func handBackSavedFanStates(pers persistence.Persistence, configured map[string]bool, adoptedByController func(id string, state persistence.FanOriginalState) fans.Fan) {
	defer recoverHandBackPanic()
	states, err := pers.LoadFanOriginalStates()
	if err != nil {
		ui.Warning("Cannot check for fans that an earlier run of fan2go didn't hand back: %v", err)
		return
	}
	ids := make([]string, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var chips []*hwmon.HwMonController
	scanned := false
	getChips := func() []*hwmon.HwMonController {
		if !scanned {
			chips = getHwmonChips()
			scanned = true
		}
		return chips
	}
	for _, id := range ids {
		state := states[id]
		if adoptedByController != nil {
			if fan := adoptedByController(id, state); fan != nil {
				writeSavedStateOfAdoptedFan(pers, fan, state)
				continue
			}
		}
		handBackSavedFanState(pers, id, state, configured, getChips)
	}
}

// handBackSavedFanState hands back a single fan, see handBackSavedFanStates.
func handBackSavedFanState(pers persistence.Persistence, id string, state persistence.FanOriginalState, configured map[string]bool, getChips func() []*hwmon.HwMonController) {
	isConfigured := configured == nil || configured[id]
	forget := func(reason string) {
		ui.Warning("Fan %s %s, but fan2go didn't hand it back completely the last time it ran (killed, crashed or incomplete restore?). Check the fan (%s), its original state was: %s. Deleting the saved state.",
			id, reason, state.Hardware, controller.FormatFanOriginalState(state))
		if err := pers.DeleteFanOriginalState(id); err != nil {
			ui.Warning("Cannot delete the saved original state of fan %s: %v", id, err)
		}
	}

	if state.Fan == nil {
		switch {
		case state.FanUnreadable:
			// kept: it may belong to a fan that is still in the state the earlier run left behind, and only the
			// version that saved it knows how to find that fan
			ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), and the saved fan config can't be read (saved by another version of fan2go?). Check the fan (%s), its original state is: %s. "+
				"The saved state is kept, and this warning repeats on every start until it is cleared: start the version of fan2go that saved it once (it hands the fan back), "+
				"or configure a fan with the id %q for this device and start fan2go once (it uses the state and deletes it when it hands the fan back on exit), "+
				"or delete it with 'fan2go fan --id %q reset' while the daemon is stopped.",
				id, state.Hardware, controller.FormatFanOriginalState(state), id, id)
		case !isConfigured:
			// saved by an older version
			forget("is not configured anymore")
		}
		return
	}

	fan, err := createFanFromSavedConfig(id, state, getChips)
	if errors.Is(err, persistence.ErrUntrustedDatabase) {
		ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), but it is not handed back now: %v. "+
			"Check the fan (%s), its saved original state (%s) is kept.",
			id, err, state.Hardware, controller.FormatFanOriginalState(state))
		return
	}
	if err != nil {
		if isConfigured {
			ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), and it can't be handed back now: %v. Its saved original state (%s) is kept, it is used once the fan is found. "+
				"If the device is gone for good, delete the state with 'fan2go fan --id %q reset' while the daemon is stopped.",
				id, err, controller.FormatFanOriginalState(state), id)
			return
		}
		forget(fmt.Sprintf("is not configured anymore and can't be found (%v)", err))
		return
	}

	ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?). Handing it back like on exit, its saved original state is: %s.",
		id, controller.FormatFanOriginalState(state))
	if !controller.HandBackSavedFanState(pers, fan, state) {
		ui.Warning("Fan %s: Could not hand the fan back completely, its saved original state is kept and the next start tries again. "+
			"Check the fan; to try once more and then delete the state, run 'fan2go fan --id %q reset' while the daemon is stopped.", id, id)
	}
}

// ResetSavedFanState hands back the fan of the original state saved under id, like the start does for a fan that no
// controller uses (see handBackSavedFanState: with the saved fan config and its controlMode.onExit), and then deletes
// the saved state, also if the hand back was incomplete or the fan can't be found or created: the user asked to clear
// it (fan reset). The fan is created with createFanFromSavedConfig, so the saved config of a cmd or file fan from an
// untrusted database is not used; its state is deleted all the same. The caller must hold the process lock of the database. Returns false if there is no saved state.
func ResetSavedFanState(pers persistence.Persistence, id string) (found bool, err error) {
	state, err := pers.LoadFanOriginalState(id)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.Is(err, persistence.ErrCorruptData):
		// logged and deleted by the persistence
		return true, nil
	case err != nil:
		return false, fmt.Errorf("cannot load the saved original state of fan %s: %w", id, err)
	}

	ui.Info("Fan %s: Found a saved original state (%s) for %s: fan2go didn't hand the fan back completely the last time it ran.",
		id, controller.FormatFanOriginalState(state), state.Hardware)
	if state.Fan == nil {
		ui.Warning("Fan %s: The saved state doesn't contain a usable fan config (saved by another version of fan2go?), so the fan can't be handed back. Check the fan (%s), its original state was: %s.",
			id, state.Hardware, controller.FormatFanOriginalState(state))
	} else if fan, err := createFanFromSavedConfig(id, state, getHwmonChips); err != nil {
		ui.Warning("Fan %s: Cannot hand the fan back: %v. Check the fan (%s), its original state was: %s.",
			id, err, state.Hardware, controller.FormatFanOriginalState(state))
	} else if controller.HandBackSavedFanState(pers, fan, state) {
		ui.Info("Fan %s: Handed the fan back like on exit.", id)
	} else {
		ui.Warning("Fan %s: Could not hand the fan back completely. Check the fan (%s), its original state was: %s.",
			id, state.Hardware, controller.FormatFanOriginalState(state))
	}
	if err := pers.DeleteFanOriginalState(id); err != nil {
		return true, fmt.Errorf("cannot delete the saved original state of fan %s: %w", id, err)
	}
	ui.Info("Fan %s: Deleted the saved original state.", id)
	return true, nil
}

// createFanFromSavedConfig creates the fan of a saved original state, and checks that it is the device the state
// was saved for. Every hand back from a saved state must create its fan here: it is the only place that checks
// that the saved fan config may be used (see checkSavedFanConfigTrusted). It returns an error that wraps
// persistence.ErrUntrustedDatabase if it may not.
func createFanFromSavedConfig(id string, state persistence.FanOriginalState, getChips func() []*hwmon.HwMonController) (fan fans.Fan, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	if err := checkSavedFanConfigTrusted(state); err != nil {
		return nil, err
	}
	fan, err = createFanForHandBack(*state.Fan, id, getChips)
	if err != nil {
		return nil, err
	}
	if err := controller.SavedStateMismatch(state, fan.GetConfig()); err != nil {
		return nil, fmt.Errorf("found other hardware: %w", err)
	}
	return fan, nil
}

// checkSavedFanConfigTrusted returns an error that wraps persistence.ErrUntrustedDatabase if the saved fan config of
// state may not be used to create its fan: only hwmon and nvidia fans are created from the saved config of a
// database that failed the permission check (FanOriginalState.Trusted). They are only resolved among the devices
// of the machine, so the database can't make fan2go touch anything but a fan. The saved config of any other fan
// (cmd: which commands run; file: which file is written, as root) is only used from a database that passed it.
func checkSavedFanConfigTrusted(state persistence.FanOriginalState) error {
	if state.Trusted {
		return nil
	}
	saved := state.Fan
	if saved != nil && (saved.HwMon != nil || saved.Nvidia != nil) && saved.Cmd == nil && saved.File == nil {
		return nil
	}
	reason := state.UntrustedReason
	if reason == nil {
		reason = errors.New("the database wasn't checked")
	}
	return fmt.Errorf("the saved config of this fan type is only used if the database file and its directory are owned by root or the user fan2go runs as, and not writable by group or others: %w (%w)",
		reason, persistence.ErrUntrustedDatabase)
}

// writeSavedStateOfAdoptedFan sets a fan whose controller uses its saved original state to that state, see
// handBackSavedFanStates. The saved state is kept for the controller.
func writeSavedStateOfAdoptedFan(pers persistence.Persistence, fan fans.Fan, state persistence.FanOriginalState) {
	defer func() {
		if r := recover(); r != nil {
			ui.Error("Fan %s: Panic while setting the fan to its saved original state: %v\n%s", fan.GetId(), r, debug.Stack())
		}
	}()
	ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?). Setting it to its saved original state (%s) until its controller takes over.",
		fan.GetId(), controller.FormatFanOriginalState(state))
	if !controller.WriteSavedOriginalFanState(pers, fan, state) {
		ui.Warning("Fan %s: Could not set the fan to its saved original state completely.", fan.GetId())
	}
}

// adoptedByControllerOf returns a function for handBackSavedFanStates that returns the fan of fanMap a saved state
// belongs to (same id, and the device of that fan): its controller uses it. It returns nil for other states.
func adoptedByControllerOf(fanMap map[configuration.FanConfig]fans.Fan) func(id string, state persistence.FanOriginalState) fans.Fan {
	return func(id string, state persistence.FanOriginalState) fans.Fan {
		for _, fan := range fanMap {
			if fan.GetId() == id {
				if controller.SavedStateMismatch(state, fan.GetConfig()) == nil {
					return fan
				}
				return nil
			}
		}
		return nil
	}
}
