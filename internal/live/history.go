package live

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"time"

	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// defaultHistoryRetention is the time the hub records the values of the cycles for, see Options.HistoryRetention.
const defaultHistoryRetention = 15 * time.Minute

// history records the values of the last cycles in rings of a fixed capacity, one per value and item (columns), for
// the history event of new subscribers. All rings share the position: the cycle at times[i] has its values at index
// i of every ring.
//
// The items are fixed at the first record (they are fixed per hub). An item that is missing from a cycle's values
// repeats its last recorded value (0 before the first one); items that appear later are not recorded. The rings are
// allocated at the first record, i.e. when the first client connects, and kept until the hub stops.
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
	rpm          []int32
	rpmMovingAvg []float64
}

func newHistory(retention time.Duration, tickRate time.Duration) *history {
	return &history{capacity: int(cyclesFor(retention, tickRate))}
}

// init allocates the rings for the items of values.
func (r *history) init(values *apiv1.Values) {
	r.times = make([]int64, r.capacity)
	r.fanIds = sortedKeys(values.Fans)
	r.fans = make([]fanRing, len(r.fanIds))
	for i := range r.fans {
		r.fans[i] = fanRing{
			pwm:          make([]int32, r.capacity),
			rpm:          make([]int32, r.capacity),
			rpmMovingAvg: make([]float64, r.capacity),
		}
	}
	r.sensorIds = sortedKeys(values.Sensors)
	r.sensors = makeRings(len(r.sensorIds), r.capacity)
	r.curveIds = sortedKeys(values.Curves)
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
	// the previous position, for items missing from values
	prev := -1
	if r.length > 0 {
		prev = (pos - 1 + r.capacity) % r.capacity
	}
	r.times[pos] = values.Time.UnixNano()
	r.loc = values.Time.Location()
	for i, id := range r.fanIds {
		ring := &r.fans[i]
		if v, ok := values.Fans[id]; ok {
			ring.pwm[pos] = int32(v.Pwm)
			ring.rpm[pos] = int32(v.Rpm)
			ring.rpmMovingAvg[pos] = v.RpmMovingAvg
		} else {
			ring.pwm[pos] = last(ring.pwm, prev)
			ring.rpm[pos] = last(ring.rpm, prev)
			ring.rpmMovingAvg[pos] = last(ring.rpmMovingAvg, prev)
		}
	}
	for i, id := range r.sensorIds {
		if v, ok := values.Sensors[id]; ok {
			r.sensors[i][pos] = v.Value
		} else {
			r.sensors[i][pos] = last(r.sensors[i], prev)
		}
	}
	for i, id := range r.curveIds {
		if v, ok := values.Curves[id]; ok {
			r.curves[i][pos] = v.Value
		} else {
			r.curves[i][pos] = last(r.curves[i], prev)
		}
	}
	r.next = (pos + 1) % r.capacity
	r.length = min(r.length+1, r.capacity)
}

// last returns ring[prev], or 0 if prev is -1 (nothing recorded yet).
func last[T int32 | float64](ring []T, prev int) T {
	if prev < 0 {
		return 0
	}
	return ring[prev]
}

