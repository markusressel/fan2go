package controller

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

const pwmMismatchRetries = 2

// defaultSettleSampleInterval is the time between two RPM readings while waiting for a fan to settle.
const defaultSettleSampleInterval = 500 * time.Millisecond

// sleepWithContext waits for d on the given clock. It returns ctx.Err() if ctx is done first,
// and also if ctx is already done when it is called (even for d <= 0).
func sleepWithContext(ctx context.Context, clock util.Clock, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-clock.After(d):
		return nil
	}
}

type FanCurveAnalyzer struct {
	fanController *DefaultFanController
	// settleSampleInterval is the time between two RPM readings in waitForFanToSettle
	settleSampleInterval time.Duration
	// maxPwmRule is how the saturation point is derived from the measured RPM curve (set by
	// rpmCurveMeasurementCleanup and cleanUpAndVerifyCurveTop)
	saturationRule fans.SaturationRule
	// verifyCurveTop is whether cleanUpAndVerifyCurveTop measures the top of the RPM curve again: only the
	// saturation point (maxPwmRule: saturation) needs it
	verifyCurveTop bool
	// rpmOutliers are the PWM values of the samples rpmCurveMeasurementCleanup ignored (see removeRpmOutliers)
	rpmOutliers []int
	// slowsDownAtTop is whether the verified samples at the top of the curve show a fan that gets slower at high
	// PWM values (set by cleanUpAndVerifyCurveTop, see isSlowingDownAtTop)
	slowsDownAtTop bool
}

func NewFanCurveAnalyzer(
	fanController *DefaultFanController,
) *FanCurveAnalyzer {
	return &FanCurveAnalyzer{
		fanController:        fanController,
		settleSampleInterval: defaultSettleSampleInterval,
		saturationRule:       fans.SaturationRulePeakRatio,
		verifyCurveTop:       fanController.fan.GetConfig().UsesSaturationMaxPwm(),
	}
}

// clock returns the time source of the analyzed fan controller.
func (f *FanCurveAnalyzer) clock() util.Clock {
	return f.fanController.getClock()
}

func (f *FanCurveAnalyzer) RunInitializationSequence(ctx context.Context) (rpmCurve map[int]float64, err error) {
	fan := f.fanController.fan

	if !fan.Supports(fans.FeatureRpmSensor) {
		ui.Info("Fan '%s' doesn't support RPM sensor, skipping fan curve measurement", fan.GetId())
		return nil, nil
	}
	ui.Info("Fan %s: Measuring RPM curve (two-phase adaptive sweep)...", fan.GetId())

	// the measurement is meaningless (and would be persisted) if fan2go can't control the fan
	err = takeManualControl(fan)
	if err != nil {
		return nil, err
	}

	distinct := f.fanController.targetValuesWithDistinctPWMValue
	if len(distinct) == 0 {
		// saving no curve would make every start analyze the fan again
		return nil, fmt.Errorf("fan %s: no distinct PWM values found, unable to measure the RPM curve", fan.GetId())
	}

	curveData := map[int]float64{}

	clock := f.clock()
	initStarted := clock.Now()

	startBoundaryStarted := clock.Now()
	startIdx, _, err := f.detectStartBoundary(ctx, fan, distinct, curveData)
	if err != nil {
		return nil, err
	}
	ui.Info("Fan %s: Boundary discovery (start) finished in %s", fan.GetId(), clock.Now().Sub(startBoundaryStarted).Round(time.Millisecond))

	// right after the start boundary: the fan runs slowly, so it stops quickly
	if fan.GetConfig().GetKickStart().Mode == configuration.KickStartAuto {
		breakawayStarted := clock.Now()
		breakaway, err := f.measureBreakawayPwm(ctx, fan, distinct, startIdx)
		if err != nil {
			return nil, err
		}
		f.fanController.measuredBreakawayPwm = breakaway.Pwm
		f.fanController.measuredTachInterval = breakaway.TachInterval
		f.fanController.measuredSpinUpDelay = breakaway.SpinUp
		f.fanController.measuredCoastDown = breakaway.CoastDown
		ui.Info("Fan %s: Breakaway measurement finished in %s", fan.GetId(), clock.Now().Sub(breakawayStarted).Round(time.Millisecond))
	}

	maxBoundaryStarted := clock.Now()
	maxIdx, _, err := f.detectMaxBoundary(ctx, fan, distinct, startIdx, curveData)
	if err != nil {
		return nil, err
	}
	ui.Info("Fan %s: Boundary discovery (max) finished in %s", fan.GetId(), clock.Now().Sub(maxBoundaryStarted).Round(time.Millisecond))

	interiorStarted := clock.Now()
	curveData, err = f.sampleInteriorCoarse(ctx, fan, distinct, startIdx, maxIdx, curveData)
	if err != nil {
		return nil, err
	}
	ui.Info("Fan %s: Interior coarse sampling finished in %s", fan.GetId(), clock.Now().Sub(interiorStarted).Round(time.Millisecond))

	curveData, err = f.cleanUpAndVerifyCurveTop(ctx, fan, curveData)
	if err != nil {
		return nil, err
	}
	if len(f.rpmOutliers) > 0 {
		ui.Warning("Fan %s: Ignoring the RPM samples at PWM %v: they are faster than the fan at higher PWM values",
			fan.GetId(), f.rpmOutliers)
	}
	if f.saturationRule == fans.SaturationRuleFullRange && !f.verifyCurveTop {
		// the fan uses the full range anyway
		ui.Debug("Fan %s: The top of the RPM curve is implausible, the saturation point is the full range", fan.GetId())
	} else if f.saturationRule == fans.SaturationRuleFullRange {
		if f.slowsDownAtTop {
			// a new analysis gives the same result
			ui.Warning("Fan %s: The fan slows down at high PWM values, using the full range as maxPwm. "+
				"Set maxPwm in the fan config to limit it", fan.GetId())
		} else {
			ui.Warning("Fan %s: The top of the RPM curve is implausible, using the full range as maxPwm. "+
				"Run 'fan2go fan --id %s init' again, or set maxPwm in the fan config", fan.GetId(), fan.GetId())
		}
	}

	ui.Info("Fan %s: RPM curve analysis finished in %s", fan.GetId(), clock.Now().Sub(initStarted).Round(time.Millisecond))

	return curveData, nil
}

