package control_loop

import (
	"time"

	"github.com/stretchr/testify/assert"
	"testing"
)

func TestSimple(t *testing.T) {
	// GIVEN
	loop := NewDirectControlLoop()
	loop.Cycle(time.Time{}, 0)

	// WHEN
	newTarget := loop.Cycle(time.Time{}, 10)

	// THEN
	assert.Equal(t, 10.0, newTarget)

	// WHEN
	newTarget = loop.Cycle(time.Time{}, 10)

	// THEN
	assert.Equal(t, 10.0, newTarget)
}

// rampTicker returns a loop that ramps by 10 per second in both directions, and the times of its cycles, one second
// apart.
func rampTicker() (*DirectControlLoop, func() time.Time) {
	loop := NewDirectControlLoopWithOptions(DirectControlLoopOptions{RampUp: 10, RampDown: 10})
	now := time.Unix(0, 0)
	return loop, func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

func TestDirect_OutOfRangeTargetIsClamped(t *testing.T) {
	// GIVEN
	loop := NewDirectControlLoop()

	// WHEN
	first := loop.Cycle(time.Time{}, 300)
	second := loop.Cycle(time.Time{}, 300)

	// THEN the first cycle is clamped to [0..255] like all following cycles
	assert.Equal(t, 255.0, first)
	assert.Equal(t, 255.0, second)

	// GIVEN
	loop = NewDirectControlLoop()

	// WHEN
	first = loop.Cycle(time.Time{}, -10)
	second = loop.Cycle(time.Time{}, -10)

	// THEN
	assert.Equal(t, 0.0, first)
	assert.Equal(t, 0.0, second)
}

func TestDirect_Ramp_OutOfRangeTargetDoesNotShiftTheRampBase(t *testing.T) {
	// GIVEN
	loop, next := rampTicker()

	// WHEN the first targets are out of range, and then the target drops
	assert.Equal(t, 255.0, loop.Cycle(next(), 300))
	assert.Equal(t, 255.0, loop.Cycle(next(), 400))
	output := loop.Cycle(next(), 0)

	// THEN the ramp continues from the applied (clamped) value, not from the out-of-range target
	assert.Equal(t, 245.0, output)
}

func TestDirect_Preset_WithoutOptions(t *testing.T) {
	// GIVEN
	loop := NewDirectControlLoop()
	loop.Cycle(time.Time{}, 100)

	// WHEN
	loop.Preset(255)

	// THEN
	assert.Equal(t, 100.0, loop.Cycle(time.Time{}, 100))
}

func TestDirect_PresetIsClamped(t *testing.T) {
	// GIVEN
	loop, next := rampTicker()

	// WHEN
	loop.Preset(300)

	// THEN
	assert.Equal(t, 255.0, loop.Cycle(next(), 0))
	assert.Equal(t, 245.0, loop.Cycle(next(), 0))
}
