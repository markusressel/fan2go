// Package live provides the data of the push API (GET /stream/, see pkg/api/v1): a Hub per orchestrator cycle that
// samples the values of the fans, sensors, curves and fan controllers of the cycle's registry once per control cycle,
// encodes them once, and hands the encoded events to every connected client.
package live

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/util"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// ErrClosed is returned by Hub.Subscribe after the hub has stopped (the orchestrator cycle ended).
var ErrClosed = errors.New("the event stream of this configuration has ended")

// ErrTooManyClients is returned by Hub.Subscribe if Options.MaxClients subscribers are connected already.
var ErrTooManyClients = errors.New("too many clients of the event stream")

// ErrEncoding is returned by Hub.Subscribe if the snapshot or the history can't be encoded. The hub has logged it.
var ErrEncoding = errors.New("the initial events of the stream can't be encoded")

// staticCheckInterval is the minimum time between two checks for changes of the static data of the fans and of the
// warnings. It is rounded up to whole cycles.
const staticCheckInterval = time.Second

// Generation returns the generation of the streams of a daemon that started at start, in its cycle with the given
// number (counted from 0, see runOrchestrator): "<start in unix nanoseconds>-<cycle>".
func Generation(start time.Time, cycle int) string {
	return fmt.Sprintf("%d-%d", start.UnixNano(), cycle)
}

// Options configure a Hub.
type Options struct {
	// Generation identifies the daemon run and config reload (see Generation).
	Generation string
	// TickRate is the duration of a control cycle (fanController.adjustmentTickRate).
	TickRate time.Duration
	// Cycles receives a signal after each control cycle (curves.CurveEvaluator.Subscribe). If nil, the hub ticks
	// every TickRate on its own.
	Cycles <-chan struct{}
	// SensorStaleTimeout is the sensorStaleTimeout of the config, for the "stale" field of the sensors.
	SensorStaleTimeout time.Duration
	// Clock is the time source of the hub (nil means util.RealClock). Intended for tests.
	Clock util.Clock
	// MaxClients is the maximum number of subscribers at the same time (0 means no limit): every subscriber can hold
	// a history event of up to 8 MiB while it is sent. Subscribe returns ErrTooManyClients above it.
	MaxClients int
	// HistoryRetention is the time the hub records the values of the cycles for, for the history event of new
	// subscribers (0 means 15 minutes). It is rounded up to whole cycles.
	HistoryRetention time.Duration
}

// Hub samples the registry of an orchestrator cycle and distributes the events of the push API to its
// subscribers. It only works while at least one subscriber is connected: without subscribers, it doesn't wake up
// on the control cycles.
//
// Per cycle, it builds one apiv1.Values and records it in the history (see history), encodes it once, and hands the
// encoded event to every subscriber whose interval has passed. New subscribers get the recorded cycles as a history
// event after their snapshot. Each subscriber holds at most one pending values event: a newer one replaces it, so a slow
// client never blocks the hub (and the hub never blocks the control loop, see curves.CurveEvaluator.Subscribe).
// Changes of the static data of the fans and of the warnings are checked about once per second and sent as fan and
// warnings events, which are never replaced by a values event.
type Hub struct {
	reg  *registry.Registry
	opts Options
	// staticCheckEvery is the number of cycles between two checks of the static data
	staticCheckEvery uint64

	// workMu serializes the cycles and the snapshots of new subscribers, and guards the fields up to mu
	workMu sync.Mutex
	// seq is the number of the last cycle (counts the cycles the hub was active in)
	seq uint64
	// values is reused in each cycle
	values apiv1.Values
	// frameSize is the size of the last values event, to allocate the next one at once
	frameSize int
	// fanStatic is the static data of the fans as last sent to the subscribers, nil while there are none
	fanStatic map[string]fanStatic
	// warningsVersion is the version of the warnings (warnings.Store.Version) as last sent to the subscribers
	warningsVersion uint64
	// history are the values of the last cycles, for the history event of new subscribers
	history *history

	mu          sync.Mutex
	subscribers map[*Subscription]struct{}
	closed      bool
	// wake receives a signal when the first subscriber connects
	wake chan struct{}
	// done is closed when Run returns
	done chan struct{}
}

