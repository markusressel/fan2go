package sensors

import (
	"fmt"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/util"
	"sync"
)

type CmdSensor struct {
	Name      string                     `json:"name"`
	Config    configuration.SensorConfig `json:"config"`
	MovingAvg float64                    `json:"movingAvg"`

	ReadingTracker

	mu sync.Mutex
}

func (sensor *CmdSensor) GetId() string {
	return sensor.Config.ID
}

func (sensor *CmdSensor) GetLabel() string {
	return "CMD Sensor " + sensor.Config.ID
}

func (sensor *CmdSensor) GetConfig() configuration.SensorConfig {
	return sensor.Config
}

func (sensor *CmdSensor) GetValue() (float64, error) {
	exec := sensor.Config.Cmd.Exec
	args := sensor.Config.Cmd.Args
	result, err := util.SafeCmdExecution(exec, args, sensor.Config.Cmd.GetTimeout(), sensor.Config.Cmd.RunAs())
	if err != nil {
		return 0, fmt.Errorf("sensor %s: %s", sensor.GetId(), err.Error())
	}

	// rejects "NaN" and "Inf" too: a non-finite value is a failed reading, not a temperature
	temp, err := util.ParseFiniteFloat(result)
	if err != nil {
		return 0, fmt.Errorf("sensor %s: unable to read a number from the output of %s: %w", sensor.GetId(), exec, err)
	}

	return temp, nil
}

func (sensor *CmdSensor) GetMovingAvg() (avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	return sensor.MovingAvg
}

func (sensor *CmdSensor) SetMovingAvg(avg float64) {
	sensor.mu.Lock()
	defer sensor.mu.Unlock()
	sensor.MovingAvg = avg
}
