package sensor

import (
	"fmt"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/pterm/pterm"
	"github.com/spf13/cobra"
)

var sensorId string

var Command = &cobra.Command{
	Use:   "sensor",
	Short: "Print the current value of a sensor",
	Long: `Reads the sensor given with --id once and prints its value in degrees Celsius, e.g. "46.0 °C" (the raw value
in millidegrees divided by 1000). This is a single reading, not the moving average the curves use.`,
	TraverseChildren: true,
	Args:             cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		pterm.DisableOutput()

		sensor, err := getSensor(sensorId)
		if err != nil {
			return err
		}

		value, err := sensor.GetValue()
		if err != nil {
			return err
		}
		// sensor values are in millidegrees Celsius, like everywhere in fan2go
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%.1f °C\n", value/1000)
		return err
	},
}

func init() {
	Command.PersistentFlags().StringVarP(
		&sensorId,
		"id", "i",
		"",
		"Sensor ID as specified in the config",
	)
	_ = Command.MarkPersistentFlagRequired("id")
}

func getSensor(id string) (sensors.Sensor, error) {
	_, err := configuration.LoadAndValidateConfigFile()
	if err != nil {
		return nil, err
	}

	return newSensor(hwmon.GetChips(), id)
}

func newSensor(controllers []*hwmon.HwMonController, id string) (sensors.Sensor, error) {
	availableSensorIds := []string{}
	for _, config := range configuration.CurrentConfig.Sensors {
		availableSensorIds = append(availableSensorIds, config.ID)
		if config.ID == id {
			if config.HwMon != nil {
				if err := resolveHwmonSensorConfig(controllers, &config); err != nil {
					return nil, err
				}
			}

			sensor, err := sensors.NewSensor(config)
			if err != nil {
				return nil, err
			}
			if config.Function != nil {
				if err := readFunctionSensors(controllers, sensor, config.Function.Sensors); err != nil {
					return nil, err
				}
			}

			return sensor, nil
		}
	}

	return nil, fmt.Errorf("no sensor with id found: %s, options: %s", id, availableSensorIds)
}

// readFunctionSensors reads the sensors of a function sensor once and binds them to it, so it can combine their
// readings (in the daemon, the sensor monitors read them).
func readFunctionSensors(controllers []*hwmon.HwMonController, sensor sensors.Sensor, ids []string) error {
	reg := registry.NewRegistry()
	var inputs []sensors.Sensor
	var values []float64
	for _, id := range ids {
		input, err := newSensor(controllers, id)
		if err != nil {
			return err
		}
		value, err := input.GetValue()
		if err != nil {
			return err
		}
		inputs = append(inputs, input)
		values = append(values, value)
	}
	// only now, with the same time: reading many slow sensors one after the other can take longer than
	// sensorStaleTimeout, and the first ones would be stale
	now := util.RealClock.Now()
	for i, input := range inputs {
		input.RecordReading(sensors.Reading{Value: values[i], Time: now})
		reg.RegisterSensor(input)
	}
	reg.RegisterSensor(sensor)
	return nil
}

// resolveHwmonSensorConfig fills in the sysfs temp input of a hwmon sensor
// config, matching it by channel exactly like the daemon does
// (see hwmon.UpdateSensorConfigFromHwMonControllers).
func resolveHwmonSensorConfig(controllers []*hwmon.HwMonController, config *configuration.SensorConfig) error {
	if err := hwmon.UpdateSensorConfigFromHwMonControllers(controllers, config); err != nil {
		return fmt.Errorf("unable to find hwmon sensor %s: %w", config.ID, err)
	}
	if len(config.HwMon.TempInput) <= 0 {
		return fmt.Errorf("unable to find temp input for sensor %s", config.ID)
	}
	return nil
}
