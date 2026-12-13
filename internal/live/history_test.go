package live

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/util"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newHistoryTestHub returns a hub that records the given number of cycles.
func newHistoryTestHub(t *testing.T, reg *registry.Registry, cycles int) (*Hub, *util.FakeClock) {
	t.Helper()
	clock := util.NewFakeClock(testStart)
	hub := NewHub(reg, Options{
		Generation:         "g",
		TickRate:           testTickRate,
		SensorStaleTimeout: time.Minute,
		Clock:              clock,
		HistoryRetention:   time.Duration(cycles) * testTickRate,
	})
	return hub, clock
}

// tickN advances the clock by one cycle and ticks, n times. The fan's RPM average of cycle seq is seq.
func tickN(t *testing.T, hub *Hub, clock *util.FakeClock, n int) {
	t.Helper()
	fan, _ := hub.reg.GetFan("fan")
	for i := 0; i < n; i++ {
		clock.Advance(testTickRate)
		fan.SetRpmAvg(float64(hub.seq + 1))
		require.True(t, hub.tick())
	}
}

// subscribeHistory subscribes with opts, closes the subscription again and returns the decoded history event, nil
// if there is none. It checks that the history comes right after the snapshot, without an id.
func subscribeHistory(t *testing.T, hub *Hub, opts SubscribeOptions) *apiv1.History {
	t.Helper()
	s, frames, err := hub.Subscribe(opts)
	require.NoError(t, err)
	s.Close()
	require.NotEmpty(t, frames)
	assert.Equal(t, apiv1.EventSnapshot, parseEvent(t, frames[0]).eventType)
	if len(frames) == 1 {
		return nil
	}
	require.Len(t, frames, 2)
	e := parseEvent(t, frames[1])
	assert.Equal(t, apiv1.EventHistory, e.eventType)
	assert.Empty(t, e.id, "the history event has no id")
	history := decode[apiv1.History](t, e)
	return &history
}

func times(start time.Time, cycles ...int) []time.Time {
	result := make([]time.Time, 0, len(cycles))
	for _, cycle := range cycles {
		result = append(result, start.Add(time.Duration(cycle)*testTickRate))
	}
	return result
}

func assertTimes(t *testing.T, expected []time.Time, actual []time.Time) {
	t.Helper()
	require.Len(t, actual, len(expected))
	for i := range expected {
		assert.True(t, expected[i].Equal(actual[i]), "times[%d]: expected %s, got %s", i, expected[i], actual[i])
	}
}

// The hub records only while a subscriber is connected; a later subscriber gets what the earlier sessions
// recorded, oldest first, with a gap for the time without subscribers.
func TestHub_History_RecordsWhileSubscribed(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 100)

	assert.Nil(t, subscribeHistory(t, hub, SubscribeOptions{}), "nothing recorded yet")
	assert.False(t, hub.tick(), "no subscriber: no cycle recorded")
	assert.Nil(t, hub.history.times, "nothing allocated without subscribers")

	first, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	tickN(t, hub, clock, 3)
	first.Close()

	// nobody listens for a minute
	clock.Advance(time.Minute)
	assert.False(t, hub.tick())

	second, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	tickN(t, hub, clock, 2)
	second.Close()

	history := subscribeHistory(t, hub, SubscribeOptions{})
	require.NotNil(t, history)
	assert.Equal(t, "g", history.Generation)
	gapStart := testStart.Add(3*testTickRate + time.Minute)
	assertTimes(t, append(times(testStart, 1, 2, 3), times(gapStart, 1, 2)...), history.Times)
	require.Contains(t, history.Fans, "fan")
	assert.Equal(t, floats(1, 2, 3, 4, 5), history.Fans["fan"].RpmMovingAvg)
	assert.Equal(t, ints(128, 128, 128, 128, 128), history.Fans["fan"].Pwm)
	assert.Equal(t, ints(1200, 1200, 1200, 1200, 1200), history.Fans["fan"].Rpm)
	assert.Equal(t, floats(45000, 45000, 45000, 45000, 45000), history.Sensors["sensor"].Value)
	assert.Equal(t, floats(100, 100, 100, 100, 100), history.Curves["curve"].Value)
	assert.Equal(t, ints(120, 120, 120, 120, 120), history.Fans["fan"].TargetPwm)
}

// A subscriber with a long interval gets no values event in most cycles, but every cycle is recorded.
func TestHub_History_RecordsEveryCycle(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 100)
	s, _, err := hub.Subscribe(SubscribeOptions{Interval: time.Hour})
	require.NoError(t, err)
	tickN(t, hub, clock, 4)
	assert.Empty(t, s.Pending(), "no values event due")
	s.Close()

	history := subscribeHistory(t, hub, SubscribeOptions{})
	require.NotNil(t, history)
	assert.Equal(t, floats(1, 2, 3, 4), history.Fans["fan"].RpmMovingAvg)
}

