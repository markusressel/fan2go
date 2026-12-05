package control_loop

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

var nonFiniteValues = map[string]float64{"NaN": math.NaN(), "+Inf": math.Inf(1), "-Inf": math.Inf(-1)}

// directLoopOptions are the default direct control algorithm (timeConstant 2s, deadband 1%), and a pass-through.
var directLoopOptions = map[string]DirectControlLoopOptions{
	"default":     {TimeConstant: 2 * time.Second, Deadband: 2.55},
	"passthrough": {},
}

// A non-finite target returns 255, on the first cycle and later ones.
func TestDirect_NonFiniteTarget_Returns255(t *testing.T) {
	for name, value := range nonFiniteValues {
		for optionsName, options := range directLoopOptions {
			now := time.Unix(1000, 0)

			loop := NewDirectControlLoopWithOptions(options)
			assert.Equal(t, 255.0, loop.Cycle(now, value), "%s/%s: first cycle", name, optionsName)

			loop = NewDirectControlLoopWithOptions(options)
			loop.Cycle(now, 50)
			assert.Equal(t, 255.0, loop.Cycle(now.Add(time.Second), value), "%s/%s: later cycle", name, optionsName)
		}
	}
}

// After a NaN target, the loop follows a valid target again. Before, NaN entered the filter state, and the
// deadband treated every step as within the band: the output froze at its last value forever.
func TestDirect_AfterNaNTarget_FollowsTheTargetAgain(t *testing.T) {
	for optionsName, options := range directLoopOptions {
		for _, target := range []float64{255, 30} {
			now := time.Unix(1000, 0)
			loop := NewDirectControlLoopWithOptions(options)
			loop.Cycle(now, 50)
			now = now.Add(time.Second)
			loop.Cycle(now, math.NaN())

			var out float64
			for i := 0; i < 100; i++ {
				now = now.Add(300 * time.Millisecond)
				out = loop.Cycle(now, target)
				assert.False(t, math.IsNaN(out), "%s: cycle %d", optionsName, i)
			}
			// within the deadband of the default options
			assert.InDelta(t, target, out, 2.55, "%s", optionsName)
		}
	}
}

// Preset with a non-finite value (the speed of the fan is unknown) continues from 255.
func TestDirect_PresetNonFinite_ContinuesFrom255(t *testing.T) {
	for name, value := range nonFiniteValues {
		now := time.Unix(1000, 0)
		loop := NewDirectControlLoopWithOptions(DirectControlLoopOptions{TimeConstant: 2 * time.Second})
		loop.Cycle(now, 50)
		loop.Preset(value)
		assert.Equal(t, 255.0, loop.Cycle(now.Add(time.Second), 50), name)
	}
}

// A non-finite internal state (unreachable through Cycle and Preset) returns 255 and starts over from there,
// instead of freezing the output: a NaN step counts as within the deadband.
func TestDirect_NonFiniteState_Returns255AndRecovers(t *testing.T) {
	for name, value := range nonFiniteValues {
		for _, field := range []string{"filtered", "lastOutput"} {
			now := time.Unix(1000, 0)
			loop := NewDirectControlLoopWithOptions(directLoopOptions["default"])
			loop.Cycle(now, 50)
			if field == "filtered" {
				loop.filtered = value
			} else if !math.IsNaN(value) {
				// a NaN lastOutput means "first cycle", which applies the target
				loop.lastOutput = value
			} else {
				continue
			}

			now = now.Add(time.Second)
			assert.Equal(t, 255.0, loop.Cycle(now, 30), "%s %s", field, name)

			var out float64
			for i := 0; i < 100; i++ {
				now = now.Add(300 * time.Millisecond)
				out = loop.Cycle(now, 30)
			}
			assert.InDelta(t, 30.0, out, 2.55, "%s %s", field, name)
		}
	}
}

func TestPidControlLoop_NonFiniteTarget_Returns255(t *testing.T) {
	for name, value := range nonFiniteValues {
		loop, clock := newDefaultPidLoopWithFakeClock()
		assert.Equal(t, 255.0, cycle(loop, clock, value), "%s: first cycle", name)

		loop, clock = newDefaultPidLoopWithFakeClock()
		cycle(loop, clock, 50)
		assert.Equal(t, 255.0, cycle(loop, clock, value), "%s: later cycle", name)
	}
}

// After a non-finite target, the PID loop continues from 255 towards a valid target, its state is not broken.
func TestPidControlLoop_AfterNonFiniteTarget_FollowsTheTargetAgain(t *testing.T) {
	for name, value := range nonFiniteValues {
		loop, clock := newDefaultPidLoopWithFakeClock()
		cycle(loop, clock, 50)
		cycle(loop, clock, value)

		var out float64
		for i := 0; i < 500; i++ {
			out = cycle(loop, clock, 50)
			assert.False(t, math.IsNaN(out), "%s: cycle %d", name, i)
		}
		assert.InDelta(t, 50.0, out, 1, name)
	}
}

// A preset with a non-finite value continues from 255 and doesn't break the state of the PID loop.
func TestPidControlLoop_PresetNonFinite_ContinuesFrom255(t *testing.T) {
	for name, value := range nonFiniteValues {
		loop, clock := newDefaultPidLoopWithFakeClock()
		cycle(loop, clock, 50)
		loop.Preset(value)
		assert.Equal(t, 255.0, cycle(loop, clock, 50), name)
		out := cycle(loop, clock, 50)
		assert.False(t, math.IsNaN(out), name)
		assert.Less(t, out, 255.0, name)
	}
}

// A broken state of the PID loop (here: NaN gains, which the config validation rejects) returns 255.
func TestPidControlLoop_NonFiniteResult_Returns255(t *testing.T) {
	clock := &fakeNow{now: time.Unix(1000, 0)}
	loop := NewPidControlLoop(math.NaN(), 0.4, 0.01, pidTestTick)
	cycle(loop, clock, 50)
	for i := 0; i < 3; i++ {
		assert.Equal(t, 255.0, cycle(loop, clock, 50), "cycle %d", i)
	}
}
