package sensors

import (
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
)

type sensorMap map[string]Sensor

func (m sensorMap) GetSensor(id string) (Sensor, bool) {
	s, ok := m[id]
	return s, ok
}

func sensorWithReading(id string, value float64, at time.Time) Sensor {
	s := &FileSensor{Config: configuration.SensorConfig{ID: id, File: &configuration.FileSensorConfig{}}}
	s.RecordReading(Reading{Value: value, Time: at})
	return s
}

func newFunctionSensor(functionType string, ids ...string) *FunctionSensor {
	return &FunctionSensor{
		Config: configuration.SensorConfig{
			ID: "function",
			Function: &configuration.FunctionSensorConfig{
				Type:    functionType,
				Sensors: ids,
			},
		},
	}
}

func TestFunctionSensor_GetValue(t *testing.T) {
	now := time.Now()
	inputs := sensorMap{
		"s1": sensorWithReading("s1", 30000, now),
		"s2": sensorWithReading("s2", 45000, now),
		"s3": sensorWithReading("s3", 40000, now),
	}

	tests := []struct {
		functionType string
		expected     float64
	}{
		{configuration.FunctionSum, 115000},
		{configuration.FunctionDifference, -55000},
		{configuration.FunctionDelta, 15000},
		{configuration.FunctionMinimum, 30000},
		{configuration.FunctionMaximum, 45000},
		{configuration.FunctionAverage, 115000.0 / 3},
	}
	for _, tt := range tests {
		t.Run(tt.functionType, func(t *testing.T) {
			// GIVEN
			sensor := newFunctionSensor(tt.functionType, "s1", "s2", "s3")
			sensor.BindRegistry(inputs)

			// WHEN
			value, err := sensor.GetValue()

			// THEN
			assert.NoError(t, err)
			assert.InDelta(t, tt.expected, value, 0.001)
		})
	}
}

func TestFunctionSensor_GetValue_SensorFails(t *testing.T) {
	staleTimeout := configuration.CurrentConfig.GetSensorStaleTimeout()

	tests := []struct {
		name     string
		inputs   sensorMap
		expected string
	}{
		{
			name:     "missing",
			inputs:   sensorMap{"s1": sensorWithReading("s1", 30000, time.Now())},
			expected: "sensor not found with id 's2'",
		},
		{
			name: "stale",
			inputs: sensorMap{
				"s1": sensorWithReading("s1", 30000, time.Now()),
				"s2": sensorWithReading("s2", 45000, time.Now().Add(-2*staleTimeout)),
			},
			expected: ErrSensorStale.Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// GIVEN
			sensor := newFunctionSensor(configuration.FunctionMaximum, "s1", "s2")
			sensor.BindRegistry(tt.inputs)

			// WHEN
			_, err := sensor.GetValue()

			// THEN: the maximum doesn't ignore the sensor that can't be read
			assert.ErrorContains(t, err, tt.expected)
		})
	}
}