// When the rings are full, the oldest cycles are replaced.
func TestHub_History_WrapAround(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 5)
	assert.Equal(t, 5, hub.history.capacity)
	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()

	for _, total := range []int{4, 5, 8, 13} {
		tickN(t, hub, clock, total-int(hub.seq))
		history := subscribeHistory(t, hub, SubscribeOptions{})
		require.NotNil(t, history)
		var expected []int
		var expectedAvg []float64
		for cycle := max(1, total-4); cycle <= total; cycle++ {
			expected = append(expected, cycle)
			expectedAvg = append(expectedAvg, float64(cycle))
		}
		assertTimes(t, times(testStart, expected...), history.Times)
		assert.Equal(t, floats(expectedAvg...), history.Fans["fan"].RpmMovingAvg, "after %d cycles", total)
		assert.Len(t, history.Sensors["sensor"].Value, len(expected))
	}
}

// MaxHistory limits the history to the cycles after snapshot time - MaxHistory; NoHistory sends none.
func TestHub_History_Limit(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 5)
	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()
	// wraps around: the limited part is split between the end and the start of the rings
	tickN(t, hub, clock, 7)

	for _, tc := range []struct {
		maxHistory time.Duration
		expected   []int
	}{
		{0, []int{3, 4, 5, 6, 7}},
		{testTickRate, []int{7}},
		{3 * testTickRate, []int{5, 6, 7}},
		{3*testTickRate + 1, []int{4, 5, 6, 7}},
		{time.Hour, []int{3, 4, 5, 6, 7}},
	} {
		history := subscribeHistory(t, hub, SubscribeOptions{MaxHistory: tc.maxHistory})
		require.NotNil(t, history, tc.maxHistory.String())
		assertTimes(t, times(testStart, tc.expected...), history.Times)
		assert.Len(t, history.Fans["fan"].Pwm, len(tc.expected))
	}

	assert.Nil(t, subscribeHistory(t, hub, SubscribeOptions{NoHistory: true}))
	assert.Nil(t, subscribeHistory(t, hub, SubscribeOptions{NoHistory: true, MaxHistory: time.Hour}))

	// nothing recorded within the limit
	clock.Advance(time.Minute)
	assert.Nil(t, subscribeHistory(t, hub, SubscribeOptions{MaxHistory: time.Second}))
}

// The last entry of the history is the cycle of the snapshot (same seq); the first values event is the next cycle.
func TestHub_History_BetweenSnapshotAndValues(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 100)
	first, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer first.Close()
	tickN(t, hub, clock, 3)

	s, frames, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()
	require.Len(t, frames, 2)
	snapshot := decode[apiv1.Snapshot](t, parseEvent(t, frames[0]))
	history := decode[apiv1.History](t, parseEvent(t, frames[1]))
	assert.Equal(t, uint64(3), snapshot.Seq)
	require.Len(t, history.Times, 3)
	assert.True(t, history.Times[2].Equal(snapshot.Time), "the last entry is the cycle of the snapshot")

	tickN(t, hub, clock, 1)
	events := pendingEvents(t, s)
	require.Len(t, events, 1)
	assert.Equal(t, "4", events[0].id)
}

// The history event is counted in the stats.
func TestHub_History_Stats(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 100)
	before := CurrentStats()
	assert.Nil(t, subscribeHistory(t, hub, SubscribeOptions{}))
	assert.Equal(t, before.Events[eventHistory], CurrentStats().Events[eventHistory], "no history event: not counted")

	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	tickN(t, hub, clock, 1)
	s.Close()
	require.NotNil(t, subscribeHistory(t, hub, SubscribeOptions{}))
	assert.Equal(t, before.Events[eventHistory]+1, CurrentStats().Events[eventHistory])
	assert.Equal(t, "history", EventTypes[eventHistory])
}

// The values of an item missing from a cycle are gaps (null); items that appear later are not recorded.
func TestHistory_MissingItems(t *testing.T) {
	r := newHistory(10*testTickRate, testTickRate)
	values := func(cycle int, withFan bool, withSensor bool) *apiv1.Values {
		v := &apiv1.Values{
			Time:    testStart.Add(time.Duration(cycle) * testTickRate),
			Fans:    map[string]apiv1.FanValues{},
			Sensors: map[string]apiv1.SensorValues{},
			Curves:  map[string]apiv1.CurveValues{"curve": {Value: floatPtr(float64(cycle))}},
		}
		if withFan {
			v.Fans["fan"] = apiv1.FanValues{Pwm: intPtr(cycle), Rpm: intPtr(10 * cycle), RpmMovingAvg: floatPtr(float64(cycle) + 0.5)}
		}
		if withSensor {
			v.Sensors["sensor"] = apiv1.SensorValues{Value: floatPtr(float64(cycle))}
		}
		return v
	}
	r.record(values(1, true, false))
	r.record(values(2, false, false))
	r.record(values(3, true, true))

	history := decodeHistory(t, r)
	assert.Equal(t, apiv1.FanSeries{
		Pwm:          []*int{intPtr(1), nil, intPtr(3)},
		TargetPwm:    []*int{nil, nil, nil},
		Rpm:          []*int{intPtr(10), nil, intPtr(30)},
		RpmMovingAvg: floats(1.5, math.NaN(), 3.5),
	}, history.Fans["fan"])
	assert.Equal(t, floats(1, 2, 3), history.Curves["curve"].Value)
	assert.NotContains(t, history.Sensors, "sensor", "appeared after the first record")
	assert.Empty(t, history.Sensors)
}

