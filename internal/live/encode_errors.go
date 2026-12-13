package live

import (
	"fmt"
	"sync"
	"time"

	"github.com/markusressel/fan2go/internal/ui"
)

// encodeErrorLogInterval is the minimum time between two log messages about the same part of the events that can't be
// encoded.
const encodeErrorLogInterval = 5 * time.Minute

// encodeErrors logs the errors of encoding the events, for the whole process: the hubs are created again on every
// config reload, a reload must not log the same error again right away.
var encodeErrors = newEncodeErrorLog(encodeErrorLogInterval)

// encodeErrorLog limits the log messages about events that can't be encoded: an event type that fails every cycle
// must not flood the log. Errors are tracked by what failed (e.g. "values event", "fan event of fan cpu"): it logs
// the first error, then at most one message every interval with the number of errors in between, and a message once
// it can be encoded again. Every error is counted in the metrics (Stats.EncodeErrors).
//
// The events only contain numbers, strings and times, and the values are sanitized (finite), so this is a safety
// net: without it, an error would silently stop the values events of all clients, or answer every new stream with a
// 500.
type encodeErrorLog struct {
	interval time.Duration

	mu sync.Mutex
	// failing are the parts whose last encoding failed
	failing map[string]*encodeErrorState
}

type encodeErrorState struct {
	lastLogged time.Time
	// suppressed is the number of errors since the last message
	suppressed uint64
}

func newEncodeErrorLog(interval time.Duration) *encodeErrorLog {
	return &encodeErrorLog{interval: interval, failing: map[string]*encodeErrorState{}}
}

// failed counts an error of encoding what at now, and logs it unless it is suppressed.
func (l *encodeErrorLog) failed(now time.Time, what string, err error) {
	stats.encodeErrors.Add(1)
	if message := l.recordFailure(now, what, err); message != "" {
		ui.Error("%s", message)
	}
}

// succeeded records that what was encoded, and logs that it works again if it failed before.
func (l *encodeErrorLog) succeeded(what string) {
	if message := l.recordSuccess(what); message != "" {
		ui.Info("%s", message)
	}
}

// recordFailure returns the message to log for an error, "" if it is suppressed.
func (l *encodeErrorLog) recordFailure(now time.Time, what string, err error) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	state, failing := l.failing[what]
	if !failing {
		l.failing[what] = &encodeErrorState{lastLogged: now}
		return fmt.Sprintf("Push API: can't encode the %s: %v (further errors are logged at most every %s)",
			what, err, l.interval)
	}
	if now.Sub(state.lastLogged) < l.interval {
		state.suppressed++
		return ""
	}
	suppressed := state.suppressed
	state.lastLogged = now
	state.suppressed = 0
	return fmt.Sprintf("Push API: can't encode the %s: %v (more errors since the last message: %d)",
		what, err, suppressed)
}

// recordSuccess returns the message to log if what failed before, else "".
func (l *encodeErrorLog) recordSuccess(what string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	state, failing := l.failing[what]
	if !failing {
		return ""
	}
	delete(l.failing, what)
	return fmt.Sprintf("Push API: the %s can be encoded again (errors since the last message: %d)",
		what, state.suppressed)
}
