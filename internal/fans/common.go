package fans

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/quirks"
	"github.com/markusressel/fan2go/internal/ui"
)

const (
	MaxPwmValue = 255
	MinPwmValue = 0
)

type FeatureFlag int

const (
	FeaturePwmSensor        FeatureFlag = 0
	FeatureRpmSensor        FeatureFlag = 1
	FeatureControlModeWrite FeatureFlag = 2
	FeatureControlModeRead  FeatureFlag = 3
)

// SanityCheck identifies a sanity check of the fan controller, see configuration.SanityCheckConfig
type SanityCheck int

const (
	SanityCheckPwmValueChangedByThirdParty SanityCheck = iota
	SanityCheckFanModeChangedByThirdParty
)

// disableSanityCheck disables the given sanity check in the given config as a runtime override.
// The sanity check config is a value inside FanConfig (no pointers), so copies of the config
// handed out before are not affected.
func disableSanityCheck(config *configuration.FanConfig, check SanityCheck) {
	switch check {
	case SanityCheckPwmValueChangedByThirdParty:
		config.SanityCheck.PwmValueChangedByThirdParty.Enabled.SetOverride(false)
	case SanityCheckFanModeChangedByThirdParty:
		config.SanityCheck.FanModeChangedByThirdParty.Enabled.SetOverride(false)
	}
}

type ControlMode int

const (
	// ControlModeDisabled completely disables control, resulting in a 100% voltage/PWM signal output
	ControlModeDisabled ControlMode = 0
	// ControlModePWM enables manual, fixed speed control via setting the pwm value
	ControlModePWM ControlMode = 1
	// ControlModeAutomatic enables automatic control by the integrated control of the mainboard
	ControlModeAutomatic ControlMode = 2

	// ControlModeUnknown is used when the control mode cannot be determined
	ControlModeUnknown ControlMode = -1
)

// ParseControlMode parses the name or the number of a control mode, e.g. of controlMode.active in the config.
func ParseControlMode(s string) (ControlMode, error) {
	if i, err := strconv.Atoi(s); err == nil {
		return ControlMode(i), nil
	}
	switch strings.ToLower(s) {
	case "auto", "automatic":
		return ControlModeAutomatic, nil
	case "pwm", "manual":
		return ControlModePWM, nil
	case "disabled":
		return ControlModeDisabled, nil
	default:
		return ControlModeUnknown, fmt.Errorf("unknown control mode %q (valid: auto, pwm, disabled, or integer)", s)
	}
}

type Fan interface {
	GetId() string

	// GetMinPwm returns the lowest PWM value where the fans are still spinning, when spinning previously
	// (unless configured otherwise for this fan in fan2go.yaml)
	GetMinPwm() int
	SetMinPwm(pwm int, force bool)

	// GetStartPwm returns the min PWM at which the fan starts to rotate from a stand still
	GetStartPwm() int
	SetStartPwm(pwm int, force bool)

	// GetMaxPwm returns the highest PWM value that yields an RPM increase
	GetMaxPwm() int
	SetMaxPwm(pwm int, force bool)

	// GetRpm returns the current RPM value of this fan
	GetRpm() (int, error)
	GetRpmAvg() float64
	SetRpmAvg(rpm float64)

	// GetPwm returns the current PWM value of this fan
	GetPwm() (int, error)
	SetPwm(pwm int) (err error)

	// GetFanRpmCurveData returns the fan curve data for this fan
	GetFanRpmCurveData() *map[int]float64
	// AttachFanRpmCurveData attaches a complete set of PWM -> RPM mapping values to this fan
	// returns os.ErrInvalid if curveData is void of any data
	AttachFanRpmCurveData(curveData *map[int]float64) (err error)
	// UpdateFanRpmCurveValue updates a single PWM -> RPM mapping value
	UpdateFanRpmCurveValue(pwm int, rpm float64)

	// GetCurveId returns the id of the speed curve associated with this fan
	GetCurveId() string

	// ShouldNeverStop indicated whether this fan should never stop rotating
	ShouldNeverStop() bool

	// GetControlMode returns the current ControlMode of this fan
	GetControlMode() (ControlMode, error)
	// SetControlMode sets the ControlMode of this fan
	SetControlMode(value ControlMode) (err error)

	GetConfig() configuration.FanConfig
	SetConfig(config configuration.FanConfig)
	// DisableSanityCheck disables the given sanity check in the config of this fan at runtime
	// (shown as a runtime override in the config). Safe to call while the fan is in use.
	DisableSanityCheck(check SanityCheck)

	GetLabel() string
	GetIndex() int

	Supports(feature FeatureFlag) bool
}