// ints returns pointers to the given values.
func ints(values ...int) []*int {
	result := make([]*int, len(values))
	for i := range values {
		result[i] = &values[i]
	}
	return result
}

// floats returns pointers to the given values, nil for NaN.
func floats(values ...float64) []*float64 {
	result := make([]*float64, len(values))
	for i := range values {
		if !math.IsNaN(values[i]) {
			result[i] = &values[i]
		}
	}
	return result
}

// decodeHistory returns the decoded history event of all recorded cycles of r.
func decodeHistory(t *testing.T, r *history) apiv1.History {
	t.Helper()
	frame, err := r.event("g", time.Time{})
	require.NoError(t, err)
	e := parseEvent(t, frame)
	assert.Equal(t, apiv1.EventHistory, e.eventType)
	var history apiv1.History
	require.NoError(t, json.Unmarshal([]byte(e.data), &history))
	return history
}

// A value that is NaN or infinite is a gap (null): JSON has no such numbers, and encoding/json would fail on the
// whole event.
func TestHistory_NonFiniteValues(t *testing.T) {
	r := newHistory(10*testTickRate, testTickRate)
	for i, f := range []float64{math.NaN(), 1.5, math.Inf(1), math.NaN(), 2.5, math.Inf(-1)} {
		r.record(&apiv1.Values{
			Time:    testStart.Add(time.Duration(i) * testTickRate),
			Fans:    map[string]apiv1.FanValues{"fan": {Pwm: intPtr(1), Rpm: intPtr(2), RpmMovingAvg: &f}},
			Sensors: map[string]apiv1.SensorValues{"sensor": {Value: &f}},
			Curves:  map[string]apiv1.CurveValues{"curve": {Value: &f}},
		})
	}

	history := decodeHistory(t, r)
	expected := floats(math.NaN(), 1.5, math.NaN(), math.NaN(), 2.5, math.NaN())
	assert.Equal(t, expected, history.Fans["fan"].RpmMovingAvg)
	assert.Equal(t, expected, history.Sensors["sensor"].Value)
	assert.Equal(t, expected, history.Curves["curve"].Value)
}

// The capacity of the rings is limited so that a full history event, with the longest encoding of every value,
// stays below maxHistoryEventSize (and the 16 MiB limit of the client of pkg/api/v1), however many items there are.
func TestHistory_EventSizeLimit(t *testing.T) {
	const fanCount, valueCount = 100, 300
	limit := entryLimit(fanCount, valueCount)
	assert.Less(t, limit, int(cyclesFor(defaultHistoryRetention, 200*time.Millisecond)), "limited")
	assert.Equal(t, 1, entryLimit(1_000_000, 0), "at least one entry")
	assert.Greater(t, entryLimit(4, 11), 4500, "15 minutes at 200 ms for a usual setup")

	r := newHistory(defaultHistoryRetention, 200*time.Millisecond)
	// the longest ids are not limited, but realistic ones are far below perItem
	values := &apiv1.Values{
		Time:    time.Date(2026, 12, 11, 10, 0, 0, 123456789, time.FixedZone("x", 3600)),
		Fans:    map[string]apiv1.FanValues{},
		Sensors: map[string]apiv1.SensorValues{},
		Curves:  map[string]apiv1.CurveValues{},
	}
	for i := range fanCount {
		values.Fans[fmt.Sprintf("a-long-fan-id-%04d", i)] = apiv1.FanValues{Pwm: intPtr(math.MinInt32 + 1), TargetPwm: intPtr(math.MinInt32 + 1), Rpm: intPtr(math.MinInt32 + 1), RpmMovingAvg: floatPtr(-1.2345678901234567e-123)}
	}
	for i := range valueCount / 2 {
		values.Sensors[fmt.Sprintf("a-long-sensor-id-%04d", i)] = apiv1.SensorValues{Value: floatPtr(-1.2345678901234567e-123)}
		values.Curves[fmt.Sprintf("a-long-curve-id-%04d", i)] = apiv1.CurveValues{Value: floatPtr(-1.2345678901234567e-123)}
	}
	for range limit + 1 {
		r.record(values)
	}
	assert.Equal(t, limit, r.capacity)
	frame, err := r.event("1700000000000000000-0", time.Time{})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(frame), maxHistoryEventSize)
	assert.Greater(t, len(frame), maxHistoryEventSize*3/4, "the estimate is not far off")
}

