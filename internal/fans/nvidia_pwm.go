package fans

// NVML sets and reports the speed of an nvidia fan in percent (0..100). fan2go uses the PWM range 0..255 for every
// fan type, so the nvidia fan converts at the NVML calls (see NvidiaFan.SetPwm and NvidiaFan.GetPwm), like hwmon
// drivers for percent hardware do (e.g. corsair-cpro, nzxt-smart2).

// NvidiaPwmToPercent converts a PWM value (0..255) to the NVML fan speed in percent, rounding up: 0 stays 0, every
// other value is at least 1 %, and 255 is 100 %. Rounding up never sets a fan slower than the PWM value asks for.
// Every percent value is reachable (e.g. 1 -> 1 %, 3 -> 2 %, 128 -> 51 %, 254 -> 100 %).
func NvidiaPwmToPercent(pwm int) int {
	pwm = min(max(pwm, MinPwmValue), MaxPwmValue)
	return (pwm*100 + MaxPwmValue - 1) / MaxPwmValue
}

// NvidiaPercentToPwm converts an NVML fan speed in percent (0..100) to a PWM value (0..255), rounding down. The
// result is the highest PWM value that NvidiaPwmToPercent converts back to the same percent value, so
// NvidiaPwmToPercent(NvidiaPercentToPwm(p)) == p for every p in 0..100 (e.g. 1 % -> 2, 50 % -> 127, 100 % -> 255).
func NvidiaPercentToPwm(percent int) int {
	percent = min(max(percent, 0), 100)
	return percent * MaxPwmValue / 100
}