// LastReadings are the values of a fan as of its last readings: the PWM and RPM values the fan read last (GetPwm,
// GetRpm), and the moving average of the RPM. These are the "pwm", "rpm" and "rpmMovingAvg" fields of the REST and
// the push API. A value is nil if the fan can't report it (no PWM readback, no RPM sensor) or it hasn't been read
// yet; 0 is a reading (e.g. a stopped fan).
type LastReadings struct {
	Pwm          *int
	Rpm          *int
	RpmMovingAvg *float64
}

// LastReadingsProvider is implemented by the fans of this package. LastReadings takes the lock of the fan, but
// doesn't read the fan (no I/O), so it can be called every control cycle.
type LastReadingsProvider interface {
	LastReadings() LastReadings
}

// LastReadingsOf returns the last readings of the given fan, without reading it. Fans that don't implement
// LastReadingsProvider have no readings.
func LastReadingsOf(fan Fan) LastReadings {
	if provider, ok := fan.(LastReadingsProvider); ok {
		return provider.LastReadings()
	}
	return LastReadings{}
}

// PwmLimits are the PWM limits of a fan: target values, before the pwmMap. A limit is nil while the fan has none of
// its own: neither configured nor derived from its RPM curve (hwmon and nvidia fans before the analysis, or without
// RPM curve data). The fan's getters (GetMinPwm, ...) return a fallback then.
type PwmLimits struct {
	Min   *int
	Start *int
	Max   *int
}

// PwmLimitsProvider is implemented by fans whose limits can be unknown (see PwmLimits). It takes the lock of the fan,
// no I/O.
type PwmLimitsProvider interface {
	PwmLimits() PwmLimits
}

// PwmLimitsOf returns the PWM limits of the given fan. Fans that don't implement PwmLimitsProvider always know their
// limits (file and cmd fans: from the config).
func PwmLimitsOf(fan Fan) PwmLimits {
	if provider, ok := fan.(PwmLimitsProvider); ok {
		return provider.PwmLimits()
	}
	minPwm, startPwm, maxPwm := fan.GetMinPwm(), fan.GetStartPwm(), fan.GetMaxPwm()
	return PwmLimits{Min: &minPwm, Start: &startPwm, Max: &maxPwm}
}

// MeasuredRpmCurveOf returns the RPM curve data of the fan (see GetFanRpmCurveData) if it was measured, nil
// otherwise. File and cmd fans aren't analyzed: their curve data is a placeholder (RPM = PWM) for the controller,
// which the APIs don't show as an RPM curve.
func MeasuredRpmCurveOf(fan Fan) *map[int]float64 {
	switch fan.(type) {
	case *FileFan, *CmdFan:
		return nil
	}
	return fan.GetFanRpmCurveData()
}

// KnownQuirksProvider is implemented by fans that can have an entry in the known hardware quirks registry
// (hwmon fans).
type KnownQuirksProvider interface {
	// KnownQuirks returns the registry entry that applies to the fan, nil if none.
	KnownQuirks() *quirks.Entry
}

// KnownQuirksOf returns the known hardware quirks entry that applies to the given fan, nil if none.
func KnownQuirksOf(fan Fan) *quirks.Entry {
	if provider, ok := fan.(KnownQuirksProvider); ok {
		return provider.KnownQuirks()
	}
	return nil
}