func (f *FanCurveAnalyzer) detectStartBoundary(
	ctx context.Context,
	fan fans.Fan,
	distinct []int,
	curveData map[int]float64,
) (startIdx int, startPwm int, err error) {
	low := 0
	high := len(distinct) - 1
	firstSpinning := -1
	lastNotSpinning := -1

	ui.Info("Fan %s: Discovering start/min boundary...", fan.GetId())
	for low <= high {
		mid := (low + high) / 2
		// If the fan doesn't report the expected PWM at mid (the point is skipped), try its neighbours inside the
		// search window first: giving up on mid and searching only above it would make startPwm too high.
		probeIdx := -1
		rpm := -1.0
		for _, idx := range []int{mid, mid + 1, mid - 1} {
			if idx < low || idx > high {
				continue
			}
			measured, measureErr := f.measureAtPwm(ctx, fan, distinct[idx], configuration.CurrentConfig.Analysis.SettleTimeout)
			if measureErr != nil {
				return 0, 0, measureErr
			}
			if measured >= 0 {
				probeIdx = idx
				rpm = measured
				break
			}
			ui.Debug("Fan %s: skipped PWM %d in the start boundary search", fan.GetId(), distinct[idx])
		}
		if probeIdx < 0 {
			// Progress search window even if these samples were skipped due to transient mismatches.
			ui.Warning("Fan %s: the reported PWM doesn't match at and around PWM %d, skipping it in the start boundary search",
				fan.GetId(), distinct[mid])
			low = mid + 1
			continue
		}

		pwm := distinct[probeIdx]
		if fans.IsRpmLikelySpinning(rpm) {
			curveData[pwm] = rpm
			firstSpinning = probeIdx
			high = probeIdx - 1
		} else {
			curveData[pwm] = 0
			lastNotSpinning = probeIdx
			low = probeIdx + 1
		}
	}

	if firstSpinning < 0 {
		return 0, 0, fmt.Errorf("fan %s: unable to detect start boundary, no spinning PWM found", fan.GetId())
	}

	if lastNotSpinning >= 0 {
		curveData[distinct[lastNotSpinning]] = 0
	} else {
		// Ensure we have a zero anchor for interpolation and boundary stability.
		curveData[distinct[0]] = 0
	}

	startIdx = firstSpinning
	startPwm = distinct[firstSpinning]
	ui.Info("Fan %s: start/min boundary detected at PWM %d", fan.GetId(), startPwm)
	return startIdx, startPwm, nil
}

func (f *FanCurveAnalyzer) detectMaxBoundary(
	ctx context.Context,
	fan fans.Fan,
	distinct []int,
	startIdx int,
	curveData map[int]float64,
) (maxIdx int, maxPwm int, err error) {
	lastIdx := len(distinct) - 1
	step := configuration.CurrentConfig.Analysis.CoarseStep
	if step < 1 {
		step = 1
	}

	// Scan only the upper band to find peak-adjacent behavior quickly.
	topStartIdx := startIdx
	if lastIdx-topStartIdx > 64 {
		topStartIdx = lastIdx - 64
	}

	type point struct {
		idx int
		rpm float64
	}
	points := make([]point, 0, 1+((lastIdx-topStartIdx)/step)+1)
	fastScan := make(map[int]float64, 1+((lastIdx-topStartIdx)/step)+1)
	peakRpm := 0.0

	ui.Info("Fan %s: Discovering max boundary...", fan.GetId())
	for idx := lastIdx; idx >= topStartIdx; idx -= step {
		pwm := distinct[idx]
		rpm, measureErr := f.measureAtPwm(ctx, fan, pwm, 0)
		if measureErr != nil {
			return 0, 0, measureErr
		}
		if rpm < 0 {
			continue
		}
		fastScan[pwm] = rpm
		points = append(points, point{idx: idx, rpm: rpm})
		if rpm > peakRpm {
			peakRpm = rpm
		}
	}

	if len(points) == 0 {
		return 0, 0, fmt.Errorf("fan %s: unable to detect max boundary, no usable samples in top range", fan.GetId())
	}

	threshold := peakRpm * 0.95
	roughIdx := -1
	for idx := lastIdx; idx >= topStartIdx; idx-- {
		pwm := distinct[idx]
		rpm, exists := fastScan[pwm]
		if !exists {
			measureRpm, measureErr := f.measureAtPwm(ctx, fan, pwm, 0)
			if measureErr != nil {
				return 0, 0, measureErr
			}
			if measureRpm < 0 {
				continue
			}
			rpm = measureRpm
			fastScan[pwm] = rpm
		}

		if rpm >= threshold {
			roughIdx = idx
			break
		}
	}

	if roughIdx >= 0 {
		confirmedIdx, confirmedPwm, confirmErr := f.confirmMaxBoundary(ctx, fan, distinct, startIdx, roughIdx, curveData)
		if confirmErr != nil {
			return 0, 0, confirmErr
		}
		return confirmedIdx, confirmedPwm, nil
	}

	// Fallback in case the threshold is unusually strict due to outliers.
	fallbackIdx := points[len(points)-1].idx
	fallbackPwm := distinct[fallbackIdx]
	ui.Warning("Fan %s: no qualifying max boundary found in top range, using fallback PWM %d", fan.GetId(), fallbackPwm)
	return fallbackIdx, fallbackPwm, nil
}