// NewHub returns a hub for the given registry. Call Run to start it.
func NewHub(reg *registry.Registry, opts Options) *Hub {
	if opts.TickRate <= 0 {
		opts.TickRate = 200 * time.Millisecond
	}
	if opts.Clock == nil {
		opts.Clock = util.RealClock
	}
	if opts.HistoryRetention <= 0 {
		opts.HistoryRetention = defaultHistoryRetention
	}
	return &Hub{
		reg:              reg,
		opts:             opts,
		staticCheckEvery: cyclesFor(staticCheckInterval, opts.TickRate),
		history:          newHistory(opts.HistoryRetention, opts.TickRate),
		values: apiv1.Values{
			Generation:  opts.Generation,
			Fans:        map[string]apiv1.FanValues{},
			Sensors:     map[string]apiv1.SensorValues{},
			Curves:      map[string]apiv1.CurveValues{},
			Controllers: map[string]apiv1.ControllerState{},
		},
		subscribers: map[*Subscription]struct{}{},
		wake:        make(chan struct{}, 1),
		done:        make(chan struct{}),
	}
}

// Generation returns the generation of the hub's streams.
func (h *Hub) Generation() string {
	return h.opts.Generation
}

// Done is closed when the hub has stopped. The subscribers' streams end then.
func (h *Hub) Done() <-chan struct{} {
	return h.done
}

// cyclesFor returns the number of whole cycles of tickRate that last at least d, at least 1.
func cyclesFor(d time.Duration, tickRate time.Duration) uint64 {
	if d <= tickRate {
		return 1
	}
	return uint64((d + tickRate - 1) / tickRate)
}

// Run runs the hub until ctx is done. Then it closes the hub: the streams of all subscribers end, and Subscribe
// returns ErrClosed.
func (h *Hub) Run(ctx context.Context) {
	defer h.close()
	for {
		if !h.hasSubscribers() {
			select {
			case <-ctx.Done():
				return
			case <-h.wake:
				continue
			}
		}
		if !h.runActive(ctx) {
			return
		}
	}
}

// runActive ticks on the control cycles until there are no subscribers anymore (returns true) or ctx is done
// (returns false).
func (h *Hub) runActive(ctx context.Context) bool {
	// one of them is nil, which never receives
	cycles := h.opts.Cycles
	var ticks <-chan time.Time
	if cycles == nil {
		ticker := h.opts.Clock.NewTicker(h.opts.TickRate)
		defer ticker.Stop()
		ticks = ticker.C()
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-cycles:
		case <-ticks:
		}
		if !h.tick() {
			return true
		}
	}
}

func (h *Hub) hasSubscribers() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers) > 0
}

// subscriberList returns the current subscribers.
func (h *Hub) subscriberList() []*Subscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := make([]*Subscription, 0, len(h.subscribers))
	for s := range h.subscribers {
		result = append(result, s)
	}
	return result
}

// tick handles a control cycle. It returns false if there are no subscribers (anymore).
func (h *Hub) tick() bool {
	h.workMu.Lock()
	defer h.workMu.Unlock()

	subscribers := h.subscriberList()
	if len(subscribers) == 0 {
		// changes while nobody listens are part of the snapshot of the next subscriber
		h.fanStatic = nil
		return false
	}
	h.seq++
	now := h.opts.Clock.Now()
	// every cycle, for the history, even if no subscriber is due for a values event
	h.readValues(now)
	h.history.record(&h.values)

	due := false
	for _, s := range subscribers {
		if s.isDue(h.seq) {
			due = true
			break
		}
	}
	if due {
		frame, err := h.encodeValues()
		if err != nil {
			encodeErrors.failed(now, "values event", err)
			return true
		}
		encodeErrors.succeeded("values event")
		for _, s := range subscribers {
			if s.isDue(h.seq) {
				s.pushValues(frame, h.seq)
			}
		}
	}

	if h.seq%h.staticCheckEvery == 0 {
		h.checkStatic(subscribers)
	}
	return true
}