// ReadOnlyReporter is implemented by fans whose driver can make them read-only (hwmon, e.g. corsair-psu).
type ReadOnlyReporter interface {
	// ReadOnly returns true if fan2go can write neither the PWM nor the control mode of the fan.
	ReadOnly() bool
}

// IsReadOnly returns true if fan2go can't write the given fan (see ReadOnlyReporter), so it can't have changed it.
func IsReadOnly(fan Fan) bool {
	if reporter, ok := fan.(ReadOnlyReporter); ok {
		return reporter.ReadOnly()
	}
	return false
}

// AutomaticControlModeKeeper is implemented by fans whose driver has several automatic control modes
// (hwmon: every pwmX_enable value >= 2). SetControlMode(ControlModeAutomatic) writes the last known one.
type AutomaticControlModeKeeper interface {
	// GetLastKnownAutomaticControlMode returns the driver value of the last automatic control mode that was
	// read from (or written to) the fan, nil if none is known.
	GetLastKnownAutomaticControlMode() *int
	// SetLastKnownAutomaticControlMode sets the driver value to write for ControlModeAutomatic,
	// e.g. the one saved before fan2go took control of the fan in an earlier run, or the one known before a read
	// that turned out to be a glitch. nil forgets it.
	SetLastKnownAutomaticControlMode(value *int)
}

func NewFan(config configuration.FanConfig) (Fan, error) {
	if config.HwMon != nil {
		return &HwMonFan{
			Label:       config.ID,
			Index:       config.HwMon.Index,
			MinPwm:      config.MinPwm,
			StartPwm:    config.StartPwm,
			MaxPwm:      config.MaxPwm,
			Config:      config,
			knownQuirks: quirks.ForFan(config),
		}, nil
	}

	if config.Nvidia != nil {
		return CreateNvidiaFan(config)
	}

	if config.File != nil {
		return &FileFan{
			Config: config,
		}, nil
	}

	if config.Cmd != nil {
		return &CmdFan{
			Config: config,
		}, nil
	}

	return nil, fmt.Errorf("no matching fan type for fan: %s", config.ID)
}

const (
	// rpmNoiseThreshold is the minimum RPM a data point must report to be considered
	// evidence that the fan is actually spinning. Readings at or below this value
	// are treated as sensor noise / fan-stopped.
	rpmNoiseThreshold = 50.0
	// MaxPwmRpmRatio is the fraction of the peak RPM that the saturation point (maxPwmRule: saturation) must
	// reach: it is the lowest PWM value whose RPM is at least this fraction of the peak. 98% keeps the loss of top speed of a
	// fan that doesn't saturate within the usual tach noise (1-3%), and still cuts off the flat top of a
	// fan that saturates early (see docs/development/max-pwm.md).
	MaxPwmRpmRatio = 0.98
)

func IsRpmLikelySpinning(rpm float64) bool {
	return rpm >= rpmNoiseThreshold
}

// ComputePwmBoundaries calculates the startPwm and maxPwm values for a fan based on its fan curve data.
//
// startPwm: the lowest PWM value where the measured RPM is at least rpmNoiseThreshold.
// maxPwm:   the lowest PWM value where the RPM is at least MaxPwmRpmRatio (98%) of the peak RPM.
func ComputePwmBoundaries(fan Fan) (startPwm int, maxPwm int) {
	pwmRpmMap := fan.GetFanRpmCurveData()
	if pwmRpmMap == nil {
		// no curve data, e.g. because the fan has no RPM sensor
		pwmRpmMap = &map[int]float64{}
	}
	return ComputeFanPwmBoundariesFromCurveData(fan, *pwmRpmMap, configuredStartPwm(fan))
}

