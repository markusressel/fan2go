package controller

import (
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

// controlMode.onExit.speed (and the full speed fallback of the restore) is a target value: it is mapped through
// the pwmMap of the fan, like the targets of the control loop. The restore must write the same value no matter
// when the controller stops, also before the pwmMap has been computed (during the startup or the fan analysis).
// Then it uses the pwmMap the controller would compute, as far as it is known without measuring the fan
// (ResolveRestorePwmMap). The restore doesn't access the database: the saved maps are loaded when the controller
// starts (loadSavedPwmMapsForRestore).

// ResolveRestorePwmMap returns the pwmMap that a fan controller uses for the fan (see computePwmMap), as far as
// it is known without measuring the fan, in the order computePwmMap uses:
//  1. the configured pwmMap (identity, values, linear),
//  2. the saved pwmMap,
//  3. the pwmMap autodetected from the setPwmToGetPwmMap: the configured one (or the readback formula of a known
//     hardware quirks entry), else the saved one, else measuredSetPwmToGetPwmMap (measured or loaded by a running
//     controller, nil if none), else the identity if it can't be measured (no PWM readback, or
//     assumePwmMapIdentity).
//
// It returns nil if none of these is known, and a description of the source for the log.
// It accesses neither the database nor the fan (only its config and features). fan must not be nil; for a nil
// fan, it returns nil. saved and measuredSetPwmToGetPwmMap may be empty.
func ResolveRestorePwmMap(fan fans.Fan, saved persistence.SavedPwmMaps, measuredSetPwmToGetPwmMap map[int]int,
	assumePwmMapIdentity bool) (pwmMap *[256]int, source string) {
	if fan == nil {
		return nil, ""
	}
	configured, _, err := configuredPwmMap(fan.GetConfig())
	if err != nil {
		ui.Warning("Fan %s: Error expanding the configured pwmMap: %v", fan.GetId(), err)
	} else if configured != nil {
		return configured, "configured pwmMap"
	}

	if len(saved.PwmMap) == 256 {
		var mapping [256]int
		copy(mapping[:], saved.PwmMap)
		return &mapping, "saved pwmMap"
	}

	setPwmToGetPwmMap, setPwmToGetPwmMapSource := restoreSetPwmToGetPwmMap(fan, saved, measuredSetPwmToGetPwmMap, assumePwmMapIdentity)
	if setPwmToGetPwmMap == nil {
		return nil, ""
	}
	mapping := autodetectedPwmMap(fan, setPwmToGetPwmMap)
	return &mapping, "pwmMap computed from the " + setPwmToGetPwmMapSource
}

// restoreSetPwmToGetPwmMap returns the setPwmToGetPwmMap the autodetected pwmMap is computed from, as far as it
// is known without measuring the fan (see ResolveRestorePwmMap), and a description of the source for the log.
func restoreSetPwmToGetPwmMap(fan fans.Fan, saved persistence.SavedPwmMaps, measuredSetPwmToGetPwmMap map[int]int,
	assumePwmMapIdentity bool) (setPwmToGetPwmMap map[int]int, source string) {
	configured, description, err := configuredSetPwmToGetPwmMap(fan, assumePwmMapIdentity)
	if err != nil {
		ui.Warning("Fan %s: Error expanding the configured setPwmToGetPwmMap: %v", fan.GetId(), err)
	} else if configured != nil {
		return configured, description
	}
	if len(saved.SetPwmToGetPwmMap) > 0 {
		return saved.SetPwmToGetPwmMap, "saved set→get PWM map"
	}
	if len(measuredSetPwmToGetPwmMap) > 0 {
		return measuredSetPwmToGetPwmMap, "measured set→get PWM map"
	}
	if !fan.Supports(fans.FeaturePwmSensor) || assumePwmMapIdentity {
		// computeSetPwmToGetPwmMapAutomatically assumes the identity without measuring
		identity, _ := util.InterpolateLinearlyInt(&map[int]int{0: 0, 255: 255}, 0, 255)
		return identity, "identity set→get PWM map"
	}
	return nil, ""
}

// LoadRestorePwmMap is ResolveRestorePwmMap for a restore without a running controller: it loads the saved maps
// of the fan first, waiting at most the short database timeout of the original state functions.
// If they can't be loaded, the error is returned together with the pwmMap resolved without them.
// fan must not be nil; for a nil fan, it returns nil without accessing the database. Without persistence (nil),
// the pwmMap is resolved without the saved maps.
func LoadRestorePwmMap(p persistence.Persistence, fan fans.Fan) (pwmMap *[256]int, source string, err error) {
	if fan == nil {
		return nil, "", nil
	}
	var saved persistence.SavedPwmMaps
	if p != nil {
		saved, err = p.LoadFanSavedPwmMaps(fan.GetId())
		if err != nil {
			saved = persistence.SavedPwmMaps{}
		}
	}
	pwmMap, source = ResolveRestorePwmMap(fan, saved, nil, false)
	return pwmMap, source, err
}

// loadSavedPwmMapsForRestore loads the saved maps of the fan for the restore (see ResolveRestorePwmMap), so the
// restore doesn't access the database. Not needed if the pwmMap is configured.
func (f *DefaultFanController) loadSavedPwmMapsForRestore() {
	f.savedPwmMaps = persistence.SavedPwmMaps{}
	f.savedPwmMapsErr = nil
	if f.persistence == nil {
		return
	}
	if configured, _, err := configuredPwmMap(f.fan.GetConfig()); err == nil && configured != nil {
		return
	}
	saved, err := f.persistence.LoadFanSavedPwmMaps(f.fan.GetId())
	if err != nil {
		f.savedPwmMapsErr = err
		ui.Warning("Fan %s: Cannot load the saved pwmMap: %v. If fan2go stops before the pwmMap is known, "+
			"it sets the fan to full speed instead of controlMode.onExit.speed", f.fan.GetId(), err)
		return
	}
	f.savedPwmMaps = saved
}

// forgetSavedPwmMapsForRestore drops the saved maps loaded by loadSavedPwmMapsForRestore, when they are deleted
// from the database (they are measured again), so the restore doesn't use them anymore.
func (f *DefaultFanController) forgetSavedPwmMapsForRestore() {
	f.savedPwmMaps = persistence.SavedPwmMaps{}
}

// restorePwmMap returns the pwmMap to map target values with on restore, and a description of the source for the
// log (empty for the computed pwmMap). It returns nil if it isn't known.
//
// The computed pwmMap is used, unless the controller analyzes the fan again (fan2go fan init, freshAnalysis): then
// the pwmMap that is saved and used on the next start (unless the analysis succeeds) is preferred, so a stop
// during the analysis writes the same value as a stop before it.
func (f *DefaultFanController) restorePwmMap() (pwmMap *[256]int, source string) {
	if f.pwmMapComputed && !f.freshAnalysis {
		mapping := f.pwmMapping
		return &mapping, ""
	}
	pwmMap, source = ResolveRestorePwmMap(f.fan, f.savedPwmMaps, f.setPwmToGetPwmMap, f.assumePwmMapIdentity)
	if pwmMap == nil && f.pwmMapComputed {
		mapping := f.pwmMapping
		return &mapping, ""
	}
	return pwmMap, source
}

// restorePwmMapper returns a function that maps a target value (pre-pwmMap) to the raw value to write on
// restore. The pwmMap is resolved once, on the first call (see restorePwmMap). If it isn't known, the function
// returns full speed (raw 255): a target written as is and a target mapped through the pwmMap that is measured
// later can each be the lower of the two, full speed is never lower than either.
func (f *DefaultFanController) restorePwmMapper() func(target int) int {
	resolved := false
	var pwmMap *[256]int
	return func(target int) int {
		if !resolved {
			resolved = true
			var source string
			pwmMap, source = f.restorePwmMap()
			if pwmMap != nil && source != "" {
				ui.Info("Fan %s: pwmMap of this run is not known yet, using the %s", f.fan.GetId(), source)
			}
		}
		if pwmMap == nil {
			cause := "the fan hasn't been analyzed successfully yet"
			if f.savedPwmMapsErr != nil {
				cause = "the saved pwmMap couldn't be loaded: " + f.savedPwmMapsErr.Error()
			}
			ui.Warning("Fan %s: pwmMap is not known (%s), writing full speed (%d) instead of mapping %d through it, "+
				"so the fan isn't slower than configured", f.fan.GetId(), cause, fans.MaxPwmValue, target)
			return fans.MaxPwmValue
		}
		return pwmMap[util.Coerce(target, fans.MinPwmValue, fans.MaxPwmValue)]
	}
}
