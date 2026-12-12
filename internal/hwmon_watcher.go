package internal

import (
	"context"
	"strings"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

const (
	// missingHwmonFirstCheckDelay is the time until the first rescan for hwmon devices that weren't found. Drivers that
	// are still initializing during boot (e.g. amdgpu) usually register their hwmon device a few seconds later.
	missingHwmonFirstCheckDelay = 2 * time.Second
	// missingHwmonMaxCheckInterval is the longest interval between two rescans: the interval doubles after each rescan
	// that didn't find any of the missing devices, up to this value.
	missingHwmonMaxCheckInterval = time.Minute
)

// watchMissingHwmonDevices rescans the hwmon chips while the hwmon device of a sensor or fan of reg wasn't found
// (see Registry.AddMissingHwmonSensor and Registry.AddMissingHwmonFan):
//   - A sensor whose device appeared is resolved in place (sensors.HwmonSensor.Resolve): its sensor monitor reads it
//     from then on, no reload is needed.
//   - A fan whose device appeared needs a new fan controller: the watcher requests a reload of the config, which
//     creates it, and returns.
//
// If reloadChan is nil, the fans aren't watched: the last reload failed (see runOrchestrator), and requesting it
// again would fail the same way.
//
// It returns when ctx is done, when it requested the reload, or when nothing is missing (anymore).
func watchMissingHwmonDevices(ctx context.Context, reg *registry.Registry, reloadChan chan<- struct{}, clock util.Clock) {
	missingSensors := reg.MissingHwmonSensors()
	missingFans := reg.MissingHwmonFans()
	if reloadChan == nil && len(missingFans) > 0 {
		ui.Warning("Not waiting for the hwmon device of %s: the last reload failed. Its fan controller is created by "+
			"the next reload that succeeds.", strings.Join(hwmonIds(nil, missingFans), ", "))
		missingFans = nil
	}
	if len(missingSensors) == 0 && len(missingFans) == 0 {
		return
	}
	ui.Info("Waiting for the hwmon device of %s to appear: checking after %s, then less often, at least every %s",
		strings.Join(hwmonIds(missingSensors, missingFans), ", "), missingHwmonFirstCheckDelay,
		missingHwmonMaxCheckInterval)

	interval := missingHwmonFirstCheckDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-clock.After(interval):
		}

		controllers := getHwmonChips()
		missingSensors = resolveAppearedSensors(reg, controllers, missingSensors)
		if appeared := appearedFanIds(controllers, missingFans); len(appeared) > 0 {
			ui.Info("The hwmon device of fan %s appeared, reloading the configuration to control it",
				strings.Join(appeared, ", "))
			select {
			case reloadChan <- struct{}{}:
			default:
				// a reload is already requested
			}
			return
		}
		if len(missingSensors) == 0 && len(missingFans) == 0 {
			return
		}
		interval = min(2*interval, missingHwmonMaxCheckInterval)
	}
}

// resolveAppearedSensors resolves each sensor of missing whose hwmon device is one of controllers now (see
// sensors.HwmonSensor.Resolve), and returns the configs of the sensors that are still missing
func resolveAppearedSensors(reg *registry.Registry, controllers []*hwmon.HwMonController, missing []configuration.SensorConfig) []configuration.SensorConfig {
	var stillMissing []configuration.SensorConfig
	for _, config := range missing {
		found, err := hwmon.FindSensorForConfig(controllers, &config)
		if err != nil {
			stillMissing = append(stillMissing, config)
			continue
		}
		sensor, ok := reg.GetSensor(config.ID)
		hwmonSensor, isHwmon := sensor.(*sensors.HwmonSensor)
		if !ok || !isHwmon {
			// not created (e.g. a config error): nothing to resolve
			continue
		}
		hwmonSensor.Resolve(found)
		ui.Info("Sensor %s: its hwmon device appeared, reading %s from now on", config.ID, found.Input)
	}
	return stillMissing
}

// appearedFanIds returns the ids of the fans of missing whose hwmon device is one of controllers now
func appearedFanIds(controllers []*hwmon.HwMonController, missing []configuration.FanConfig) []string {
	var ids []string
	for _, config := range missing {
		if err := hwmon.UpdateFanConfigFromHwMonControllers(controllers, &config); err == nil {
			ids = append(ids, config.ID)
		}
	}
	return ids
}

// hwmonIds returns the ids of the given sensors and fans, for log messages
func hwmonIds(sensorConfigs []configuration.SensorConfig, fanConfigs []configuration.FanConfig) []string {
	var ids []string
	for _, config := range sensorConfigs {
		ids = append(ids, "sensor "+config.ID)
	}
	for _, config := range fanConfigs {
		ids = append(ids, "fan "+config.ID)
	}
	return ids
}