// applyPwmBoundariesFromCurveData sets the startPwm, maxPwm and minPwm of the fan that aren't configured
// from the given PWM -> RPM curve data, then resolves conflicts between derived and configured values
// (see clampDerivedPwmBoundaries). maxPwm is the full range (see FullRangeMaxPwm), unless the fan uses its
// saturation point (maxPwmRule: saturation): then it is derived with SaturationRulePeakRatio, and the controller
// applies the rule saved by the analysis afterwards (see ApplySaturationRule).
func applyPwmBoundariesFromCurveData(fan Fan, curveData map[int]float64) {
	startPwm, maxPwm := ComputeFanPwmBoundariesFromCurveData(fan, curveData, configuredStartPwm(fan))
	if !fan.GetConfig().UsesSaturationMaxPwm() {
		maxPwm = FullRangeMaxPwm(fan)
	}
	fan.SetStartPwm(startPwm, false)
	fan.SetMaxPwm(maxPwm, false)

	// TODO: we don't have a way to determine this yet
	fan.SetMinPwm(startPwm, false)

	clampDerivedPwmBoundaries(fan)
}

// clampDerivedPwmBoundaries makes sure minPwm and startPwm aren't above maxPwm, which would invert the
// scaling of the curve value to [minPwm..maxPwm]. Validation rejects such configured values, so a conflict
// always involves a value derived from the curve data, e.g. a measured startPwm of 120 with maxPwm: 100.
// A configured value always wins: with a configured maxPwm, the derived minPwm/startPwm are lowered to it.
// Otherwise the derived maxPwm is raised to the (configured or derived) minPwm/startPwm, as far as the fan allows
// (a higher PWM is the safe direction), and only what is still above it is lowered. Configured values are never
// changed.
func clampDerivedPwmBoundaries(fan Fan) {
	config := fan.GetConfig()
	minPwm, startPwm, maxPwm := fan.GetMinPwm(), fan.GetStartPwm(), fan.GetMaxPwm()
	if minPwm <= maxPwm && startPwm <= maxPwm {
		return
	}

	if config.MaxPwm == nil {
		newMaxPwm := max(minPwm, startPwm)
		fan.SetMaxPwm(newMaxPwm, false)
		// the fan may limit the value
		maxPwm = fan.GetMaxPwm()
		ui.Warning("Fan %s: the derived maxPwm is below minPwm (%d) or startPwm (%d), using maxPwm %d",
			fan.GetId(), minPwm, startPwm, maxPwm)
		if minPwm <= maxPwm && startPwm <= maxPwm {
			return
		}
	}

	if minPwm > maxPwm {
		if config.MinPwm == nil {
			ui.Warning("Fan %s: the derived minPwm (%d) is above maxPwm (%d), using minPwm %d",
				fan.GetId(), minPwm, maxPwm, maxPwm)
			fan.SetMinPwm(maxPwm, false)
		} else {
			ui.Warning("Fan %s: the configured minPwm (%d) is above the highest possible maxPwm (%d)",
				fan.GetId(), minPwm, maxPwm)
		}
	}
	if startPwm > maxPwm {
		if config.StartPwm == nil {
			ui.Warning("Fan %s: the derived startPwm (%d) is above maxPwm (%d), using startPwm %d",
				fan.GetId(), startPwm, maxPwm, maxPwm)
			fan.SetStartPwm(maxPwm, false)
		} else {
			ui.Warning("Fan %s: the configured startPwm (%d) is above the highest possible maxPwm (%d)",
				fan.GetId(), startPwm, maxPwm)
		}
	}
}

// unanalyzedMinPwm returns the minPwm of a fan that has no minPwm derived from RPM curve data: file and cmd fans,
// which aren't analyzed, and hwmon/nvidia fans without RPM curve data (e.g. without an RPM sensor). It is the
// configured minPwm, else the configured startPwm, else MinPwmValue. A configured minPwm always wins.
// This is the same rule as for a fan with RPM curve data, whose unconfigured minPwm is its (configured, else
// measured) startPwm (see applyPwmBoundariesFromCurveData), so it doesn't depend on the fan type.
// Using startPwm as the floor only raises targets: without an RPM sensor nothing would notice a fan that stalls
// below the value it needs to start.
func unanalyzedMinPwm(config configuration.FanConfig) int {
	if config.MinPwm != nil {
		return *config.MinPwm
	}
	if config.StartPwm != nil {
		return *config.StartPwm
	}
	return MinPwmValue
}

