package registry

import (
	"sync"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/qdm12/reprint"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/warnings"
)

// FanController is the part of a fan controller (controller.FanController) the registry provides,
// so the registry doesn't depend on the controller package.
type FanController interface {
	GetFanId() string
	// GetStatus returns the current state of the controller, safe to call while it is running
	GetStatus() status.Status
	// GetTargetPwm returns the PWM value the controller last chose for its fan (before the pwmMap), and false while
	// it doesn't control the fan. Safe to call while it is running.
	GetTargetPwm() (int, bool)
}

type Registry struct {
	fans    cmap.ConcurrentMap[string, fans.Fan]
	sensors cmap.ConcurrentMap[string, sensors.Sensor]
	curves  cmap.ConcurrentMap[string, curves.SpeedCurve]
	// fan controllers by the id of the fan they control
	fanControllers cmap.ConcurrentMap[string, FanController]
	// warnings of the fans, sensors and curves of this registry
	warnings *warnings.Store

	// configs of the hwmon sensors and fans that were skipped because their hwmon device wasn't found (yet)
	missingMu           sync.Mutex
	missingHwmonSensors []configuration.SensorConfig
	missingHwmonFans    []configuration.FanConfig
}

func NewRegistry() *Registry {
	return &Registry{
		fans:    cmap.New[fans.Fan](),
		sensors: cmap.New[sensors.Sensor](),
		curves:  cmap.New[curves.SpeedCurve](),

		fanControllers: cmap.New[FanController](),
		warnings:       warnings.NewStore(),
	}
}

// Warnings returns the warnings of the fans, sensors and curves of this registry. A new registry (e.g. after a
// config reload) starts without warnings.
func (r *Registry) Warnings() *warnings.Store {
	return r.warnings
}

// Fans
func (r *Registry) RegisterFan(fan fans.Fan) {
	r.fans.Set(fan.GetId(), fan)
}

func (r *Registry) GetFan(id string) (fans.Fan, bool) {
	return r.fans.Get(id)
}

func (r *Registry) SnapshotFans() map[string]fans.Fan {
	if r.fans.IsEmpty() {
		return map[string]fans.Fan{}
	}
	return reprint.This(r.fans.Items()).(map[string]fans.Fan)
}

// Fans returns all fans by id. Unlike SnapshotFans, the fans are not copied: callers read them through their
// methods (or MarshalJSON), which take the lock of the fan.
func (r *Registry) Fans() map[string]fans.Fan {
	return items(r.fans)
}

// Sensors
func (r *Registry) RegisterSensor(sensor sensors.Sensor) {
	if binder, ok := sensor.(interface{ BindRegistry(sensors.RegistryReader) }); ok {
		binder.BindRegistry(r)
	}
	r.sensors.Set(sensor.GetId(), sensor)
}

func (r *Registry) GetSensor(id string) (sensors.Sensor, bool) {
	return r.sensors.Get(id)
}

func (r *Registry) SnapshotSensors() map[string]sensors.Sensor {
	if r.sensors.IsEmpty() {
		return map[string]sensors.Sensor{}
	}
	return reprint.This(r.sensors.Items()).(map[string]sensors.Sensor)
}

// Sensors returns all sensors by id, without copying them (see Fans).
func (r *Registry) Sensors() map[string]sensors.Sensor {
	return items(r.sensors)
}

// Curves
func (r *Registry) RegisterCurve(curve curves.SpeedCurve) {
	if binder, ok := curve.(interface{ BindRegistry(curves.RegistryReader) }); ok {
		binder.BindRegistry(r)
	}
	r.curves.Set(curve.GetId(), curve)
}

func (r *Registry) GetCurve(id string) (curves.SpeedCurve, bool) {
	return r.curves.Get(id)
}

func (r *Registry) SnapshotCurves() map[string]curves.SpeedCurve {
	if r.curves.IsEmpty() {
		return map[string]curves.SpeedCurve{}
	}
	return reprint.This(r.curves.Items()).(map[string]curves.SpeedCurve)
}

// Curves returns all curves by id, without copying them (see Fans).
func (r *Registry) Curves() map[string]curves.SpeedCurve {
	return items(r.curves)
}

// items returns the entries of m as a map. Unlike ConcurrentMap.Items, it doesn't start a goroutine per shard.
func items[V any](m cmap.ConcurrentMap[string, V]) map[string]V {
	result := make(map[string]V, m.Count())
	m.IterCb(func(key string, value V) {
		result[key] = value
	})
	return result
}

// Fan controllers
func (r *Registry) RegisterFanController(fanController FanController) {
	r.fanControllers.Set(fanController.GetFanId(), fanController)
}

// GetFanController returns the controller of the fan with the given id.
func (r *Registry) GetFanController(fanId string) (FanController, bool) {
	return r.fanControllers.Get(fanId)
}

// SnapshotFanControllers returns all fan controllers by the id of the fan they control.
func (r *Registry) SnapshotFanControllers() map[string]FanController {
	return items(r.fanControllers)
}

// Missing hwmon devices

// AddMissingHwmonSensor records a sensor that was skipped because no hwmon sensor matched its config. The config is
// copied, so lookups on the recorded config don't change the given one.
func (r *Registry) AddMissingHwmonSensor(config configuration.SensorConfig) {
	r.missingMu.Lock()
	defer r.missingMu.Unlock()
	r.missingHwmonSensors = append(r.missingHwmonSensors, copySensorConfig(config))
}

// AddMissingHwmonFan records a fan that was skipped because no hwmon fan matched its config. The config is copied,
// so lookups on the recorded config don't change the given one.
func (r *Registry) AddMissingHwmonFan(config configuration.FanConfig) {
	r.missingMu.Lock()
	defer r.missingMu.Unlock()
	r.missingHwmonFans = append(r.missingHwmonFans, copyFanConfig(config))
}

// MissingHwmonSensors returns copies of the configs of the sensors that were skipped because no hwmon sensor
// matched them (see AddMissingHwmonSensor).
func (r *Registry) MissingHwmonSensors() []configuration.SensorConfig {
	r.missingMu.Lock()
	defer r.missingMu.Unlock()
	result := make([]configuration.SensorConfig, 0, len(r.missingHwmonSensors))
	for _, config := range r.missingHwmonSensors {
		result = append(result, copySensorConfig(config))
	}
	return result
}

// MissingHwmonFans returns copies of the configs of the fans that were skipped because no hwmon fan matched them
// (see AddMissingHwmonFan).
func (r *Registry) MissingHwmonFans() []configuration.FanConfig {
	r.missingMu.Lock()
	defer r.missingMu.Unlock()
	result := make([]configuration.FanConfig, 0, len(r.missingHwmonFans))
	for _, config := range r.missingHwmonFans {
		result = append(result, copyFanConfig(config))
	}
	return result
}

// copySensorConfig copies config deep enough that a hwmon lookup on the copy doesn't change config
func copySensorConfig(config configuration.SensorConfig) configuration.SensorConfig {
	if config.HwMon != nil {
		hwMon := *config.HwMon
		config.HwMon = &hwMon
	}
	return config
}

// copyFanConfig copies config deep enough that a hwmon lookup on the copy doesn't change config
func copyFanConfig(config configuration.FanConfig) configuration.FanConfig {
	if config.HwMon != nil {
		hwMon := *config.HwMon
		config.HwMon = &hwMon
	}
	return config
}