func (f *FanCurveAnalyzer) confirmMaxBoundary(
	ctx context.Context,
	fan fans.Fan,
	distinct []int,
	startIdx int,
	roughIdx int,
	curveData map[int]float64,
) (maxIdx int, maxPwm int, err error) {
	lastIdx := len(distinct) - 1
	confirmIdxSet := map[int]struct{}{}

	for idx := max(startIdx, lastIdx-3); idx <= lastIdx; idx++ {
		confirmIdxSet[idx] = struct{}{}
	}
	for _, idx := range []int{roughIdx - 1, roughIdx, roughIdx + 1} {
		if idx >= startIdx && idx <= lastIdx {
			confirmIdxSet[idx] = struct{}{}
		}
	}

	confirmIndices := make([]int, 0, len(confirmIdxSet))
	for idx := range confirmIdxSet {
		confirmIndices = append(confirmIndices, idx)
	}
	sort.Ints(confirmIndices)

	peakConfirmed := 0.0
	for _, idx := range confirmIndices {
		pwm := distinct[idx]
		rpm, measureErr := f.measureAtPwm(ctx, fan, pwm, configuration.CurrentConfig.Analysis.SettleTimeout)
		if measureErr != nil {
			return 0, 0, measureErr
		}
		if rpm < 0 {
			continue
		}
		curveData[pwm] = rpm
		if rpm > peakConfirmed {
			peakConfirmed = rpm
		}
	}

	if peakConfirmed <= 0 {
		fallbackPwm := distinct[roughIdx]
		ui.Warning("Fan %s: max boundary confirmation failed, using rough candidate PWM %d", fan.GetId(), fallbackPwm)
		return roughIdx, fallbackPwm, nil
	}

	threshold := peakConfirmed * 0.95
	for idx := lastIdx; idx >= startIdx; idx-- {
		pwm := distinct[idx]
		rpm, exists := curveData[pwm]
		if !exists {
			continue
		}
		if rpm >= threshold {
			ui.Info("Fan %s: max boundary confirmed at PWM %d (threshold %.1f RPM)", fan.GetId(), pwm, threshold)
			return idx, pwm, nil
		}
	}

	fallbackPwm := distinct[roughIdx]
	ui.Warning("Fan %s: no confirmed max boundary above threshold, using rough candidate PWM %d", fan.GetId(), fallbackPwm)
	return roughIdx, fallbackPwm, nil
}

func (f *FanCurveAnalyzer) sampleInteriorCoarse(
	ctx context.Context,
	fan fans.Fan,
	distinct []int,
	startIdx int,
	maxIdx int,
	curveData map[int]float64,
) (map[int]float64, error) {
	if maxIdx <= startIdx+1 {
		return curveData, nil
	}

	step := configuration.CurrentConfig.Analysis.CoarseStep * 2
	if step < 8 {
		step = 8
	}

	count := 0
	lastMeasuredPwm := distinct[startIdx]
	for idx := startIdx + step; idx < maxIdx; idx += step {
		pwm := distinct[idx]
		if _, exists := curveData[pwm]; exists {
			lastMeasuredPwm = pwm
			continue
		}
		settleTimeout := settleTimeoutForPwmJump(lastMeasuredPwm, pwm, configuration.CurrentConfig.Analysis.SettleTimeout)
		rpm, err := f.measureAtPwm(ctx, fan, pwm, settleTimeout)
		if err != nil {
			return curveData, err
		}
		if rpm < 0 {
			continue
		}
		curveData[pwm] = rpm
		lastMeasuredPwm = pwm
		count++
	}

	ui.Info("Fan %s: Interior coarse sampling captured %d points", fan.GetId(), count)
	return curveData, nil
}

const (
	// maxCurveTopVerificationRounds is the number of rounds of cleanUpAndVerifyCurveTop that measure values again.
	// If the top of the curve still needs verification after that, the fan uses the full range.
	maxCurveTopVerificationRounds = 4
	// curveTopVerificationSampleCount is the number of RPM readings per value measured again by
	// cleanUpAndVerifyCurveTop (median)
	curveTopVerificationSampleCount = 3
	// curveTopVerificationSampleDelay is the minimum time between these readings. It is longer than drivers cache
	// the RPM value (it87: about 1.5 s), so each reading is a new one.
	curveTopVerificationSampleDelay = 2 * time.Second
	// curveTopVerificationMinPwmDifference is how far the derived maxPwm has to be below the highest measured PWM
	// value for cleanUpAndVerifyCurveTop to measure the samples again: a bad reading that lowers maxPwm by at most
	// this many values isn't worth the time (the same threshold as fans.LegacySaturationHintMinDifference).
	curveTopVerificationMinPwmDifference = 8
)