// SubscribeOptions configure a subscription (see apiv1.StreamOptions).
type SubscribeOptions struct {
	// Interval is the minimum time between two values events, rounded up to whole cycles (every cycle if 0).
	Interval time.Duration
	// MaxHistory limits the history event to the cycles of the last MaxHistory before the snapshot (all recorded
	// cycles if 0).
	MaxHistory time.Duration
	// NoHistory asks for no history event.
	NoHistory bool
}

// Subscribe adds a subscriber that receives a values event at most every interval, and the fan and warnings events.
// It returns the subscription and the encoded events the subscriber must send first, in order: the snapshot, then
// the history (if any cycles were recorded and the subscriber asked for them). Close the subscription when the
// client is gone.
func (h *Hub) Subscribe(opts SubscribeOptions) (*Subscription, [][]byte, error) {
	h.workMu.Lock()
	defer h.workMu.Unlock()

	// checked before the snapshot is built, so that rejected clients cost nothing, and again when the subscriber is
	// added
	if err := h.checkCanSubscribe(); err != nil {
		return nil, nil, err
	}

	// read before the snapshot: a change in between is sent again as an event, but never lost
	warningsVersion := h.reg.Warnings().Version()
	snapshot, fanStatics := h.buildSnapshot(h.opts.Clock.Now())
	frame, err := encodeEvent(apiv1.EventSnapshot, &snapshot.Seq, snapshot, 0)
	if err != nil {
		encodeErrors.failed(snapshot.Time, "snapshot event", err)
		return nil, nil, fmt.Errorf("%w: %v", ErrEncoding, err)
	}
	encodeErrors.succeeded("snapshot event")
	initial := [][]byte{frame}
	if !opts.NoHistory {
		// under workMu like the snapshot: no cycle can be recorded in between, the first values event of the
		// subscriber is of the cycle after the last entry
		var since time.Time
		if opts.MaxHistory > 0 {
			since = snapshot.Time.Add(-opts.MaxHistory)
		}
		history, err := h.history.event(h.opts.Generation, since)
		if err != nil {
			encodeErrors.failed(snapshot.Time, "history event", err)
			return nil, nil, fmt.Errorf("%w: %v", ErrEncoding, err)
		}
		encodeErrors.succeeded("history event")
		if history != nil {
			initial = append(initial, history)
		}
	}

	s := &Subscription{
		hub:           h,
		everyCycles:   cyclesFor(opts.Interval, h.opts.TickRate),
		lastValuesSeq: h.seq,
		ready:         make(chan struct{}, 1),
		pendingFans:   map[string][]byte{},
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.canSubscribe(); err != nil {
		return nil, nil, err
	}
	if len(h.subscribers) == 0 {
		// the first subscriber: the static data it got is the base of the change detection
		h.fanStatic = fanStatics
		h.warningsVersion = warningsVersion
	}
	h.subscribers[s] = struct{}{}
	stats.clients.Add(1)
	stats.events[eventSnapshot].Add(1)
	if len(initial) > 1 {
		stats.events[eventHistory].Add(1)
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return s, initial, nil
}

func (h *Hub) checkCanSubscribe() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.canSubscribe()
}

// canSubscribe returns ErrClosed after the hub has stopped, ErrTooManyClients (and counts the rejection) if the limit
// of subscribers is reached. Must be called with mu held.
func (h *Hub) canSubscribe() error {
	if h.closed {
		return ErrClosed
	}
	if h.opts.MaxClients > 0 && len(h.subscribers) >= h.opts.MaxClients {
		stats.rejected.Add(1)
		return ErrTooManyClients
	}
	return nil
}

// MaxClients returns the maximum number of subscribers at the same time, 0 if there is no limit.
func (h *Hub) MaxClients() int {
	return h.opts.MaxClients
}

func (h *Hub) unsubscribe(s *Subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subscribers, s)
}