// unanalyzedMaxPwm returns the maxPwm of a file or cmd fan, which isn't analyzed: the configured maxPwm, else
// MaxPwmValue. Like for every fan type, curve values are scaled to minPwm..maxPwm.
func unanalyzedMaxPwm(config configuration.FanConfig) int {
	if config.MaxPwm != nil {
		return *config.MaxPwm
	}
	return MaxPwmValue
}

// unanalyzedStartPwm returns the startPwm of a fan whose PWM boundaries aren't derived from an analysis (file and
// cmd fans): the configured startPwm, else the minPwm, at least 1.
func unanalyzedStartPwm(config configuration.FanConfig) int {
	if config.StartPwm != nil {
		return *config.StartPwm
	}
	return max(1, unanalyzedMinPwm(config))
}

// configuredStartPwm returns the startPwm the user configured for the fan, or MaxPwmValue if there is none
// (which makes ComputePwmBoundariesFromCurveData use the measured value).
// Note: fan.GetStartPwm() can't be used for this, it returns the start PWM computed from the
// previously attached curve data.
func configuredStartPwm(fan Fan) int {
	if startPwm := fan.GetConfig().StartPwm; startPwm != nil {
		return *startPwm
	}
	return MaxPwmValue
}

// ComputeFanPwmBoundariesFromCurveData calculates startPwm and maxPwm of the fan from the given curve data, like
// ComputePwmBoundariesFromCurveData. A flat curve (see IsFlatRpmCurve) says nothing about the speed range, so
// maxPwm is the highest value of the fan then (see FullRangeMaxPwm). Configured values are not applied, except
// userStartPwm (pass MaxPwmValue to disable it).
func ComputeFanPwmBoundariesFromCurveData(fan Fan, curveData map[int]float64, userStartPwm int) (startPwm int, maxPwm int) {
	startPwm, maxPwm = ComputePwmBoundariesFromCurveData(curveData, userStartPwm)
	if flat, _ := IsFlatRpmCurve(fan, curveData); flat {
		maxPwm = FullRangeMaxPwm(fan)
	}
	return startPwm, maxPwm
}

// ComputePwmBoundariesFromCurveData calculates startPwm and maxPwm directly from curve data.
// userStartPwm allows enforcing an explicit start PWM (pass MaxPwmValue to disable override).
func ComputePwmBoundariesFromCurveData(pwmRpmMap map[int]float64, userStartPwm int) (startPwm int, maxPwm int) {
	startPwm = 255

	var keys []int
	for pwm := range pwmRpmMap {
		keys = append(keys, pwm)
	}
	sort.Ints(keys)

	// Pass 1: find startPwm and peak RPM.
	peakRpm := 0.0
	for _, pwm := range keys {
		avgRpm := pwmRpmMap[pwm]
		if avgRpm > peakRpm {
			peakRpm = avgRpm
		}
		if avgRpm >= rpmNoiseThreshold && pwm < startPwm {
			startPwm = pwm
		}
	}

	// Pass 2: find the lowest PWM (at or above startPwm) where RPM >= MaxPwmRpmRatio * peakRpm.
	// The analysis makes the curve monotonic, so all higher PWM values reach it too: the range above
	// changes the speed by less than (1 - MaxPwmRpmRatio).
	minQualifyingRpm := peakRpm * MaxPwmRpmRatio
	maxPwm = -1
	for _, pwm := range keys {
		if pwm >= startPwm && pwmRpmMap[pwm] >= minQualifyingRpm && pwmRpmMap[pwm] >= rpmNoiseThreshold {
			maxPwm = pwm
			break
		}
	}
	if maxPwm < 0 {
		maxPwm = 255 // fallback: no qualifying data point found
	}

	if userStartPwm < 255 {
		startPwm = userStartPwm
	}

	return startPwm, maxPwm
}

