package curves

import (
	"math"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sensor value that is NaN or infinite (which the sensor monitor never records) fails every curve, which
// keeps its previous value. Before, the linear and PID curves returned NaN without an error, and the
// staircase curve returned the value of no step (0).
func TestCurves_NonFiniteSensorValue_IsAnError(t *testing.T) {
	for name, nonFinite := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1)} {
		t.Run(name, func(t *testing.T) {
			setUpStaleTimeout(t, 10*time.Second)
			clock := util.NewFakeClock(time.Unix(1000, 0))
			sensor := &MockSensor{ID: "sensor", MovingAvg: 70000, ReadingTime: clock.Now}
			curves := newSensorBoundCurves(t, sensor, clock)
			previous := map[string]float64{}
			for _, curve := range curves {
				value, err := curve.Evaluate()
				require.NoError(t, err, curve.GetId())
				previous[curve.GetId()] = value
			}

			// WHEN: the sensor value is not finite (a new reading)
			sensor.MovingAvg = nonFinite
			clock.Advance(time.Second)

			// THEN
			for _, curve := range curves {
				value, err := curve.Evaluate()
				assert.ErrorIs(t, err, util.ErrNotFinite, curve.GetId())
				assert.Equal(t, previous[curve.GetId()], value, curve.GetId())
				result := curve.CurrentResult()
				assert.ErrorIs(t, result.Err, util.ErrNotFinite, curve.GetId())
				assert.Equal(t, previous[curve.GetId()], result.Value, curve.GetId())
			}

			// WHEN: the sensor value is finite again
			sensor.MovingAvg = 70000
			clock.Advance(time.Second)

			// THEN: every curve recovers
			for _, curve := range curves {
				value, err := curve.Evaluate()
				assert.NoError(t, err, curve.GetId())
				assert.True(t, util.IsFinite(value), curve.GetId())
			}
		})
	}
}

// A non-finite result of a curve is stored as a failed evaluation, which keeps the previous value.
func TestCurves_NonFiniteResult_IsStoredAsError(t *testing.T) {
	setUpStaleTimeout(t, 10*time.Second)
	clock := util.NewFakeClock(time.Unix(1000, 0))
	sensor := &MockSensor{ID: "sensor", MovingAvg: 70000, ReadingTime: clock.Now}
	curves := newSensorBoundCurves(t, sensor, clock)
	previousValues := map[string]float64{}
	for _, curve := range curves {
		value, err := curve.Evaluate()
		require.NoError(t, err, curve.GetId())
		previousValues[curve.GetId()] = value
	}
	for _, curve := range curves {
		previous := previousValues[curve.GetId()]
		for _, nonFinite := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			value, err := curve.(resultStore).storeResult(nonFinite, nil, clock.Now())
			assert.ErrorIs(t, err, util.ErrNotFinite, curve.GetId())
			assert.Equal(t, previous, value, curve.GetId())
			result := curve.CurrentResult()
			assert.ErrorIs(t, result.Err, util.ErrNotFinite, curve.GetId())
			assert.Equal(t, previous, result.Value, curve.GetId())
		}
	}
}

// A PID curve whose loop returns a non-finite value (here: a non-finite gain, which the config validation
// rejects) fails on every evaluation and starts its loop over: with a new reading each time, and also if it is
// evaluated more often than the sensor is read (the same reading again). Before, the second evaluation with the
// same reading returned the previous value (0 at first) without an error.
// An infinite gain is not tested here: it gives NaN only if the error (or its integral or derivative) is exactly 0
// (Inf*0); otherwise the pid loop clamps the infinite output to 0 or 255.
func TestPidCurve_NonFiniteLoopValue_IsAnError(t *testing.T) {
	for name, gain := range map[string]float64{"NaN": math.NaN()} {
		for _, newReadings := range []bool{true, false} {
			setUpStaleTimeout(t, 10*time.Second)
			clock := util.NewFakeClock(time.Unix(1000, 0))
			readingTime := clock.Now()
			sensor := &MockSensor{ID: "sensor", MovingAvg: 70000, ReadingTime: func() time.Time {
				if newReadings {
					return clock.Now()
				}
				return readingTime
			}}
			reg := NewMockRegistry()
			reg.RegisterSensor(sensor)
			curve, err := NewSpeedCurve(createPidCurveConfig("pid", sensor.GetId(), 60, gain, 0, 0))
			require.NoError(t, err)
			curve.(*PidSpeedCurve).SetClock(clock)
			reg.RegisterCurve(curve)

			for i := 0; i < 3; i++ {
				_, err = curve.Evaluate()
				assert.ErrorIs(t, err, util.ErrNotFinite, "%s, new readings: %v, evaluation %d", name, newReadings, i)
				assert.ErrorIs(t, curve.CurrentResult().Err, util.ErrNotFinite, "%s, new readings: %v, evaluation %d", name, newReadings, i)
				clock.Advance(time.Second)
			}
		}
	}
}