func (h *Hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	h.subscribers = map[*Subscription]struct{}{}
	close(h.done)
}

// Subscription is a client of the hub. Its pending events are taken with Pending whenever Ready receives a
// signal.
type Subscription struct {
	hub *Hub
	// everyCycles is the number of cycles between two values events (the interval of the client)
	everyCycles uint64

	// lastValuesSeq is the seq of the last values event (or of the snapshot); only accessed by the hub with workMu
	lastValuesSeq uint64

	// ready receives a signal when events are pending
	ready chan struct{}
	// closeOnce makes Close idempotent, for the clients metric
	closeOnce sync.Once

	mu sync.Mutex
	// values is the pending values event, replaced by a newer one (drop oldest)
	values []byte
	// pendingFans are the pending fan events by fan id, in the order of pendingFanIds; a newer event of the same
	// fan replaces the older one, it carries all data of the fan
	pendingFans   map[string][]byte
	pendingFanIds []string
	// warnings is the pending warnings event; it carries all current warnings, so a newer one replaces it
	warnings []byte
}

// Ready receives a signal when events are pending (see Pending).
func (s *Subscription) Ready() <-chan struct{} {
	return s.ready
}

// Done is closed when the hub has stopped: the stream ends.
func (s *Subscription) Done() <-chan struct{} {
	return s.hub.done
}

// Pending returns the pending events in the order to send them (fan and warnings events first, then the values
// event), and clears them.
func (s *Subscription) Pending() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([][]byte, 0, len(s.pendingFanIds)+2)
	for _, id := range s.pendingFanIds {
		result = append(result, s.pendingFans[id])
	}
	stats.events[eventFan].Add(uint64(len(s.pendingFanIds)))
	clear(s.pendingFans)
	s.pendingFanIds = s.pendingFanIds[:0]
	if s.warnings != nil {
		result = append(result, s.warnings)
		s.warnings = nil
		stats.events[eventWarnings].Add(1)
	}
	if s.values != nil {
		result = append(result, s.values)
		s.values = nil
		stats.events[eventValues].Add(1)
	}
	return result
}

// Close removes the subscription from the hub. Calling it again has no effect.
func (s *Subscription) Close() {
	s.closeOnce.Do(func() {
		s.hub.unsubscribe(s)
		stats.clients.Add(-1)
	})
}

// isDue returns whether a values event is due at seq. Must be called with the hub's workMu held.
func (s *Subscription) isDue(seq uint64) bool {
	return seq-s.lastValuesSeq >= s.everyCycles
}

// pushValues makes frame the pending values event, replacing one that wasn't sent yet. Must be called with the
// hub's workMu held.
func (s *Subscription) pushValues(frame []byte, seq uint64) {
	s.lastValuesSeq = seq
	s.mu.Lock()
	if s.values != nil {
		// the client didn't take the previous one
		stats.valuesDropped.Add(1)
	}
	s.values = frame
	s.mu.Unlock()
	s.notify()
}

func (s *Subscription) pushFan(id string, frame []byte) {
	s.mu.Lock()
	if _, exists := s.pendingFans[id]; !exists {
		s.pendingFanIds = append(s.pendingFanIds, id)
	}
	s.pendingFans[id] = frame
	s.mu.Unlock()
	s.notify()
}

func (s *Subscription) pushWarnings(frame []byte) {
	s.mu.Lock()
	s.warnings = frame
	s.mu.Unlock()
	s.notify()
}

func (s *Subscription) notify() {
	select {
	case s.ready <- struct{}{}:
	default:
		// a signal is pending already
	}
}
