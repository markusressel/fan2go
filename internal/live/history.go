package live

import (
	"math"
	"slices"
	"time"

	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// defaultHistoryRetention is the time the hub records the values of the cycles for, see Options.HistoryRetention.
const defaultHistoryRetention = 15 * time.Minute

// history records the values of the last cycles in rings of a fixed capacity, one per value and item (columns), for
// the history event of new subscribers. All rings share the position: the cycle at times[i] has its values at index
// i of every ring.
//
// The items are fixed at the first record (they are fixed per hub). The values of an item that is missing from a
// cycle's values are gaps (null in the event), and so is a value that is NaN or infinite (JSON has no such numbers);
// items that appear later are not recorded. The rings mark a gap with noInt or NaN. The rings are allocated at the first record, i.e. when
// the first client connects, and kept until the hub stops. Their capacity is the cycles of the retention, but at most
// what fits into maxHistoryEventSize.
//
// Must be used with the hub's workMu held.
type history struct {
	capacity int
	// next is the position of the next record, length the number of recorded cycles (at most capacity)
	next   int
	length int

	// times are the times of the cycles in unix nanoseconds, in the location loc (the location of the clock)
	times []int64
	loc   *time.Location

	fanIds    []string
	fans      []fanRing
	sensorIds []string
	sensors   [][]float64
	curveIds  []string
	curves    [][]float64
}

type fanRing struct {
	pwm          []int32
	targetPwm    []int32
	rpm          []int32
	rpmMovingAvg []float64
}

// noInt marks a gap in the int32 rings. It is not a valid value: PWM values are 0..255 and RPM values are
// non-negative.
const noInt = math.MinInt32

func newHistory(retention time.Duration, tickRate time.Duration) *history {
	return &history{capacity: int(cyclesFor(retention, tickRate))}
}

// init allocates the rings for the items of values.
func (r *history) init(values *apiv1.Values) {
	r.fanIds = sortedKeys(values.Fans)
	r.sensorIds = sortedKeys(values.Sensors)
	r.curveIds = sortedKeys(values.Curves)
	r.capacity = min(r.capacity, entryLimit(len(r.fanIds), len(r.sensorIds)+len(r.curveIds)))
	r.times = make([]int64, r.capacity)
	r.fans = make([]fanRing, len(r.fanIds))
	for i := range r.fans {
		r.fans[i] = fanRing{
			pwm:          make([]int32, r.capacity),
			targetPwm:    make([]int32, r.capacity),
			rpm:          make([]int32, r.capacity),
			rpmMovingAvg: make([]float64, r.capacity),
		}
	}
	r.sensors = makeRings(len(r.sensorIds), r.capacity)
	r.curves = makeRings(len(r.curveIds), r.capacity)
}

func sortedKeys[V any](m map[string]V) []string {
	result := make([]string, 0, len(m))
	for key := range m {
		result = append(result, key)
	}
	slices.Sort(result)
	return result
}

func makeRings(count int, capacity int) [][]float64 {
	result := make([][]float64, count)
	for i := range result {
		result[i] = make([]float64, capacity)
	}
	return result
}

// record adds the values of a cycle, replacing the oldest cycle if the rings are full. It doesn't allocate (after the
// first record).
func (r *history) record(values *apiv1.Values) {
	if r.times == nil {
		r.init(values)
	}
	pos := r.next
	r.times[pos] = values.Time.UnixNano()
	r.loc = values.Time.Location()
	for i, id := range r.fanIds {
		ring := &r.fans[i]
		v := values.Fans[id]
		ring.pwm[pos] = intOrGap(v.Pwm)
		ring.targetPwm[pos] = intOrGap(v.TargetPwm)
		ring.rpm[pos] = intOrGap(v.Rpm)
		ring.rpmMovingAvg[pos] = floatOrGap(v.RpmMovingAvg)
	}
	for i, id := range r.sensorIds {
		r.sensors[i][pos] = floatOrGap(values.Sensors[id].Value)
	}
	for i, id := range r.curveIds {
		r.curves[i][pos] = floatOrGap(values.Curves[id].Value)
	}
	r.next = (pos + 1) % r.capacity
	r.length = min(r.length+1, r.capacity)
}

// event returns the encoded history event of the cycles recorded after since (all if since is zero), oldest
// first, or nil if there are none. It has no id.
//
// It is encoded with encoding/json from a copy of the rings: for a full history of 4 fans, 6 sensors and 5 curves
// (1.3 MB), that takes about 5 ms and allocates 5 MB once per new client. A hand-written encoder took 3.5 ms and
// 1.5 MB, not worth the code that had to match encoding/json byte for byte.
func (r *history) event(generation string, since time.Time) ([]byte, error) {
	history := r.history(generation, since)
	if history == nil {
		return nil, nil
	}
	return encodeEvent(apiv1.EventHistory, nil, history, r.sizeHint(len(history.Times)))
}

// history returns a copy of the cycles recorded after since (all if since is zero), oldest first, or nil if there
// are none.
func (r *history) history(generation string, since time.Time) *apiv1.History {
	if r.length == 0 {
		return nil
	}
	oldest := (r.next - r.length + r.capacity) % r.capacity
	// the number of entries to skip: the times only grow with a real clock, but don't rely on it
	skip := 0
	if !since.IsZero() {
		sinceNanos := since.UnixNano()
		skip = r.length
		for skip > 0 && r.times[(oldest+skip-1)%r.capacity] > sinceNanos {
			skip--
		}
	}
	count := r.length - skip
	if count == 0 {
		return nil
	}
	start := (oldest + skip) % r.capacity
	// position returns the position in the rings of the i-th entry of the result
	position := func(i int) int { return (start + i) % r.capacity }

	result := &apiv1.History{
		Generation: generation,
		Times:      make([]time.Time, count),
		Fans:       make(map[string]apiv1.FanSeries, len(r.fanIds)),
		Sensors:    make(map[string]apiv1.SensorSeries, len(r.sensorIds)),
		Curves:     make(map[string]apiv1.CurveSeries, len(r.curveIds)),
	}
	for i := range result.Times {
		result.Times[i] = time.Unix(0, r.times[position(i)]).In(r.loc)
	}
	for j, id := range r.fanIds {
		ring := &r.fans[j]
		result.Fans[id] = apiv1.FanSeries{
			Pwm:          intSeries(ring.pwm, count, position),
			TargetPwm:    intSeries(ring.targetPwm, count, position),
			Rpm:          intSeries(ring.rpm, count, position),
			RpmMovingAvg: floatSeries(ring.rpmMovingAvg, count, position),
		}
	}
	for j, id := range r.sensorIds {
		result.Sensors[id] = apiv1.SensorSeries{Value: floatSeries(r.sensors[j], count, position)}
	}
	for j, id := range r.curveIds {
		result.Curves[id] = apiv1.CurveSeries{Value: floatSeries(r.curves[j], count, position)}
	}
	return result
}

// intOrGap returns *v for a ring, noInt if v is nil (a missing item has nil values).
func intOrGap(v *int) int32 {
	if v == nil {
		return noInt
	}
	return int32(*v)
}

// floatOrGap returns *v for a ring, NaN if v is nil.
func floatOrGap(v *float64) float64 {
	if v == nil {
		return math.NaN()
	}
	return *v
}

// intSeries returns the count values of ring at position(0..count-1), nil for a gap (noInt). The values share one
// array, so that a series costs two allocations, not one per value.
func intSeries(ring []int32, count int, position func(int) int) []*int {
	values := make([]int, count)
	result := make([]*int, count)
	for i := range count {
		if v := ring[position(i)]; v != noInt {
			values[i] = int(v)
			result[i] = &values[i]
		}
	}
	return result
}

// floatSeries is intSeries for the float64 rings: nil for a gap or a value that isn't finite (NaN, infinite).
func floatSeries(ring []float64, count int, position func(int) int) []*float64 {
	values := make([]float64, count)
	result := make([]*float64, count)
	for i := range count {
		if v := ring[position(i)]; !math.IsNaN(v) && !math.IsInf(v, 0) {
			values[i] = v
			result[i] = &values[i]
		}
	}
	return result
}

// maxHistoryEventSize is the largest history event the hub sends. The client of pkg/api/v1 rejects events larger than
// 16 MiB; the history is limited to half of that, so that the estimate of entryLimit has room for error. Below it, a
// history covers the full retention unless there are many items or the tick rate is short (e.g. 15 minutes at 200 ms
// for up to about 100 items).
const maxHistoryEventSize = 8 << 20

// entryLimit returns the number of entries of a history event of the given items that fit into maxHistoryEventSize,
// at least 1. It assumes the longest encoding of every value (a gap, null, is shorter than any of them).
func entryLimit(fanCount int, valueCount int) int {
	const (
		perTime  = len(`"2026-12-11T10:00:00.123456789+01:00",`)
		perInt   = len("-2147483648,")
		perFloat = len("-1.2345678901234567e-123,")
		// the ids and the JSON around the series, generously
		perItem = 512
	)
	perEntry := perTime + fanCount*(3*perInt+perFloat) + valueCount*perFloat
	budget := maxHistoryEventSize - 1024 - (fanCount+valueCount)*perItem
	return max(1, budget/perEntry)
}

// sizeHint estimates the size of the history event of count entries, to allocate its buffer once in most cases.
func (r *history) sizeHint(count int) int {
	const perValue = len("1234.5678901234,")
	perEntry := len(`"2026-12-11T10:00:00.123456789+01:00",`) +
		(4*len(r.fanIds)+len(r.sensorIds)+len(r.curveIds))*perValue
	return 1024 + count*perEntry
}