// cleanUpAndVerifyCurveTop cleans up the measured samples (see rpmCurveMeasurementCleanup) and verifies the samples
// that decide the derived maxPwm: it measures them again (see curveTopValuesToVerify) with readings that can't come
// from a driver cache, and cleans up again, until the derived maxPwm rests on verified samples only. The new
// measurement always replaces the sample; rpmContradicts only decides whether the change is logged. Each value is
// measured again at most once.
// Only fans that use their saturation point (verifyCurveTop) are measured again: for the others, the rule is
// fans.SaturationRuleUnverified if a value would have to be measured again, so the analysis isn't longer than the full
// range needs.
// The fan uses the full range (fans.SaturationRuleFullRange) if that takes more than maxCurveTopVerificationRounds
// rounds, if a value can't be measured again (the fan doesn't report the PWM value), or if the fan still doesn't spin
// at the highest measured PWM value after it was measured again (see isTopSampleSuspect, isTopSampleStopped).
// It also sets slowsDownAtTop (see isSlowingDownAtTop).
func (f *FanCurveAnalyzer) cleanUpAndVerifyCurveTop(ctx context.Context, fan fans.Fan, samples map[int]float64) (map[int]float64, error) {
	samples = maps.Clone(samples)
	verified := map[int]bool{}
	unverifiable := false
	for round := 0; ; round++ {
		curveData, err := f.rpmCurveMeasurementCleanup(maps.Clone(samples))
		if err != nil {
			return nil, err
		}
		toVerify := curveTopValuesToVerify(samples, curveData, f.saturationRule, f.rpmOutliers, verified)
		if len(toVerify) == 0 {
			f.slowsDownAtTop = isSlowingDownAtTop(samples, verified)
			// a suspect top sample has been measured again here: only a stopped fan is still implausible
			if unverifiable || isTopSampleStopped(samples) {
				ui.Warning("Fan %s: Unable to verify the top of the RPM curve: the fan doesn't report the PWM value, or doesn't spin at the highest one", fan.GetId())
				f.saturationRule = fans.SaturationRuleFullRange
			}
			return curveData, nil
		}
		if !f.verifyCurveTop {
			ui.Debug("Fan %s: Not measuring PWM %v again, the fan doesn't use its saturation point as maxPwm",
				fan.GetId(), toVerify)
			f.saturationRule = fans.SaturationRuleUnverified
			return curveData, nil
		}
		if round >= maxCurveTopVerificationRounds {
			ui.Warning("Fan %s: The top of the RPM curve is still inconsistent after measuring it again %d times", fan.GetId(), round)
			f.saturationRule = fans.SaturationRuleFullRange
			return curveData, nil
		}

		ui.Info("Fan %s: Verifying the top of the RPM curve, measuring PWM %v again", fan.GetId(), toVerify)
		sampleDelay := curveTopVerificationSampleDelay
		if delay := f.fanController.observedReadbackDelay; delay != nil && *delay > sampleDelay {
			sampleDelay = *delay
		}
		for _, pwm := range toVerify {
			rpm, err := f.measureAtPwmWithSamples(ctx, fan, pwm, configuration.CurrentConfig.Analysis.SettleTimeout,
				curveTopVerificationSampleCount, sampleDelay)
			if err != nil {
				return nil, err
			}
			verified[pwm] = true
			if rpm < 0 {
				unverifiable = true
				continue
			}
			if rpmContradicts(samples[pwm], rpm) {
				ui.Info("Fan %s: PWM %d measured again: %.0f RPM instead of %.0f RPM", fan.GetId(), pwm, rpm, samples[pwm])
			}
			// its readings are independent of each other, unlike those of the first measurement
			samples[pwm] = rpm
		}
	}
}

// curveTopValuesToVerify returns the measured PWM values (ascending) that cleanUpAndVerifyCurveTop has to measure
// again and hasn't yet: if the derived maxPwm of the cleaned-up curve is more than
// curveTopVerificationMinPwmDifference below the highest measured PWM value (or below it at all, if the cleanup gave
// the given rule fans.SaturationRuleFullRange), every
// measured value from the highest one at or below maxPwm up to the highest one, starting lower if a sample below it
// (except the outliers removeRpmOutliers removed) is close to the RPM at maxPwm: making the curve monotonic lifts
// the values above it, so it can decide maxPwm. And the highest one if its sample is suspect (see
// isTopSampleSuspect).
func curveTopValuesToVerify(samples map[int]float64, curveData map[int]float64, rule fans.SaturationRule, outliers []int,
	verified map[int]bool) []int {
	pwms := util.SortedKeys(samples)
	if len(pwms) == 0 {
		return nil
	}
	top := pwms[len(pwms)-1]
	_, maxPwm := fans.ComputePwmBoundariesFromCurveData(curveData, fans.MaxPwmValue)

	minPwmDifference := curveTopVerificationMinPwmDifference
	if rule == fans.SaturationRuleFullRange {
		// measuring again may give a plateau the full range isn't needed for
		minPwmDifference = 0
	}

	var result []int
	if maxPwm < top-minPwmDifference {
		peakRpm := 0.0
		for _, rpm := range curveData {
			peakRpm = math.Max(peakRpm, rpm)
		}
		closeToMaxPwmRpm := curveTopTolerance * fans.MaxPwmRpmRatio * peakRpm
		from := pwms[0]
		for _, pwm := range pwms {
			if pwm <= maxPwm {
				from = pwm
			}
		}
		for _, pwm := range pwms {
			if pwm < from && samples[pwm] >= closeToMaxPwmRpm && !slices.Contains(outliers, pwm) {
				from = pwm
				break
			}
		}
		for _, pwm := range pwms {
			if pwm >= from && !verified[pwm] {
				result = append(result, pwm)
			}
		}
	} else if isTopSampleSuspect(samples) && !verified[top] {
		result = append(result, top)
	}
	return result
}

