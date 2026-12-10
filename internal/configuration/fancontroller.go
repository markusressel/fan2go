package configuration

import "time"

type FanControllerConfig struct {
	// Time to wait between a set-pwm and get-pwm call. Used to give hardware time to
	// respond to the set-pwm command. Can also be set/overridden on a per-fan basis.
	PwmSetDelay time.Duration `json:"pwmSetDelay"`
	// Time interval between each fan speed update cycle.
	AdjustmentTickRate time.Duration `json:"adjustmentTickRate"`
	// SensorWaitTimeout is the longest time a fan controller waits after its startup for its curve to give a valid
	// value (e.g. for a sensor whose device appears late during boot) before it takes control of the fan. 0 disables
	// the wait: the fan's onSensorFailure action applies right away then.
	SensorWaitTimeout time.Duration `json:"sensorWaitTimeout"`
}
