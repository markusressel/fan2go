package fans

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNvidiaPwmToPercent(t *testing.T) {
	for pwm, want := range map[int]int{-1: 0, 0: 0, 1: 1, 2: 1, 3: 2, 127: 50, 128: 51, 254: 100, 255: 100, 300: 100} {
		assert.Equal(t, want, NvidiaPwmToPercent(pwm), "pwm %d", pwm)
	}
}

func TestNvidiaPwmToPercent_OnlyZeroStopsAndEveryPercentIsReachable(t *testing.T) {
	reached := map[int]bool{}
	previous := 0
	for pwm := MinPwmValue; pwm <= MaxPwmValue; pwm++ {
		percent := NvidiaPwmToPercent(pwm)
		if pwm > 0 {
			assert.GreaterOrEqual(t, percent, 1, "pwm %d", pwm)
		}
		assert.GreaterOrEqual(t, percent, previous, "pwm %d", pwm)
		// rounded up: never slower than the PWM value asks for
		assert.GreaterOrEqual(t, float64(percent), float64(pwm)*100/255, "pwm %d", pwm)
		previous = percent
		reached[percent] = true
	}
	assert.Len(t, reached, 101)
}

func TestNvidiaPercentToPwm(t *testing.T) {
	for percent, want := range map[int]int{-1: 0, 0: 0, 1: 2, 30: 76, 50: 127, 99: 252, 100: 255, 120: 255} {
		assert.Equal(t, want, NvidiaPercentToPwm(percent), "percent %d", percent)
	}
	for percent := 0; percent <= 100; percent++ {
		assert.Equal(t, percent, NvidiaPwmToPercent(NvidiaPercentToPwm(percent)), "percent %d", percent)
	}
}