// isTopSampleSuspect returns whether the sample at the highest measured PWM value is implausible: not spinning
// although lower values spin, or slower than curveTopTolerance times the median of the (up to)
// rpmOutlierLocalSamples spinning samples below it. The cleanup lifts it to the samples below, so the derived maxPwm
// would ignore a fan that only gets fast at full speed.
func isTopSampleSuspect(samples map[int]float64) bool {
	pwms := util.SortedKeys(samples)
	if len(pwms) < 2 {
		return false
	}
	top := pwms[len(pwms)-1]
	var below []float64
	for i := len(pwms) - 2; i >= 0 && len(below) < rpmOutlierLocalSamples; i-- {
		if rpm := samples[pwms[i]]; fans.IsRpmLikelySpinning(rpm) {
			below = append(below, rpm)
		}
	}
	if len(below) == 0 {
		return false
	}
	return samples[top] < curveTopTolerance*util.MedianFloat64(below)
}

// isSlowingDownAtTop returns whether the fan gets slower at high PWM values: the median of the verified samples at
// the (up to) slowingDownSamples highest verified PWM values is slower than slowingDownRatio times the median of the
// (up to) slowingDownSamples fastest verified samples. The sample at the highest measured PWM value has to be
// verified. Only verified samples count, so a bad reading the verification didn't measure again can't make it true.
// The medians and the ratio allow for tach noise on the flat top of a saturating fan.
func isSlowingDownAtTop(samples map[int]float64, verified map[int]bool) bool {
	pwms := util.SortedKeys(samples)
	if len(pwms) == 0 || !verified[pwms[len(pwms)-1]] {
		return false
	}
	var byPwm []float64
	for _, pwm := range pwms {
		if verified[pwm] {
			byPwm = append(byPwm, samples[pwm])
		}
	}
	top := byPwm[max(0, len(byPwm)-slowingDownSamples):]
	byRpm := slices.Sorted(slices.Values(byPwm))
	fastest := byRpm[max(0, len(byRpm)-slowingDownSamples):]
	return util.MedianFloat64(top) < slowingDownRatio*util.MedianFloat64(fastest)
}

// isTopSampleStopped returns whether the sample at the highest measured PWM value doesn't spin, although a lower one
// does.
func isTopSampleStopped(samples map[int]float64) bool {
	pwms := util.SortedKeys(samples)
	if len(pwms) == 0 || fans.IsRpmLikelySpinning(samples[pwms[len(pwms)-1]]) {
		return false
	}
	for _, rpm := range samples {
		if fans.IsRpmLikelySpinning(rpm) {
			return true
		}
	}
	return false
}

// rpmContradicts returns whether a new measurement contradicts the sample: they differ by more than the tolerance
// of curveTopTolerance.
func rpmContradicts(sample float64, measured float64) bool {
	return math.Min(sample, measured) < curveTopTolerance*math.Max(sample, measured)
}

func settleTimeoutForPwmJump(previousPwm int, targetPwm int, fullSettleTimeout time.Duration) time.Duration {
	if util.Abs(targetPwm-previousPwm) >= 8 {
		return fullSettleTimeout
	}
	return 0
}

