package configuration

import "time"

type SensorConfig struct {
	// ID is the unique identifier for this sensor
	ID string `json:"id"`

	// Can be any of the following:
	HwMon  *HwMonSensorConfig  `json:"hwMon,omitempty"`
	Nvidia *NvidiaSensorConfig `json:"nvidia,omitempty"`
	File   *FileSensorConfig   `json:"file,omitempty"`
	Cmd    *CmdSensorConfig    `json:"cmd,omitempty"`
	Disk   *DiskSensorConfig   `json:"disk,omitempty"`
}

type HwMonSensorConfig struct {
	// Platform is the platform of the sensor as printed by 'fan2go detect'
	Platform string `json:"platform"`
	// Index is the 1-based position of the sensor among the temperature inputs of its chip, set by fan2go when the
	// sensor is resolved. The config key was removed in 1.0.0 (use Channel); it is still decoded, so that the config
	// validation can reject it.
	Index int `json:"index"`
	// Channel is the hardware channel number of the sensor (e.g. temp3_input → channel 3)
	Channel int `json:"channel"`
	// TempInput is the sysfs path to the temperature input (set by fan2go, not configurable)
	TempInput string `json:"tempInput"`
}

type NvidiaSensorConfig struct {
	Device string `json:"device"` // e.g. "nvidia-10DE2489-0800"
	Index  int    `json:"index"`
	// Note: at least currently nvml only supports one temperature sensor per device
}

type FileSensorConfig struct {
	// Path is the sysfs path to the temperature input, content must be in milli-degrees
	Path string `json:"path"`
}

type CmdSensorConfig struct {
	// Exec is the command to execute
	Exec string `json:"exec"`
	// Args is a list of arguments to pass to the command
	Args []string `json:"args"`
	// Timeout is the maximum time the command may run (0 means DefaultCmdTimeout). Requires a unit.
	Timeout UnitDuration `json:"timeout,omitempty"`
}

// GetTimeout returns the configured timeout, or DefaultCmdTimeout if none is set.
func (c *CmdSensorConfig) GetTimeout() time.Duration {
	return cmdTimeoutOrDefault(c.Timeout)
}

// DefaultCmdTimeout is the timeout for cmd fan and sensor commands without a configured timeout.
const DefaultCmdTimeout = 2 * time.Second

func cmdTimeoutOrDefault(timeout UnitDuration) time.Duration {
	if timeout <= 0 {
		return DefaultCmdTimeout
	}
	return timeout.Duration()
}

type DiskSensorConfig struct {
	// Device is the path to the block device. Accepts stable paths like /dev/disk/by-id/...
	// as well as plain paths like /dev/sda or just "sda".
	Device string `json:"device"`
}
