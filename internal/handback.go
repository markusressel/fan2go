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
	"github.com/markusressel/fan2go/internal/util"
)

// HandBackFansOfEarlierRun hands back the fans that an earlier run of fan2go didn't hand back (see
// handBackSavedFanStates), for a start that fails before RunDaemon, e.g. because the config is invalid.
// dbPath is the database to use: never one from a config that failed validation, which must not decide which
// commands fan2go runs (see checkDbPermissions). configured are the ids of the configured fans, nil if they are
// unknown. It takes the process lock of the database while it works, and does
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
	handBackSavedFanStates(persistence.NewPersistence(dbPath), dbPath, configured, nil)
}

// checkDbPermissions checks the permissions of the database file, before the hand back runs the commands of a cmd
// fan or writes the file of a file fan that were saved in it, replaceable in tests. The rules are those of the
// config file with cmd fans or sensors (see configuration.ValidateConfig): owned by root, not writable by group
// (unless it is root) or others. Otherwise a user who can write the database could make fan2go run any command,
// or write any file, as root.
var checkDbPermissions = util.CheckFilePermissionsForExecution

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
// The caller must hold the process lock of the database. dbPath is the path of the database of pers.
//
// adoptedByController returns the fan of a state that a fan controller of this run uses (see
// DefaultFanController.useSavedOriginalFanState), nil for other states. Such a fan is not handed back like on exit
// here: it is set to its saved original state (controller.WriteSavedOriginalFanState, a plain restore that ignores
// controlMode.onExit, and doesn't lower a fan in manual control that is at least as fast as its manual original
// state), and the saved state is kept (saved again with the current fan config), so its controller still uses the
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
// A cmd or file fan is only handed back from its saved fan config if the database file passes checkDbPermissions:
// the saved config decides which command runs or which file is written. Otherwise the fan is skipped with a
// warning and its saved state is kept (a controller of the fan still uses it). hwmon and nvidia fans are still
// handed back: they are only resolved among the devices of the machine, so the database can't make fan2go touch
// anything but a fan.
// Best effort: errors and panics are logged.
func handBackSavedFanStates(pers persistence.Persistence, dbPath string, configured map[string]bool, adoptedByController func(id string, state persistence.FanOriginalState) fans.Fan) {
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
	// checked once, on first use
	var dbPermissionErr error
	dbChecked := false
	checkDb := func() error {
		if !dbChecked {
			_, dbPermissionErr = checkDbPermissions(dbPath)
			dbChecked = true
		}
		return dbPermissionErr
	}
	for _, id := range ids {
		state := states[id]
		if adoptedByController != nil {
			if fan := adoptedByController(id, state); fan != nil {
				writeSavedStateOfAdoptedFan(pers, fan, state)
				continue
			}
		}
		handBackSavedFanState(pers, id, state, configured, getChips, checkDb)
	}
}

// handBackSavedFanState hands back a single fan, see handBackSavedFanStates.
func handBackSavedFanState(pers persistence.Persistence, id string, state persistence.FanOriginalState, configured map[string]bool, getChips func() []*hwmon.HwMonController, checkDb func() error) {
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
				"or configure a fan with the id %q for this device and start fan2go once (it uses the state and deletes it when it hands the fan back on exit).",
				id, state.Hardware, controller.FormatFanOriginalState(state), id)
		case !isConfigured:
			// saved by an older version
			forget("is not configured anymore")
		}
		return
	}

	if state.Fan.Cmd != nil || state.Fan.File != nil {
		if err := checkDb(); err != nil {
			ui.Warning("Fan %s: fan2go didn't hand the fan back completely the last time it ran (killed, crashed or incomplete restore?), but it is not handed back now: "+
				"the commands and file paths of cmd and file fans saved in the database are only used if the database file is owned by root and not writable by group or others (%v). "+
				"Check the fan (%s), its saved original state (%s) is kept.",
				id, err, state.Hardware, controller.FormatFanOriginalState(state))
			return
		}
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