func (f *FanCurveAnalyzer) rpmCurveMeasurementCleanup(curveData map[int]float64) (interpolatedCurveData map[int]float64, err error) {
	if len(curveData) == 0 {
		return nil, fmt.Errorf("cannot clean up empty fan curve data")
	}

	// before the curve is made monotonic, which would lift every higher value to an outlier
	f.rpmOutliers = removeRpmOutliers(curveData)
	samples := map[int]float64{}
	for pwm, rpm := range curveData {
		if fans.IsRpmLikelySpinning(rpm) {
			samples[pwm] = rpm
		}
	}

	firstNonZeroPwm := -1
	sortedPwmValues := util.SortedKeys(curveData)
	for _, pwm := range sortedPwmValues {
		if fans.IsRpmLikelySpinning(curveData[pwm]) {
			firstNonZeroPwm = pwm
			break
		}
	}
	if firstNonZeroPwm < 0 {
		return nil, fmt.Errorf("curve data contains no spinning sample above noise threshold")
	}

	for _, pwm := range sortedPwmValues {
		if pwm < firstNonZeroPwm || !fans.IsRpmLikelySpinning(curveData[pwm]) {
			curveData[pwm] = 0
		}
	}

	if _, exists := curveData[fans.MinPwmValue]; !exists {
		curveData[fans.MinPwmValue] = 0
	}
	if _, exists := curveData[fans.MaxPwmValue]; !exists {
		curveData[fans.MaxPwmValue] = curveData[sortedPwmValues[len(sortedPwmValues)-1]]
	}

	lastPwm := fans.MaxPwmValue

	// Interpolation Phase:
	// First Step: Interpolate stepwise (using util.InterpolateStep()) until the first sample above the spin/noise threshold is reached, to ensure the curve data contains the critical "startPwm" point where the fan is first considered to be spinning.
	// Second Step: Interpolate linearly (using util.InterpolateLinearly()) between all measured points to fill in any remaining gaps, ensuring the curve data contains the full range of PWM values as keys.
	interpolatedCurveData, err = util.InterpolateStep(&curveData, 0, firstNonZeroPwm)
	if err != nil {
		return nil, fmt.Errorf("error interpolating curve data: %v", err)
	}
	interpolatedCurveData, err = util.InterpolateLinearly(&interpolatedCurveData, firstNonZeroPwm, lastPwm)
	if err != nil {
		return nil, fmt.Errorf("error during linear interpolation of fan curve data: %w", err)
	}
	interpolatedCurveData = util.EnsureMonotonicallyIncreasing(interpolatedCurveData, firstNonZeroPwm, lastPwm)

	// Smooth only the range between the start PWM and PWM 255 (both exclusive): the start PWM keeps its measured
	// value, so the derived startPwm doesn't drift, and PWM 255 keeps the peak RPM.
	// The range doesn't depend on the derived maxPwm, which is computed from the smoothed curve.
	startPwmRaw, _ := fans.ComputePwmBoundariesFromCurveData(interpolatedCurveData, fans.MaxPwmValue)
	if fans.MaxPwmValue-startPwmRaw > 1 {
		interiorStart := startPwmRaw + 1
		interiorStop := fans.MaxPwmValue - 1
		interpolatedCurveData = util.SmoothMapValuesKalman(interpolatedCurveData, interiorStart, interiorStop, util.DefaultKalmanConfig)
	}

	f.saturationRule = saturationRuleOfCurve(interpolatedCurveData, samples)
	return interpolatedCurveData, nil
}

const (
	// minHigherSamplesForOutlierCheck is the number of samples at higher PWM values that a sample needs to be
	// checked by removeRpmOutliers.
	minHigherSamplesForOutlierCheck = 2
	// rpmOutlierRatio is the tolerance of removeRpmOutliers: a sample is an outlier if its RPM times this ratio is
	// above the RPM of the samples at higher PWM values (see rpmOutlierReference). It allows for tach noise: with a
	// lower tolerance, the filter removes the fast samples of the noisy flat top of a saturating fan, except the top
	// ones, which raises the derived maxPwm. Outliers within the tolerance are left to cleanUpAndVerifyCurveTop.
	rpmOutlierRatio = 0.95
	// curveTopTolerance is the tolerance of cleanUpAndVerifyCurveTop: the RPM difference (as a ratio) that it
	// treats as a contradiction, and that makes a sample decide the derived maxPwm (see curveTopValuesToVerify,
	// isTopSampleSuspect).
	curveTopTolerance = 0.98
	// slowingDownRatio and slowingDownSamples decide when isSlowingDownAtTop reports a fan that gets slower at high
	// PWM values (see there). The ratio is above the tach noise, which can make the top samples of a saturating fan
	// a few percent slower than the fastest ones.
	slowingDownRatio   = 0.95
	slowingDownSamples = 3
	// rpmOutlierLocalSamples is the number of the next higher samples of the local reference of removeRpmOutliers
	rpmOutlierLocalSamples = 3
)

// removeRpmOutliers deletes the spinning samples from the measured curve data that are faster than the fan at
// higher PWM values, and returns their PWM values (ascending). A fan doesn't slow down when the PWM value rises, so
// a sample is an outlier if its RPM times rpmOutlierRatio is above the RPM of the spinning samples at higher PWM
// values (rpmOutlierReference; e.g. a garbage tach reading). Making the curve monotonic would lift every higher
// value to such a sample, and the derived maxPwm would drop to it. Samples with fewer than
// minHigherSamplesForOutlierCheck spinning samples above them are kept, so the top sample always is. Slow samples
// are not removed: the curve is made monotonic.
// The filter can't catch every outlier: a reading close to the speed of the fan at higher PWM values passes, and
// still can lower the derived maxPwm. cleanUpAndVerifyCurveTop measures the top of the curve again for this.
func removeRpmOutliers(curveData map[int]float64) (removed []int) {
	var spinning []int
	for _, pwm := range util.SortedKeys(curveData) {
		if fans.IsRpmLikelySpinning(curveData[pwm]) {
			spinning = append(spinning, pwm)
		}
	}
	for i, pwm := range spinning {
		higher := spinning[i+1:]
		if len(higher) < minHigherSamplesForOutlierCheck {
			break
		}
		higherRpms := make([]float64, len(higher))
		for j, higherPwm := range higher {
			higherRpms[j] = curveData[higherPwm]
		}
		if curveData[pwm]*rpmOutlierRatio > rpmOutlierReference(higherRpms) {
			removed = append(removed, pwm)
		}
	}
	for _, pwm := range removed {
		delete(curveData, pwm)
	}
	return removed
}

// rpmOutlierReference returns the RPM removeRpmOutliers compares a sample with, given the RPM values of the spinning
// samples at higher PWM values (ascending by PWM): the lower of their median and the median of the next
// rpmOutlierLocalSamples of them. The local median catches a sample that is as fast as the flat top of a saturating
// fan, but far below it.
func rpmOutlierReference(higherRpms []float64) float64 {
	local := higherRpms[:min(len(higherRpms), rpmOutlierLocalSamples)]
	return math.Min(util.MedianFloat64(higherRpms), util.MedianFloat64(local))
}

