package live

import "sync/atomic"

// DisconnectReason is why a stream ended, for the metrics.
type DisconnectReason string

const (
	// DisconnectClient: the client closed the connection, or writing to it failed
	DisconnectClient DisconnectReason = "client"
	// DisconnectWriteTimeout: the client stopped reading, a write didn't finish within the write timeout
	DisconnectWriteTimeout DisconnectReason = "writeTimeout"
	// DisconnectClosed: the hub stopped (config reload or shutdown)
	DisconnectClosed DisconnectReason = "closed"
)

// DisconnectReasons are all values of DisconnectReason.
var DisconnectReasons = []DisconnectReason{DisconnectClient, DisconnectWriteTimeout, DisconnectClosed}

// EventTypes are the event types counted in Stats.Events, in the order of Stats.Events.
var EventTypes = []string{"snapshot", "values", "fan", "warnings", "history"}

const (
	eventSnapshot = iota
	eventValues
	eventFan
	eventWarnings
	eventHistory
)

// counters of the push API for the whole process: the hubs are created again on every config reload, the
// metrics must not start at 0 then
var stats struct {
	clients       atomic.Int64
	events        [5]atomic.Uint64
	valuesDropped atomic.Uint64
	disconnects   [3]atomic.Uint64
	encodeErrors  atomic.Uint64
	rejected      atomic.Uint64
}

// Stats are the counters of the push API since the process started.
type Stats struct {
	// Clients is the number of connected stream clients.
	Clients int64
	// Events is the number of events handed to the clients' connections, by type (see EventTypes).
	Events [5]uint64
	// ValuesDropped is the number of values events a client never got, because a newer one replaced them before the
	// client was ready for it (a slow client).
	ValuesDropped uint64
	// Disconnects is the number of streams that ended, by reason (see DisconnectReasons).
	Disconnects [3]uint64
	// EncodeErrors is the number of events that couldn't be encoded (see encodeErrorLog). They are logged.
	EncodeErrors uint64
	// Rejected is the number of streams refused because Options.MaxClients clients were connected already.
	Rejected uint64
}

// CurrentStats returns the counters of the push API since the process started.
func CurrentStats() Stats {
	var result Stats
	result.Clients = stats.clients.Load()
	for i := range stats.events {
		result.Events[i] = stats.events[i].Load()
	}
	result.ValuesDropped = stats.valuesDropped.Load()
	for i := range stats.disconnects {
		result.Disconnects[i] = stats.disconnects[i].Load()
	}
	result.EncodeErrors = stats.encodeErrors.Load()
	result.Rejected = stats.rejected.Load()
	return result
}

// RecordDisconnect counts a stream that ended for the given reason.
func RecordDisconnect(reason DisconnectReason) {
	for i, r := range DisconnectReasons {
		if r == reason {
			stats.disconnects[i].Add(1)
			return
		}
	}
}