// LegacyMaxPwmRpmRatio is the ratio of SaturationRuleLegacy: maxPwm is the highest PWM value whose RPM is at least
// this fraction of the peak RPM.
const LegacyMaxPwmRpmRatio = 0.95

// SaturationRule says how the saturation point of a fan (its maxPwm with maxPwmRule: saturation, see
// configuration.MaxPwmSaturation) is derived from its RPM curve. The analysis saves it in the analysis info of the
// fan (see persistence.FanAnalysisInfo). Fans with the default maxPwmRule use the full range, whatever is saved
// (see EffectiveSaturationRule).
type SaturationRule string

const (
	// SaturationRuleLegacy is the rule of analysis data saved before the rule was saved (fan2go 0.16 and older):
	// maxPwm is the highest PWM value with at least LegacyMaxPwmRpmRatio of the peak RPM, like these versions
	// derived it (see LegacyMaxPwmFromCurveData). Their saved curves are monotonic and have the peak at PWM 255,
	// so it is the full range.
	SaturationRuleLegacy SaturationRule = ""
	// SaturationRulePeakRatio derives maxPwm with ComputePwmBoundariesFromCurveData: the lowest PWM value with at
	// least MaxPwmRpmRatio of the peak RPM.
	SaturationRulePeakRatio SaturationRule = "peakRatio"
	// SaturationRuleFullRange uses the full range (see FullRangeMaxPwm): the analysis found the top of the RPM curve
	// implausible (e.g. a plateau backed by a single sample).
	SaturationRuleFullRange SaturationRule = "fullRange"
	// SaturationRuleUnverified uses the full range: the analysis didn't measure the top of the RPM curve again, which
	// SaturationRulePeakRatio needs here, because the fan didn't use its saturation point then. A new analysis with
	// maxPwmRule: saturation verifies it.
	SaturationRuleUnverified SaturationRule = "unverified"
)

// LegacySaturationHintMinDifference is the difference between the maxPwm of SaturationRuleLegacy and the saturation
// point (SaturationRulePeakRatio) above which fan2go suggests a new analysis to a fan with maxPwmRule: saturation.
// Fans that don't saturate differ by a few values only and don't get the hint.
const LegacySaturationHintMinDifference = 8

// LegacyDataNeedsNewAnalysis returns whether a new analysis would lower the maxPwm of a fan with maxPwmRule:
// saturation and the given curve data of an older version (SaturationRuleLegacy) by more than
// LegacySaturationHintMinDifference, and the saturation point of the data.
func LegacyDataNeedsNewAnalysis(fan Fan, curveData map[int]float64) (bool, int) {
	saturationPoint := DeriveMaxPwm(fan, curveData, SaturationRulePeakRatio)
	return DeriveMaxPwm(fan, curveData, SaturationRuleLegacy)-saturationPoint > LegacySaturationHintMinDifference, saturationPoint
}

// UnverifiedSaturationPoint returns the saturation point of curve data saved with the given rule, and whether it is
// unverified (SaturationRuleUnverified: the analysis didn't measure the curve top again, so the fan doesn't use it).
// Other rules give their maxPwm (see DeriveMaxPwm).
func UnverifiedSaturationPoint(fan Fan, curveData map[int]float64, rule SaturationRule) (int, bool) {
	if rule == SaturationRuleUnverified {
		return DeriveMaxPwm(fan, curveData, SaturationRulePeakRatio), true
	}
	return DeriveMaxPwm(fan, curveData, rule), false
}