// saturationRuleOfCurve returns how maxPwm is derived from the cleaned-up curve: fans.SaturationRuleFullRange if the top of
// the curve (the RPM values with at least fans.MaxPwmRpmRatio of the peak) is backed by a single spinning sample
// below the highest sampled PWM value, else fans.SaturationRulePeakRatio. It backs up removeRpmOutliers and
// cleanUpAndVerifyCurveTop.
// samples are the spinning samples the curve was made from (without outliers).
func saturationRuleOfCurve(curveData map[int]float64, samples map[int]float64) fans.SaturationRule {
	if _, maxPwm := fans.ComputePwmBoundariesFromCurveData(curveData, fans.MaxPwmValue); maxPwm >= fans.MaxPwmValue {
		return fans.SaturationRulePeakRatio
	}
	peakRpm := 0.0
	for _, rpm := range curveData {
		peakRpm = math.Max(peakRpm, rpm)
	}
	threshold := peakRpm * fans.MaxPwmRpmRatio
	topPwm := -1
	for pwm := range samples {
		topPwm = max(topPwm, pwm)
	}
	backing := 0
	for pwm, rpm := range samples {
		if rpm < threshold {
			continue
		}
		if pwm == topPwm {
			// the top sample reaches it: the curve rises up to the highest sampled value
			return fans.SaturationRulePeakRatio
		}
		backing++
	}
	if backing >= 2 {
		return fans.SaturationRulePeakRatio
	}
	return fans.SaturationRuleFullRange
}

// measureAtPwm sets the fan to the given target PWM value, optionally waits for it to settle,
// takes SampleCount RPM samples spaced SampleDelay apart, and returns
// their median as a robust per-point estimate. After each write it polls the reported PWM until it matches the
// expected value, for up to FanResponseDelay, and records the time it took as an observed readback delay.
// Returns -1 (with nil error) if the reported PWM does not match the expected value after
// pwmMismatchRetries+1 writes (indicates the hardware ignored the request).
// If settleTimeout > 0, waitForFanToSettle is called with that timeout (used for large PWM steps).
// If settleTimeout == 0, a plain FanResponseDelay sleep is used instead (sufficient for small steps).
func (f *FanCurveAnalyzer) measureAtPwm(ctx context.Context, fan fans.Fan, pwm int, settleTimeout time.Duration) (float64, error) {
	return f.measureAtPwmWithSamples(ctx, fan, pwm, settleTimeout,
		configuration.CurrentConfig.Analysis.SampleCount, configuration.CurrentConfig.Analysis.SampleDelay)
}

// measureAtPwmWithSamples is measureAtPwm with the given number of RPM samples and time between them.
func (f *FanCurveAnalyzer) measureAtPwmWithSamples(ctx context.Context, fan fans.Fan, pwm int, settleTimeout time.Duration,
	sampleCount int, sampleDelay time.Duration) (float64, error) {
	// pwm is a target value (pre-pwmMap). setTargetPwm applies the pwmMap itself, so the mapped
	// raw value is only used to compute the expected readback and for log messages.
	actualPwm := f.fanController.applyPwmMapToTarget(pwm)
	expectedPwm := f.fanController.getReportedPwmAfterApplyingPwm(actualPwm)
	matchedPwm := false
	for attempt := 0; attempt <= pwmMismatchRetries; attempt++ {
		writesBefore := f.fanController.pwmWriteCount
		err := f.fanController.setTargetPwm(pwm)
		if err != nil {
			return 0, fmt.Errorf("unable to set PWM %d (target %d): %w", actualPwm, pwm, err)
		}
		wrote := f.fanController.pwmWriteCount != writesBefore

		// The reported PWM may lag behind the requested value on some hardware: wait up to FanResponseDelay for it
		currentPwm, matched, delay, err := f.fanController.waitForReadback(ctx,
			func(reported int) bool { return reported == expectedPwm },
			configuration.CurrentConfig.FanResponseDelay.Duration())
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			return 0, fmt.Errorf("fan %s: unable to read PWM: %w", fan.GetId(), err)
		}
		if matched {
			if wrote && fan.Supports(fans.FeaturePwmSensor) {
				f.fanController.observeReadbackDelay(delay)
			}
			matchedPwm = true
			break
		}

		ui.Debug("Fan %s: PWM mismatch at target %d: expected %d, got %d (attempt %d/%d)",
			fan.GetId(), pwm, expectedPwm, currentPwm, attempt+1, pwmMismatchRetries+1)
	}
	if !matchedPwm {
		ui.Debug("Fan %s: skipping target %d after repeated PWM mismatches", fan.GetId(), pwm)
		return -1, nil
	}

	if settleTimeout > 0 {
		if err := f.waitForFanToSettle(ctx, fan, settleTimeout); err != nil {
			return 0, err
		}
	} else {
		// Small PWM step — a response-delay sleep is sufficient.
		if err := sleepWithContext(ctx, f.clock(), configuration.CurrentConfig.FanResponseDelay.Duration()); err != nil {
			return 0, err
		}
	}

	if sampleCount <= 0 {
		sampleCount = 1
	}
	samples := make([]float64, 0, sampleCount)
	for i := 0; i < sampleCount; i++ {
		if i > 0 {
			if err := sleepWithContext(ctx, f.clock(), sampleDelay); err != nil {
				return 0, err
			}
		}
		r, err := fan.GetRpm()
		if err != nil {
			ui.Warning("Unable to read RPM of fan %s: %v", fan.GetId(), err)
			continue
		}
		samples = append(samples, float64(r))
	}
	if len(samples) == 0 {
		return 0, fmt.Errorf("no RPM samples collected at PWM %d", pwm)
	}
	return util.MedianFloat64(samples), nil
}

