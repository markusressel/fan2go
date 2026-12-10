package sensors

import (
	"errors"
	"sync"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
)

// ErrHwmonDeviceNotFound is returned by HwmonSensor.GetValue while the hwmon device of the sensor hasn't been found
// (see HwmonSensor.Resolve)
var ErrHwmonDeviceNotFound = errors.New("the hwmon device of the sensor hasn't been found (yet)")

type HwmonSensor struct {
	Label     string                     `json:"label"`
	Index     int                        `json:"index"`
	Channel   int                        `json:"channel"`
	Input     string                     `json:"input"`
	Max       int                        `json:"max"`
	Min       int                        `json:"min"`
	Config    configuration.SensorConfig `json:"configuration"`
	MovingAvg float64                    `json:"movingAvg"`

	ReadingTracker

	mu sync.Mutex
}

func (sensor *HwmonSensor) GetId() string {
	return sensor.Config.ID
}

func (sensor *HwmonSensor) GetLabel() string {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	return sensor.Label
}

func (sensor *HwmonSensor) GetConfig() configuration.SensorConfig {
	return sensor.Config
}

func (sensor *HwmonSensor) GetValue() (result float64, err error) {
	sensor.mu.Lock()
	input := sensor.Input
	sensor.mu.Unlock()
	if input == "" {
		return 0, ErrHwmonDeviceNotFound
	}
	integer, err := util.ReadIntFromFile(input)
	if err != nil {
		return 0, err
	}
	result = float64(integer)
	return result, err
}

func (sensor *HwmonSensor) GetMovingAvg() (avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	return sensor.MovingAvg
}

func (sensor *HwmonSensor) SetMovingAvg(avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	sensor.MovingAvg = avg
}

// IsResolved returns whether the hwmon device of the sensor was found, i.e. the sensor has an input to read
func (sensor *HwmonSensor) IsResolved() bool {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	return sensor.Input != ""
}

// Resolve sets the input of the sensor, and its label, index, channel, min and max as detected, to those of found.
// Used for a sensor whose hwmon device wasn't found when the sensor was created, once the device appeared.
func (sensor *HwmonSensor) Resolve(found *HwmonSensor) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	sensor.Label = found.Label
	sensor.Index = found.Index
	sensor.Channel = found.Channel
	sensor.Input = found.Input
	sensor.Min = found.Min
	sensor.Max = found.Max
}
