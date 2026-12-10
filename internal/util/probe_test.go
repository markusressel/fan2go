package util

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProbeCache_CachesSuccess(t *testing.T) {
	var c ProbeCache
	calls := 0
	probe := func() bool { calls++; return true }

	assert.True(t, c.Get(probe))
	assert.True(t, c.Get(probe))
	assert.Equal(t, 1, calls)
}

func TestProbeCache_RetriesWithinOneGet(t *testing.T) {
	var c ProbeCache
	calls := 0
	probe := func() bool { calls++; return calls == DefaultProbeAttempts }

	assert.True(t, c.Get(probe))
	assert.True(t, c.Get(probe))
	assert.Equal(t, DefaultProbeAttempts, calls)
}

func TestProbeCache_DoesNotCacheFailure(t *testing.T) {
	c := ProbeCache{Attempts: 2}
	calls := 0
	readable := false
	probe := func() bool { calls++; return readable }

	assert.False(t, c.Get(probe))
	assert.Equal(t, 2, calls)
	assert.False(t, c.Get(probe))
	assert.Equal(t, 4, calls)

	readable = true
	assert.True(t, c.Get(probe))
	assert.True(t, c.Get(probe))
	assert.Equal(t, 5, calls)
}

func TestProbeCache_Concurrent(t *testing.T) {
	var c ProbeCache
	var calls atomic.Int32
	probe := func() bool { calls.Add(1); return true }

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.True(t, c.Get(probe))
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), calls.Load())
}