// waitForFanToSettle waits until the fan's RPM readings are stable (requiredConsecutive consecutive
// readings with diff <= MaxRpmDiffForSettledFan). If timeout > 0 and the deadline is exceeded, a
// warning is logged and the function returns early rather than blocking forever.
func (f *FanCurveAnalyzer) waitForFanToSettle(ctx context.Context, fan fans.Fan, timeout time.Duration) error {
	const requiredConsecutive = 3
	const settleWindowSize = 8
	clock := f.clock()
	settleSampleInterval := f.settleSampleInterval
	if settleSampleInterval <= 0 {
		settleSampleInterval = defaultSettleSampleInterval
	}
	const minSamplesForDecision = 6
	diffThreshold := configuration.CurrentConfig.MaxRpmDiffForSettledFan

	firstRpm := 0.0
	if r, err := fan.GetRpm(); err == nil {
		firstRpm = float64(r)
	}
	filter := util.NewKalmanFilter(util.DefaultKalmanConfig, firstRpm)
	window := make([]float64, 0, settleWindowSize)
	var prevMean *float64
	var prevRange *float64

	var deadline time.Time
	if timeout > 0 {
		deadline = clock.Now().Add(timeout)
	}

	consecutiveStable := 0
	for consecutiveStable < requiredConsecutive {
		if timeout > 0 && clock.Now().After(deadline) {
			ui.Warning("Fan %s did not settle within %v, continuing anyway (%d/%d stable readings)", fan.GetId(), timeout, consecutiveStable, requiredConsecutive)
			return nil
		}
		if err := sleepWithContext(ctx, clock, settleSampleInterval); err != nil {
			return err
		}

		currentRpm, err := fan.GetRpm()
		if err != nil {
			ui.Warning("Fan %s: Cannot read RPM value: %v", fan.GetId(), err)
			continue
		}

		filtered := filter.Update(float64(currentRpm))
		window = append(window, filtered)
		if len(window) > settleWindowSize {
			window = window[1:]
		}

		if len(window) < minSamplesForDecision {
			ui.Debug("Fan %s: Waiting for fan to settle (%d/%d stable readings, collecting baseline %d/%d)",
				fan.GetId(), consecutiveStable, requiredConsecutive, len(window), minSamplesForDecision)
			continue
		}

		stable, meanNow, rangeNow := evaluateAdaptiveSettling(window, prevMean, prevRange, diffThreshold)
		if stable {
			consecutiveStable++
		} else {
			consecutiveStable = 0
		}
		prevMean = &meanNow
		prevRange = &rangeNow

		ui.Debug("Fan %s: Waiting for fan to settle (%d/%d stable readings, mean=%.1f, noiseRange=%.1f)",
			fan.GetId(), consecutiveStable, requiredConsecutive, meanNow, rangeNow)
	}
	ui.Debug("Fan %s has settled (%d consecutive stable readings)", fan.GetId(), requiredConsecutive)
	return nil
}

// evaluateAdaptiveSettling judges a window of filtered RPM readings. The noise is the range of the readings around
// their linear trend (see detrendedRange): the plain range of a fan that still ramps up or down contains the ramp,
// which would make any steady ramp look like noise, and so like a settled fan.
func evaluateAdaptiveSettling(window []float64, prevMean *float64, prevRange *float64, baseThreshold float64) (bool, float64, float64) {
	meanNow := util.Avg(window)
	rangeNow := detrendedRange(window)

	// A minimum floor avoids treating near-zero quantization as "perfectly stable".
	effectiveNoise := math.Max(2.0, rangeNow)
	trendPerSample := math.Abs(window[len(window)-1]-window[0]) / float64(len(window)-1)

	if prevMean == nil || prevRange == nil {
		trendStable := trendPerSample <= math.Max(1.0, effectiveNoise*0.35)
		return trendStable, meanNow, rangeNow
	}

	drift := math.Abs(meanNow - *prevMean)
	rangeDelta := math.Abs(rangeNow - *prevRange)

	meanStable := drift <= math.Max(baseThreshold, effectiveNoise)
	noiseStable := rangeDelta <= math.Max(2.0, *prevRange*0.35)
	trendStable := trendPerSample <= math.Max(1.0, effectiveNoise*0.35)

	return meanStable && noiseStable && trendStable, meanNow, rangeNow
}

// detrendedRange returns max - min of the residuals of values around their least squares line
// (values are equally spaced). 0 for fewer than two values.
func detrendedRange(values []float64) float64 {
	n := len(values)
	if n < 2 {
		return 0
	}
	meanX := float64(n-1) / 2
	meanY := util.Avg(values)
	var covXY, varX float64
	for i, y := range values {
		dx := float64(i) - meanX
		covXY += dx * (y - meanY)
		varX += dx * dx
	}
	slope := covXY / varX
	minResidual, maxResidual := math.Inf(1), math.Inf(-1)
	for i, y := range values {
		residual := y - (meanY + slope*(float64(i)-meanX))
		minResidual = math.Min(minResidual, residual)
		maxResidual = math.Max(maxResidual, residual)
	}
	return maxResidual - minResidual
}