// event returns the encoded history event of the cycles recorded after since (all if since is zero), oldest
// first, or nil if there are none. It has no id.
func (r *history) event(generation string, since time.Time) []byte {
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
	// the positions of the entries, in up to two parts of the rings
	first, second := span(start, count, r.capacity)

	buf := make([]byte, 0, r.sizeHint(count, generation))
	buf = append(buf, "event: "+apiv1.EventHistory+"\ndata: {\"generation\":"...)
	buf = appendString(buf, generation)
	buf = append(buf, `,"times":[`...)
	sep := false
	for _, part := range [2][2]int{first, second} {
		for _, nanos := range r.times[part[0]:part[1]] {
			if sep {
				buf = append(buf, ',')
			}
			sep = true
			buf = append(buf, '"')
			buf = time.Unix(0, nanos).In(r.loc).AppendFormat(buf, time.RFC3339Nano)
			buf = append(buf, '"')
		}
	}
	buf = append(buf, `],"fans":{`...)
	for i, id := range r.fanIds {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = appendString(buf, id)
		buf = append(buf, `:{"pwm":`...)
		buf = appendInts(buf, r.fans[i].pwm, first, second)
		buf = append(buf, `,"rpm":`...)
		buf = appendInts(buf, r.fans[i].rpm, first, second)
		buf = append(buf, `,"rpmMovingAvg":`...)
		buf = appendFloats(buf, r.fans[i].rpmMovingAvg, first, second)
		buf = append(buf, '}')
	}
	buf = append(buf, `},"sensors":`...)
	buf = appendValueSeries(buf, r.sensorIds, r.sensors, first, second)
	buf = append(buf, `,"curves":`...)
	buf = appendValueSeries(buf, r.curveIds, r.curves, first, second)
	buf = append(buf, "}\n\n"...)
	return buf
}

// span returns the ranges [from, to) of the positions of count entries from start in rings of the given capacity.
func span(start, count, capacity int) (first, second [2]int) {
	if start+count <= capacity {
		return [2]int{start, start + count}, [2]int{0, 0}
	}
	return [2]int{start, capacity}, [2]int{0, start + count - capacity}
}

// sizeHint estimates the size of the history event of count entries, generous enough to allocate it once in most
// cases.
func (r *history) sizeHint(count int, generation string) int {
	const (
		perTime  = len(`"2026-12-11T10:00:00.123456789+01:00",`)
		perInt   = len("12345,")
		perFloat = len("1234.5678901234,")
		perItem  = 64
	)
	perEntry := perTime + len(r.fanIds)*(2*perInt+perFloat) + (len(r.sensorIds)+len(r.curveIds))*perFloat
	items := len(r.fanIds) + len(r.sensorIds) + len(r.curveIds)
	return 128 + len(generation) + items*perItem + count*perEntry
}

func appendValueSeries(buf []byte, ids []string, rings [][]float64, first, second [2]int) []byte {
	buf = append(buf, '{')
	for i, id := range ids {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = appendString(buf, id)
		buf = append(buf, `:{"value":`...)
		buf = appendFloats(buf, rings[i], first, second)
		buf = append(buf, '}')
	}
	return append(buf, '}')
}

func appendInts(buf []byte, ring []int32, first, second [2]int) []byte {
	buf = append(buf, '[')
	sep := false
	for _, part := range [2][2]int{first, second} {
		for _, v := range ring[part[0]:part[1]] {
			if sep {
				buf = append(buf, ',')
			}
			sep = true
			buf = strconv.AppendInt(buf, int64(v), 10)
		}
	}
	return append(buf, ']')
}

func appendFloats(buf []byte, ring []float64, first, second [2]int) []byte {
	buf = append(buf, '[')
	sep := false
	for _, part := range [2][2]int{first, second} {
		for _, v := range ring[part[0]:part[1]] {
			if sep {
				buf = append(buf, ',')
			}
			sep = true
			buf = appendFloat(buf, v)
		}
	}
	return append(buf, ']')
}

// appendFloat appends f like encoding/json does. JSON has no NaN and infinity: they are written as null.
func appendFloat(buf []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(buf, "null"...)
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	buf = strconv.AppendFloat(buf, f, format, -1, 64)
	if format == 'e' {
		// clean up e-09 to e-9, like encoding/json
		n := len(buf)
		if n >= 4 && buf[n-4] == 'e' && buf[n-3] == '-' && buf[n-2] == '0' {
			buf[n-2] = buf[n-1]
			buf = buf[:n-1]
		}
	}
	return buf
}

// appendString appends s as a JSON string. The ids and generations are short, and only encoded once per history
// event.
func appendString(buf []byte, s string) []byte {
	encoded, err := json.Marshal(s)
	if err != nil {
		// can't happen for a string
		return append(buf, `""`...)
	}
	return append(buf, encoded...)
}
