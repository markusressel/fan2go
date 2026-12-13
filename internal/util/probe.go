package util

import (
	"sync"
	"time"
)

// DefaultProbeAttempts is the number of times ProbeCache.Get runs a failing probe before it gives up.
const DefaultProbeAttempts = 3

// ProbeCache caches the outcome of a probe that only needs to succeed once, e.g. whether a sysfs file can be read.
//
// Get runs the probe up to Attempts times (DefaultProbeAttempts if 0), with Delay between the attempts, until it
// succeeds. A success is cached for the lifetime of the cache. A failure isn't cached: the next Get probes again, so
// a transient error doesn't decide the outcome for good.
//
// The zero value is ready to use. It is safe for concurrent use; concurrent calls of Get don't probe in parallel.
type ProbeCache struct {
	Attempts int
	Delay    time.Duration

	mu        sync.Mutex
	succeeded bool
}

// Get returns true if the probe succeeded before, or succeeds now.
// probe must not call Get of the same ProbeCache.
func (c *ProbeCache) Get(probe func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.succeeded {
		return true
	}
	attempts := c.Attempts
	if attempts <= 0 {
		attempts = DefaultProbeAttempts
	}
	for i := 0; i < attempts; i++ {
		if i > 0 && c.Delay > 0 {
			time.Sleep(c.Delay)
		}
		if probe() {
			c.succeeded = true
			return true
		}
	}
	return false
}
