package sensors

import (
	"fmt"
	"sync"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
)

type RegistryReader interface {
	GetSensor(id string) (Sensor, bool)
}

// FunctionSensor combines the last readings of other sensors, like a function curve combines the values of other
// curves.
type FunctionSensor struct {
	Config    configuration.SensorConfig `json:"config"`
	MovingAvg float64                    `json:"movingAvg"`

	ReadingTracker

	registry RegistryReader
	// clock is the time source for the staleness check of the readings (nil means util.RealClock)
	clock util.Clock
	mu    sync.Mutex
}

func (sensor *FunctionSensor) BindRegistry(registry RegistryReader) {
	sensor.registry = registry
}

// SetClock replaces the time source for the staleness check of the readings. Intended for tests.
func (sensor *FunctionSensor) SetClock(clock util.Clock) {
	sensor.clock = clock
}

func (sensor *FunctionSensor) GetId() string {
	return sensor.Config.ID
}

func (sensor *FunctionSensor) GetLabel() string {
	return "Function Sensor " + sensor.Config.ID
}

func (sensor *FunctionSensor) GetConfig() configuration.SensorConfig {
	return sensor.Config
}

// GetValue combines the last readings of the sensors of the function (see FreshReading). It doesn't read them
// itself: their sensor monitors do, so a slow sensor doesn't delay it. It fails if any of them is missing or stale,
// so a maximum over several disks never ignores one that can't be read. The sensor monitor marks the function sensor
// as stale then (see ReadingTracker.RecordStale).
func (sensor *FunctionSensor) GetValue() (float64, error) {
	if sensor.registry == nil {
		return 0, fmt.Errorf("sensor %s: no registry bound", sensor.GetId())
	}
	clock := sensor.clock
	if clock == nil {
		clock = util.RealClock
	}
	now := clock.Now()
	timeout := configuration.CurrentConfig.GetSensorStaleTimeout()

	var values []float64
	for _, id := range sensor.Config.Function.Sensors {
		input, exists := sensor.registry.GetSensor(id)
		if !exists || input == nil {
			return 0, fmt.Errorf("sensor %s: sensor not found with id '%s'", sensor.GetId(), id)
		}
		reading, err := FreshReading(input, now, timeout)
		if err != nil {
			return 0, fmt.Errorf("sensor %s: %w", sensor.GetId(), err)
		}
		values = append(values, reading.Value)
	}

	// unlike the function curve, the result isn't clamped: e.g. the difference of two temperatures can be negative
	switch sensor.Config.Function.Type {
	case configuration.FunctionSum:
		return util.Sum(values), nil
	case configuration.FunctionDifference:
		return util.Difference(values), nil
	case configuration.FunctionDelta:
		return util.Delta(values), nil
	case configuration.FunctionMinimum:
		return util.MinValOrElse(values, values[0]), nil
	case configuration.FunctionMaximum:
		return util.MaxValOrElse(values, values[0]), nil
	case configuration.FunctionAverage:
		return util.Avg(values), nil
	default:
		// unreachable after config validation
		return 0, fmt.Errorf("sensor %s: unknown function %q", sensor.GetId(), sensor.Config.Function.Type)
	}
}

func (sensor *FunctionSensor) GetMovingAvg() (avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	return sensor.MovingAvg
}

func (sensor *FunctionSensor) SetMovingAvg(avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	sensor.MovingAvg = avg
}