// Recording a cycle doesn't allocate.
func TestHistory_RecordDoesNotAllocate(t *testing.T) {
	hub, clock := newHistoryTestHub(t, createTestRegistry(t), 10)
	s, _, err := hub.Subscribe(SubscribeOptions{Interval: time.Hour})
	require.NoError(t, err)
	defer s.Close()
	tickN(t, hub, clock, 1)

	allocs := testing.AllocsPerRun(100, func() {
		hub.values.Time = hub.values.Time.Add(testTickRate)
		hub.history.record(&hub.values)
	})
	assert.Zero(t, allocs)
}

// BenchmarkHub_Tick measures a cycle with recording, without a values event due (the reads of the registry) and
// with one (plus the encoding).
func BenchmarkHub_Tick(b *testing.B) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
	}{{"notDue", time.Hour}, {"valuesEvent", 0}} {
		b.Run(tc.name, func(b *testing.B) {
			reg := createTestRegistry(&testing.T{})
			hub := NewHub(reg, Options{Generation: "g", TickRate: testTickRate, SensorStaleTimeout: time.Minute})
			s, _, err := hub.Subscribe(SubscribeOptions{Interval: tc.interval})
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				hub.tick()
				s.Pending()
			}
		})
	}
}

// BenchmarkHistory_Event measures the encoding of a full history of 15 minutes for 4 fans, 6 sensors and 5 curves
// at the default tick rate, and reports its size and the memory of the rings.
func BenchmarkHistory_Event(b *testing.B) {
	r := fullHistory()
	b.ReportAllocs()
	b.ResetTimer()
	var size int
	for i := 0; i < b.N; i++ {
		frame, err := r.event("1700000000000000000-0", time.Time{})
		if err != nil {
			b.Fatal(err)
		}
		size = len(frame)
	}
	b.ReportMetric(float64(size), "bytes/event")
	b.ReportMetric(float64(r.memory()), "bytes/rings")
}

// fullHistory returns a full history of 15 minutes at 200ms for 4 fans, 6 sensors and 5 curves with realistic values.
func fullHistory() *history {
	r := newHistory(defaultHistoryRetention, 200*time.Millisecond)
	values := &apiv1.Values{
		Fans:    map[string]apiv1.FanValues{},
		Sensors: map[string]apiv1.SensorValues{},
		Curves:  map[string]apiv1.CurveValues{},
	}
	ids := []string{"cpu", "gpu", "case1", "case2", "nvme", "chipset"}
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	for i := 0; i < r.capacity; i++ {
		values.Time = start.Add(time.Duration(i)*200*time.Millisecond + time.Duration(i*7919)%time.Millisecond)
		for j, id := range ids[:4] {
			values.Fans[id] = apiv1.FanValues{Pwm: intPtr(80 + (i+j)%100), TargetPwm: intPtr(70 + (i+j)%100), Rpm: intPtr(900 + (i*7+j)%800), RpmMovingAvg: floatPtr(900 + float64((i*7+j)%800)/3)}
		}
		for j, id := range ids {
			values.Sensors[id] = apiv1.SensorValues{Value: floatPtr(40000 + float64((i*13+j)%20000)/7)}
		}
		for j, id := range ids[:5] {
			values.Curves[id] = apiv1.CurveValues{Value: floatPtr(float64(30+(i+j)%200) / 3)}
		}
		r.record(values)
	}
	return r
}

func TestHistory_FullSize(t *testing.T) {
	r := fullHistory()
	assert.Equal(t, 4500, r.capacity)
	event, err := r.event("1700000000000000000-0", time.Time{})
	require.NoError(t, err)
	var history apiv1.History
	require.NoError(t, json.Unmarshal([]byte(parseEvent(t, event).data), &history))
	assert.Len(t, history.Times, 4500)
	assert.LessOrEqual(t, len(event), r.sizeHint(4500), "allocated once")
	t.Logf("rings: %d bytes, history event: %d bytes", r.memory(), len(event))
}

// memory returns the size of the rings in bytes.
func (r *history) memory() int {
	size := 8 * len(r.times)
	for _, fan := range r.fans {
		size += 4*len(fan.pwm) + 4*len(fan.rpm) + 8*len(fan.rpmMovingAvg)
	}
	for _, ring := range r.sensors {
		size += 8 * len(ring)
	}
	for _, ring := range r.curves {
		size += 8 * len(ring)
	}
	return size
}
