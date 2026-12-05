package curves

import (
	"fmt"
	"sync"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

// minStaleGapDt is the lower bound of the dt that a stale period of the sensor counts as, see staleGapDt.
const minStaleGapDt = time.Second

// staleGapDt returns the dt that a PID curve uses for the step after a stale period of its sensor:
// one polling period, but at least minStaleGapDt (like the gap rule of the pid control algorithm),
// which keeps the D term of a temperature change during the outage small.
func staleGapDt(pollingRate time.Duration) time.Duration {
	return max(minStaleGapDt, pollingRate)
}

type PidSpeedCurve struct {
	Config   configuration.CurveConfig `json:"config"`
	Value    float64                   `json:"value"`
	registry RegistryReader

	pidLoop *util.PidLoop
	// clock is the time source for the staleness check of the sensor value (nil means util.RealClock)
	clock util.Clock

	// stepMu serializes Evaluate, which steps pidLoop and updates lastStepReadingTime
	stepMu sync.Mutex
	// lastStepReadingTime is the time of the sensor reading the pid loop was last stepped with
	// (zero before the first step)
	lastStepReadingTime time.Time

	// last is the error and time of the last evaluation (guarded by mu, like Value)
	last evaluation

	mu sync.RWMutex
}

func (c *PidSpeedCurve) BindRegistry(registry RegistryReader) {
	c.registry = registry
}

// SetClock replaces the time source for the staleness check of the sensor value. Intended for tests.
func (c *PidSpeedCurve) SetClock(clock util.Clock) {
	c.clock = clock
}

func (c *PidSpeedCurve) GetId() string {
	return c.Config.ID
}

// Evaluate steps the pid loop with the last successful raw reading of the sensor (not its moving average),
// using the time between two readings as dt. It doesn't read the sensor itself.
// The loop is only stepped when a new reading has arrived since the last step. Otherwise, the previous
// value is returned unchanged, so evaluating the curve more often than the sensor is read doesn't distort
// the I and D terms.
// If the time since the reading of the last step is longer than the sensorStaleTimeout (the sensor value
// was stale in between), the loop continues as if that time had been one step of staleGapDt, keeping its
// integral.
func (c *PidSpeedCurve) Evaluate() (value float64, err error) {
	now := getClock(c.clock).Now()
	c.stepMu.Lock()
	defer c.stepMu.Unlock()
	value, err = c.evaluate(now)
	return c.storeResult(value, err, now)
}

// evaluate steps the pid loop (see Evaluate). The caller must hold stepMu.
func (c *PidSpeedCurve) evaluate(now time.Time) (value float64, err error) {
	if c.registry == nil {
		return 0, fmt.Errorf("no registry bound to speed curve '%s'", c.Config.ID)
	}
	sensor, reading, err := getSensorReading(c.registry, c.Config.PID.Sensor, now)
	if err != nil {
		return 0, fmt.Errorf("curve %s: %w", c.Config.ID, err)
	}

	if !c.lastStepReadingTime.IsZero() && !reading.Time.After(c.lastStepReadingTime) {
		// no new reading since the last step
		return c.CurrentValue(), nil
	}

	if !c.lastStepReadingTime.IsZero() &&
		reading.Time.Sub(c.lastStepReadingTime) > configuration.CurrentConfig.GetSensorStaleTimeout() {
		// the sensor value was stale in between: applying the whole outage as a single step would make the
		// I term jump, and starting over would throw the integral away (the output would drop to the P term,
		// which can stop a fan that should cool). Count the outage as one step of staleGapDt instead, so the
		// loop continues from where it was.
		gapDt := staleGapDt(configuration.CurrentConfig.TempSensorPollingRate)
		ui.Debug("Curve '%s': sensor value was stale for %s, counting it as %s", c.Config.ID,
			reading.Time.Sub(c.lastStepReadingTime), gapDt)
		// the new reading is the measured value of the resumed step, so a temperature change during the outage
		// doesn't count as a change within gapDt (D term kick)
		c.pidLoop.ResumeAtMeasured(reading.Time.Add(-gapDt), reading.Value/1000.0)
	}

	measured := reading.Value
	pidTarget := c.Config.PID.SetPoint

	loopValue := c.pidLoop.LoopAt(reading.Time, pidTarget, measured/1000.0)
	curveValue := loopValue
	if !util.IsFinite(curveValue) {
		// the state of the pid loop is broken: start over. lastStepReadingTime is cleared too, so the next
		// evaluation steps the loop again (and fails again if it is still broken), even with the same reading,
		// instead of returning the previous value without an error.
		c.pidLoop.Reset()
		c.lastStepReadingTime = time.Time{}
		return 0, fmt.Errorf("curve %s: pid loop: %w: %v", c.Config.ID, util.ErrNotFinite, curveValue)
	}
	c.lastStepReadingTime = reading.Time

	ui.Debug("Evaluating curve '%s'. Sensor '%s' temp '%.0f°'. Desired speed: %.2f", c.Config.ID, sensor.GetId(), measured/1000, curveValue)
	return curveValue, nil
}

func (c *PidSpeedCurve) storeResult(value float64, err error, now time.Time) (float64, error) {
	err = checkFiniteResult(c.Config.ID, value, err)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.Value = value
	}
	c.last = evaluation{err: err, at: now}
	return c.Value, err
}

func (c *PidSpeedCurve) SetValue(value float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Value = value
}

func (c *PidSpeedCurve) CurrentValue() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Value
}

func (c *PidSpeedCurve) CurrentResult() CurveResult {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.last.result(c.Value)
}