// EffectiveSaturationRule returns the rule that derives the maxPwm of a fan with the given config from its RPM curve,
// for the given rule saved by its analysis: the saved rule if the fan uses its saturation point (see
// configuration.FanConfig.UsesSaturationMaxPwm), else SaturationRuleFullRange. A configured maxPwm wins over both.
func EffectiveSaturationRule(config configuration.FanConfig, saved SaturationRule) SaturationRule {
	if config.UsesSaturationMaxPwm() {
		return saved
	}
	return SaturationRuleFullRange
}

// LegacyMaxPwmFromCurveData returns the maxPwm fan2go 0.16 and older derived from the given curve data: the
// highest PWM value whose RPM is at least LegacyMaxPwmRpmRatio of the peak RPM, 255 if there is none.
func LegacyMaxPwmFromCurveData(pwmRpmMap map[int]float64) int {
	peakRpm := 0.0
	for _, rpm := range pwmRpmMap {
		peakRpm = math.Max(peakRpm, rpm)
	}
	maxPwm := -1
	for pwm, rpm := range pwmRpmMap {
		if rpm >= peakRpm*LegacyMaxPwmRpmRatio && pwm > maxPwm {
			maxPwm = pwm
		}
	}
	if maxPwm < 0 {
		return MaxPwmValue
	}
	return maxPwm
}

// DeriveMaxPwm returns the maxPwm of the fan for the given curve data and rule (see SaturationRule), ignoring a
// configured maxPwm. The legacy rule never gives less than the peak ratio rule; SaturationRuleUnverified and an unknown
// rule (e.g. data saved by a newer version) give the full range.
func DeriveMaxPwm(fan Fan, curveData map[int]float64, rule SaturationRule) int {
	_, peakRatioMaxPwm := ComputeFanPwmBoundariesFromCurveData(fan, curveData, MaxPwmValue)
	switch rule {
	case SaturationRulePeakRatio:
		return peakRatioMaxPwm
	case SaturationRuleLegacy:
		// the curve keys can be above the highest value of the fan
		return min(max(peakRatioMaxPwm, LegacyMaxPwmFromCurveData(curveData)), FullRangeMaxPwm(fan))
	default:
		return FullRangeMaxPwm(fan)
	}
}

// ApplySaturationRule raises the derived maxPwm of the fan to the one of the given rule (see DeriveMaxPwm and
// EffectiveSaturationRule), and returns whether it changed it. The curve data attached to the fan derives maxPwm with
// SaturationRulePeakRatio or the full range (see applyPwmBoundariesFromCurveData), so the other rules can only raise
// it. A configured maxPwm and fans without curve data are not changed.
func ApplySaturationRule(fan Fan, rule SaturationRule) bool {
	curveData := fan.GetFanRpmCurveData()
	if fan.GetConfig().MaxPwm != nil || curveData == nil || len(*curveData) == 0 {
		return false
	}
	maxPwm := DeriveMaxPwm(fan, *curveData, rule)
	if maxPwm <= fan.GetMaxPwm() {
		return false
	}
	fan.SetMaxPwm(maxPwm, false)
	return true
}

// FailSafeMaxPwm returns the PWM value (pre-pwmMap) fan2go uses when it sets a fan to full speed for safety
// (onSensorFailure: max, and a fan that stalls at its maximum): the configured maxPwm, or else the highest value
// of the fan (255). It never uses the maxPwm derived from the
// curve data, which can be lower than full speed.
func FailSafeMaxPwm(fan Fan) int {
	config := fan.GetConfig()
	if config.MaxPwm != nil {
		return *config.MaxPwm
	}
	return FullRangeMaxPwm(fan)
}

// FullRangeMaxPwm returns the highest PWM value (pre-pwmMap) of the fan: 255 for every fan type (nvidia fans
// convert it to 100 %, see NvidiaPwmToPercent). Unlike FailSafeMaxPwm, it ignores a configured maxPwm.
func FullRangeMaxPwm(fan Fan) int {
	return MaxPwmValue
}

// FlatRpmCurveMinRpmRangeRatio is the fraction of the peak RPM that the RPM values of PWM 1..255 must span
// (at least) for the RPM curve to count as not flat, see IsFlatRpmCurveData.
const FlatRpmCurveMinRpmRangeRatio = 0.05

