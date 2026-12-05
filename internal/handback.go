package internal

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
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
// Best effort: errors are logged.
func HandBackFansOfEarlierRun(dbPath string, configured map[string]bool) {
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
	handBackSavedFanStates(persistence.NewPersistence(dbPath), configured)
}

// configuredFanIds returns the ids of the given fan configs.
func configuredFanIds(fanConfigs []configuration.FanConfig) map[string]bool {
	ids := map[string]bool{}
	for _, fanConfig := range fanConfigs {
		ids[fanConfig.ID] = true
	}
	return ids
}

// createFanForHandBack creates the fan of a saved original state from the config it was saved with,
// replaceable in tests. getChips scans the hwmon chips (once, on first use).
var createFanForHandBack = func(cfg configuration.FanConfig, getChips func() []*hwmon.HwMonController) (fans.Fan, error) {
	if cfg.HwMon != nil {
		hwMonConfig := *cfg.HwMon
		cfg.HwMon = &hwMonConfig
		if err := hwmon.UpdateFanConfigFromHwMonControllers(getChips(), &cfg); err != nil {
			return nil, err
		}
	}
	return fans.NewFan(cfg)
}

// handBackSavedFanStates hands back every fan with a saved original state (see controller.FanStateSnapshot):
// an earlier run of fan2go didn't hand it back completely (it was killed, crashed, or its restore failed), so it
// may still be in manual mode at the last PWM value of that run. This runs at startup, before any fan controller
// and before the objects of the config are created, so a fan is handed back even if the start fails later, and
// whether or not the fan is still configured. The caller must hold the process lock of the database.
//
// The fan is found again with the config saved with the state (FanOriginalState.Fan), and handed back like on exit
// (controller.HandBackSavedFanState). Its saved state is deleted if that was complete. Otherwise it is kept:
//   - the device can't be found (e.g. its driver isn't loaded yet), but the fan is configured (or configured is nil,
//     the config is unknown): the next start tries again, and a controller of the fan uses it (see
//     DefaultFanController.useSavedOriginalFanState).
//   - the restore was incomplete (e.g. a write failed).
//
// The state of a fan that is not configured anymore and whose device can't be found is logged and deleted. A state
// saved by a version of fan2go that didn't save the fan config is handled as before: it is left to the controller
// of a configured fan with the same id, else it is logged and deleted.
// Best effort: errors are logged.
func handBackSavedFanStates(pers persistence.Persistence, configured map[string]bool) {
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
			chips = hwmon.GetChips()
			scanned = true
		}
		return chips
	}
	for _, id := range ids {
		handBackSavedFanState(pers, id, states[id], configured, getChips)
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
		// saved by an older version
		if !isConfigured {
			forget("is not configured anymore")
		}
		return
	}

	fan, err := createFanFromSavedConfig(state.Fan.FanConfig(id), state.Hardware, getChips)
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
func createFanFromSavedConfig(cfg configuration.FanConfig, hardware string, getChips func() []*hwmon.HwMonController) (fan fans.Fan, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	fan, err = createFanForHandBack(cfg, getChips)
	if err != nil {
		return nil, err
	}
	if key := controller.OriginalStateHardwareKey(fan.GetConfig()); key != hardware {
		return nil, fmt.Errorf("found %s instead of %s", key, hardware)
	}
	return fan, nil
}
