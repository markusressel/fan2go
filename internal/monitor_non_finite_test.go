package internal

import (
	"encoding/json"
	"math"
	"os/exec"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A value that is NaN or infinite is a failed reading: it doesn't enter the moving average (where a NaN would
// stay forever), and it doesn't count as a fresh reading, so the sensor becomes stale and the fans using it
// apply onSensorFailure.
func TestUpdateSensor_NonFiniteValueIsAFailedReading(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	t.Cleanup(func() { configuration.CurrentConfig = originalConfig })
	configuration.CurrentConfig.TempRollingWindowSize = 10
	staleTimeout := configuration.UnitDuration(10 * time.Second)
	configuration.CurrentConfig.SensorStaleTimeout = &staleTimeout

	for name, nonFinite := range map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1)} {
		t.Run(name, func(t *testing.T) {
			clock := util.NewFakeClock(time.Unix(1000, 0))
			sensor := &panickingSensor{value: 50000}
			updateSensor(sensor, clock)
			require.Equal(t, 50000.0, sensor.GetMovingAvg())
			lastGoodReadingTime := clock.Now()

			// WHEN: the sensor returns a non-finite value for longer than the stale timeout
			sensor.value = nonFinite
			for i := 0; i < 11; i++ {
				clock.Advance(time.Second)
				updateSensor(sensor, clock)
			}

			// THEN: every reading failed, the average is unchanged, and the sensor is stale
			status := sensor.GetReadingStatus()
			assert.Equal(t, 11, status.ConsecutiveFailures)
			assert.Equal(t, 50000.0, status.LastReading.Value)
			assert.Equal(t, lastGoodReadingTime, status.LastReading.Time)
			assert.Equal(t, 50000.0, sensor.GetMovingAvg())
			_, err := sensors.FreshReading(sensor, clock.Now(), staleTimeout.Duration())
			assert.ErrorIs(t, err, sensors.ErrSensorStale)

			// WHEN: the sensor returns a finite value again
			sensor.value = 90000
			clock.Advance(time.Second)
			updateSensor(sensor, clock)

			// THEN: the average moves towards it (it was not poisoned)
			assert.InDelta(t, 54000.0, sensor.GetMovingAvg(), 0.001)
			assert.Equal(t, 0, sensor.GetConsecutiveFailures())
		})
	}
}

// A non-finite moving average (which updateSensor never sets) is replaced by the next reading.
func TestUpdateSensor_NonFiniteMovingAverageStartsOver(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	t.Cleanup(func() { configuration.CurrentConfig = originalConfig })
	configuration.CurrentConfig.TempRollingWindowSize = 10

	clock := util.NewFakeClock(time.Unix(1000, 0))
	sensor := &panickingSensor{value: 50000}
	updateSensor(sensor, clock)
	sensor.SetMovingAvg(math.NaN())

	sensor.value = 60000
	updateSensor(sensor, clock)

	assert.Equal(t, 60000.0, sensor.GetMovingAvg())
}

// A cmd sensor that prints "nan" keeps a finite moving average, so the REST API can still encode it.
func TestUpdateSensor_CmdSensorPrintingNaN_KeepsTheSensorJsonEncodable(t *testing.T) {
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found")
	}
	originalConfig := configuration.CurrentConfig
	t.Cleanup(func() { configuration.CurrentConfig = originalConfig })
	configuration.CurrentConfig.TempRollingWindowSize = 10

	clock := util.NewFakeClock(time.Unix(1000, 0))
	sensor, err := sensors.NewSensor(configuration.SensorConfig{
		ID:  "cmd",
		Cmd: &configuration.CmdSensorConfig{RunAsRoot: true, Exec: echo, Args: []string{"50000"}},
	})
	require.NoError(t, err)
	updateSensor(sensor, clock)

	// WHEN
	sensor.(*sensors.CmdSensor).Config.Cmd.Args = []string{"nan"}
	clock.Advance(time.Second)
	updateSensor(sensor, clock)

	// THEN
	assert.Equal(t, 1, sensor.GetConsecutiveFailures())
	assert.Equal(t, 50000.0, sensor.GetMovingAvg())
	_, err = json.Marshal(sensor)
	assert.NoError(t, err)
}
