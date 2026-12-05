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
// dbPath is the database to use (it may come from a config that failed validation). configured are the ids of the
// configured fans, nil if they are unknown. It takes the process lock of the database while it works, and does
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
// adoptedByController returns true for a state that a fan controller of this run uses (see
// DefaultFanController.useSavedOriginalFanState); such a fan is not handed back here, so its controller keeps the
// true original state and takes over the fan right away. nil hands back all fans (e.g. when the start fails).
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
// Best effort: errors and panics are logged.
func handBackSavedFanStates(pers persistence.Persistence, configured map[string]bool, adoptedByController func(id string, state persistence.FanOriginalState) bool) {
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
		if adoptedByController != nil && adoptedByController(id, state) {
			continue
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
			ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), and the saved fan config can't be read. Check the fan (%s), its original state is: %s.",
				id, state.Hardware, controller.FormatFanOriginalState(state))
		case !isConfigured:
			// saved by an older version
			forget("is not configured anymore")
		}
		return
	}

	fan, err := createFanFromSavedConfig(id, state, getChips)
	if err != nil {
		if isConfigured {
			ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), and it can't be handed back now: %v. Its saved original state (%s) is kept, it is used once the fan is found.",
				id, err, controller.FormatFanOriginalState(state))
			return
		}
		forget(fmt.Sprintf("is not configured anymore and can't be found (%v)", err))
		return
	}

	ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?). Handing it back like on exit, its saved original state is: %s.",
		id, controller.FormatFanOriginalState(state))
	if !controller.HandBackSavedFanState(pers, fan, state) {
		ui.Warning("Fan %s: Could not hand the fan back completely, its saved original state is kept.", id)
	}
}

// createFanFromSavedConfig creates the fan of a saved original state, and checks that it is the device the state
// was saved for.
func createFanFromSavedConfig(id string, state persistence.FanOriginalState, getChips func() []*hwmon.HwMonController) (fan fans.Fan, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	fan, err = createFanForHandBack(*state.Fan, id, getChips)
	if err != nil {
		return nil, err
	}
	if err := controller.SavedStateMismatch(state, fan.GetConfig()); err != nil {
		return nil, fmt.Errorf("found other hardware: %w", err)
	}
	return fan, nil
}

// adoptedByControllerOf returns a function for handBackSavedFanStates that returns true for the saved state of a
// fan of fanMap, if it belongs to the device of that fan: its controller uses it.
func adoptedByControllerOf(fanMap map[configuration.FanConfig]fans.Fan) func(id string, state persistence.FanOriginalState) bool {
	return func(id string, state persistence.FanOriginalState) bool {
		for _, fan := range fanMap {
			if fan.GetId() == id {
				return controller.SavedStateMismatch(state, fan.GetConfig()) == nil
			}
		}
		return false
	}
}