// IsFlatRpmCurveData returns whether the RPM of the given PWM -> RPM curve data stays the same across the whole
// PWM range, i.e. the fan doesn't react to PWM (e.g. a header without working PWM/DC control, but a working
// tach), and the average RPM of that range. PWM 0 is ignored, many fans switch off there.
// The curve is flat if the difference between the highest and the lowest RPM of PWM 1..255 is at most
// max(FlatRpmCurveMinRpmRangeRatio * peak RPM, 2 * maxRpmDiffForSettledFan). Curve data without a spinning
// value is never flat.
func IsFlatRpmCurveData(curveData map[int]float64, maxRpmDiffForSettledFan float64) (flat bool, avgRpm float64) {
	minRpm, maxRpm, sum, count := math.Inf(1), math.Inf(-1), 0.0, 0
	for pwm, rpm := range curveData {
		if pwm < 1 || pwm > MaxPwmValue {
			continue
		}
		minRpm = math.Min(minRpm, rpm)
		maxRpm = math.Max(maxRpm, rpm)
		sum += rpm
		count++
	}
	if count == 0 || !IsRpmLikelySpinning(maxRpm) {
		return false, 0
	}
	threshold := math.Max(maxRpm*FlatRpmCurveMinRpmRangeRatio, 2*maxRpmDiffForSettledFan)
	return maxRpm-minRpm <= threshold, sum / float64(count)
}

// IsFlatRpmCurve returns whether the given RPM curve data of the fan is flat (see IsFlatRpmCurveData, with the
// configured maxRpmDiffForSettledFan), and its average RPM. Always false for fans without an RPM sensor.
func IsFlatRpmCurve(fan Fan, curveData map[int]float64) (flat bool, avgRpm float64) {
	if len(curveData) == 0 || !fan.Supports(FeatureRpmSensor) {
		return false, 0
	}
	return IsFlatRpmCurveData(curveData, configuration.CurrentConfig.MaxRpmDiffForSettledFan)
}

// WarnIfFlatRpmCurve logs a warning if the RPM curve data attached to the fan is flat (see IsFlatRpmCurve), and
// returns whether it is and the warning message (without the fan id, empty if the curve isn't flat).
func WarnIfFlatRpmCurve(fan Fan) (flat bool, message string) {
	curveData := fan.GetFanRpmCurveData()
	if curveData == nil {
		return false, ""
	}
	flat, avgRpm := IsFlatRpmCurve(fan, *curveData)
	if !flat {
		return false, ""
	}
	pwmRange := "the full PWM range"
	if configuredMaxPwm := fan.GetConfig().MaxPwm; configuredMaxPwm != nil {
		pwmRange = fmt.Sprintf("the configured range (maxPwm %d)", *configuredMaxPwm)
	}
	message = fmt.Sprintf("RPM stays at ~%.0f across the whole PWM range, so the fan doesn't react to PWM. "+
		"Check the header (DC/PWM mode, BIOS fan setting, 3-pin fan on a PWM-only header). "+
		"fan2go keeps controlling it with %s.", avgRpm, pwmRange)
	ui.Warning("Fan %s: %s", fan.GetId(), message)
	return true, message
}

func copyIntPtr(value *int) *int {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}

func copyFloatPtr(value *float64) *float64 {
	if value == nil {
		return nil
	}
	result := *value
	return &result
}

// valueOrZero returns *value, or 0 if value is nil.
func valueOrZero[T int | float64](value *T) T {
	if value == nil {
		return 0
	}
	return *value
}

// copyCurveData returns a copy of the given fan curve data, or nil.
func copyCurveData(curveData *map[int]float64) *map[int]float64 {
	if curveData == nil {
		return nil
	}
	result := make(map[int]float64, len(*curveData))
	for pwm, rpm := range *curveData {
		result[pwm] = rpm
	}
	return &result
}
