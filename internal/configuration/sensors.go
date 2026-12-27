package configuration

import "time"

type SensorConfig struct {
	// ID is the unique identifier for this sensor
	ID string `json:"id"`

	// Can be any of the following:
	HwMon    *HwMonSensorConfig    `json:"hwMon,omitempty"`
	Nvidia   *NvidiaSensorConfig   `json:"nvidia,omitempty"`
	File     *FileSensorConfig     `json:"file,omitempty"`
	Cmd      *CmdSensorConfig      `json:"cmd,omitempty"`
	Disk     *DiskSensorConfig     `json:"disk,omitempty"`
	Function *FunctionSensorConfig `json:"function,omitempty"`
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
	// RunAsRoot runs the command as root instead of the CmdUser
	RunAsRoot bool `json:"runAsRoot,omitempty"`
}

// RunAs returns the user the command runs as, see CmdRunAs.
func (c *CmdSensorConfig) RunAs() string {
	return CmdRunAs(c.RunAsRoot)
}

// DefaultCmdUser is the user that commands of cmd fans and sensors run as by default. The fan2go packages create it.
const DefaultCmdUser = "fan2go"

// CmdRunAs returns the user that a command runs as, for util.SafeCmdExecution: "" (the user fan2go runs as, root
// under the systemd unit) with runAsRoot, else the CmdUser of the current config. An empty CmdUser, e.g. when no
// config could be loaded and fan2go hands back fans with saved commands, means DefaultCmdUser, never root.
func CmdRunAs(runAsRoot bool) string {
	if runAsRoot {
		return ""
	}
	if CurrentConfig.CmdUser == "" {
		return DefaultCmdUser
	}
	return CurrentConfig.CmdUser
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

type FunctionSensorConfig struct {
	// Type is the type of function to use, can be one of the following:
	// sum, difference, average, delta, minimum, maximum
	Type string `json:"type"`
	// Sensors is a list of other sensor ids to use as input for the defined function type
	Sensors []string `json:"sensors"`
}
