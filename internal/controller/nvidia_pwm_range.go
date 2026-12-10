package controller

import (
	"fmt"

	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
)

// nvidiaLegacyPwmRange is the highest PWM value of nvidia fans before fan2go 1.0.0: they used the NVML percent
// values (0..100) directly.
const nvidiaLegacyPwmRange = 100

// migrateSavedNvidiaPercentData converts the saved analysis data of an nvidia fan from percent (0..100), which
// nvidia fans used before fan2go 1.0.0, to the PWM range 0..255 (see fans.NvidiaPercentToPwm), once: the RPM curve
// keys and the breakaway PWM value. The saved setPwmToGetPwmMap and pwmMap are deleted: nvidia fans have no PWM
// sensor, so they are computed again without writing to the fan (the identity). The analysis info records the new
// range (persistence.FanAnalysisInfo.PwmRange), so the data isn't converted twice.
//
// The data is converted instead of measured again: the analysis stops the fan, and nobody watches it when the
// daemon starts. The conversion keeps every measured point at the same fan speed (percent), so the fan behaves as
// before, except for configured PWM values that were meant as percent.
//
// Data that has no analysis info is from an older version (fan2go 0.16 and older didn't save one). A corrupt analysis
// info counts as missing: loading it deletes it, so the next start would see it missing anyway. If the data was in
// the PWM range already, the conversion moves the curve to higher PWM values, so the fan runs faster, not slower.
// The analysis saves its info before the curve (see RunInitialization), so a new curve never lacks it.
func (f *DefaultFanController) migrateSavedNvidiaPercentData() error {
	fan := f.fan
	if fan.GetConfig().Nvidia == nil {
		return nil
	}
	info, err := f.persistence.LoadFanAnalysisInfo(fan.GetId())
	switch {
	case err == nil:
		if info.PwmRange != 0 {
			return nil
		}
	case persistence.IsMissingOrCorrupt(err):
		// a corrupt record is deleted when it is loaded, so it counts as missing (on this and every later start)
		info = persistence.FanAnalysisInfo{}
	default:
		return fmt.Errorf("unable to load the analysis info of fan %s: %w", fan.GetId(), err)
	}

	curveData, err := f.persistence.LoadFanRpmData(fan)
	if err != nil {
		if persistence.IsMissingOrCorrupt(err) {
			// nothing to convert: the fan is analyzed, which saves the data in the new range
			return nil
		}
		return fmt.Errorf("unable to load the fan curve data of fan %s: %w", fan.GetId(), err)
	}

	info.PwmRange = fans.MaxPwmValue
	if info.BreakawayPwm != nil {
		breakaway := fans.NvidiaPercentToPwm(*info.BreakawayPwm)
		info.BreakawayPwm = &breakaway
	}
	data := persistence.FanAnalysisData{RpmCurve: convertNvidiaPercentCurve(curveData), Info: &info}
	if err := f.persistence.ReplaceFanAnalysisData(fan.GetId(), data); err != nil {
		return fmt.Errorf("unable to convert the saved analysis data of fan %s: %w", fan.GetId(), err)
	}
	f.forgetSavedPwmMapsForRestore()
	ui.Warning("Fan %s: converted the saved analysis data from percent (0..%d) to the PWM range 0..%d, which nvidia "+
		"fans use since fan2go 1.0.0, like every other fan type. PWM values in the fan config (minPwm, startPwm, "+
		"maxPwm, kickStart.pwm, onExit.speed, pwmMap) are 0..%d now too: multiply values that are meant as percent "+
		"by 2.55 (e.g. maxPwm: 100 is 40%% now, use 255 for full speed).",
		fan.GetId(), nvidiaLegacyPwmRange, fans.MaxPwmValue, fans.MaxPwmValue)
	return nil
}

// convertNvidiaPercentCurve converts the keys of an RPM curve of an nvidia fan from percent to the PWM range 0..255
// (see fans.NvidiaPercentToPwm). Keys above 100 were written as 100 % (the fan clamped them): they are dropped,
// except that the lowest of them becomes 255 if the curve has no key 100.
func convertNvidiaPercentCurve(curveData map[int]float64) map[int]float64 {
	if curveData == nil {
		return nil
	}
	result := make(map[int]float64, len(curveData))
	lowestAbove := -1
	for percent, rpm := range curveData {
		if percent <= nvidiaLegacyPwmRange {
			result[fans.NvidiaPercentToPwm(percent)] = rpm
		} else if lowestAbove < 0 || percent < lowestAbove {
			lowestAbove = percent
		}
	}
	if _, ok := curveData[nvidiaLegacyPwmRange]; !ok && lowestAbove >= 0 {
		result[fans.MaxPwmValue] = curveData[lowestAbove]
	}
	return result
}
