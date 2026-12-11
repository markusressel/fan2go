package live

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestEncodeErrorLog_LogsTheFirstErrorThenAtMostEveryInterval(t *testing.T) {
	log := newEncodeErrorLog(5 * time.Minute)
	start := time.Unix(1000, 0)
	err := errors.New("json: unsupported value: NaN")

	assert.Equal(t, "Push API: can't encode the values event: json: unsupported value: NaN (further errors are logged at most every 5m0s)",
		log.recordFailure(start, "values event", err))
	assert.Empty(t, log.recordFailure(start.Add(time.Second), "values event", err))
	assert.Empty(t, log.recordFailure(start.Add(4*time.Minute), "values event", err))
	// another event type is logged on its own
	assert.NotEmpty(t, log.recordFailure(start.Add(4*time.Minute), "snapshot event", err))

	assert.Equal(t, "Push API: can't encode the values event: json: unsupported value: NaN (more errors since the last message: 2)",
		log.recordFailure(start.Add(5*time.Minute), "values event", err))
	assert.Empty(t, log.recordFailure(start.Add(6*time.Minute), "values event", err))
}

func TestEncodeErrorLog_LogsTheRecoveryOnce(t *testing.T) {
	log := newEncodeErrorLog(5 * time.Minute)
	start := time.Unix(1000, 0)
	err := errors.New("broken")

	assert.Empty(t, log.recordSuccess("values event"), "nothing to log without a previous error")
	log.recordFailure(start, "values event", err)
	log.recordFailure(start.Add(time.Second), "values event", err)
	log.recordFailure(start.Add(2*time.Second), "snapshot event", err)

	assert.Equal(t, "Push API: the values event can be encoded again (errors since the last message: 1)", log.recordSuccess("values event"))
	assert.Empty(t, log.recordSuccess("values event"))
	// the next error is logged right away again
	assert.NotEmpty(t, log.recordFailure(start.Add(3*time.Second), "values event", err))
	// the other event type still fails
	assert.Empty(t, log.recordFailure(start.Add(3*time.Second), "snapshot event", err))
}

func TestEncodeErrorLog_CountsEveryError(t *testing.T) {
	log := newEncodeErrorLog(time.Hour)
	before := CurrentStats().EncodeErrors

	for range 3 {
		log.failed(time.Unix(1000, 0), "values event", errors.New("broken"))
	}

	assert.Equal(t, before+3, CurrentStats().EncodeErrors)
}
