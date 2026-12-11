package live

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/markusressel/fan2go/internal/warnings"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testTickRate = 200 * time.Millisecond

var testStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func intPtr(v int) *int { return &v }

func floatPtr(v float64) *float64 { return &v }

type fakeFanController struct {
	status status.Status
	// targetPwm is nil while the controller doesn't control the fan
	targetPwm *int
}

func (c *fakeFanController) GetFanId() string         { return c.status.FanId }
func (c *fakeFanController) GetStatus() status.Status { return c.status }
func (c *fakeFanController) GetTargetPwm() (int, bool) {
	if c.targetPwm == nil {
		return 0, false
	}
	return *c.targetPwm, true
}

// evaluatedCurve is a curve whose last evaluation succeeded at testStart, with the value set by SetValue (the
// curves can't be evaluated here: the staleness of their sensors uses the real time).
type evaluatedCurve struct {
	curves.SpeedCurve
}

func (c evaluatedCurve) CurrentResult() curves.CurveResult {
	result := c.SpeedCurve.CurrentResult()
	result.Err, result.EvaluatedAt = nil, testStart
	return result
}

func (c evaluatedCurve) SetValue(value float64) {
	c.SpeedCurve.(interface{ SetValue(float64) }).SetValue(value)
}

func (c evaluatedCurve) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.SpeedCurve)
}

// createTestRegistry returns a registry with a fan, a sensor, a curve and a fan controller.
func createTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg := registry.NewRegistry()
	reg.RegisterFan(&fans.HwMonFan{
		Label:        "Fan 1",
		RpmMovingAvg: floatPtr(1234.5),
		Config: configuration.FanConfig{
			ID: "fan", Curve: "curve",
			HwMon: &configuration.HwMonFanConfig{Platform: "nct6798", Index: 1, PwmPath: "/sys/class/hwmon/hwmon4/pwm1"},
		},
		MinPwm:       intPtr(30),
		StartPwm:     intPtr(40),
		MaxPwm:       intPtr(250),
		FanCurveData: &map[int]float64{0: 0, 255: 1800},
		Rpm:          intPtr(1200),
		Pwm:          intPtr(128),
	})
	sensor := &sensors.FileSensor{
		Config:    configuration.SensorConfig{ID: "sensor", File: &configuration.FileSensorConfig{Path: "/tmp/sensor"}},
		MovingAvg: 45000,
	}
	sensor.RecordReading(sensors.Reading{Value: 45000, Time: testStart})
	reg.RegisterSensor(sensor)
	curve, err := curves.NewSpeedCurve(configuration.CurveConfig{
		ID: "curve", Linear: &configuration.LinearCurveConfig{Sensor: "sensor", Min: 30, Max: 80},
	})
	require.NoError(t, err)
	curve.(interface{ SetValue(float64) }).SetValue(100)
	reg.RegisterCurve(evaluatedCurve{curve})
	reg.RegisterFanController(&fakeFanController{
		status:    status.Status{FanId: "fan", State: status.StateRunning, Since: testStart},
		targetPwm: intPtr(120),
	})
	return reg
}

func newTestHub(t *testing.T, reg *registry.Registry) (*Hub, *util.FakeClock) {
	t.Helper()
	clock := util.NewFakeClock(testStart)
	hub := NewHub(reg, Options{
		Generation:         Generation(time.Unix(0, 42), 3),
		TickRate:           testTickRate,
		SensorStaleTimeout: time.Minute,
		Clock:              clock,
	})
	return hub, clock
}

// event is a parsed text/event-stream event.
type event struct {
	eventType string
	id        string
	data      string
}

// parseEvent parses a single encoded event and checks its format.
func parseEvent(t *testing.T, frame []byte) event {
	t.Helper()
	require.True(t, bytes.HasSuffix(frame, []byte("\n\n")), "event must end with an empty line: %q", frame)
	var result event
	for _, line := range strings.Split(strings.TrimSuffix(string(frame), "\n\n"), "\n") {
		field, value, found := strings.Cut(line, ": ")
		require.True(t, found, "invalid line %q", line)
		switch field {
		case "event":
			result.eventType = value
		case "id":
			result.id = value
		case "data":
			require.Empty(t, result.data, "the data must be on one line")
			result.data = value
		default:
			t.Fatalf("unexpected field %q", field)
		}
	}
	return result
}

func decode[T any](t *testing.T, e event) T {
	t.Helper()
	var result T
	require.NoError(t, json.Unmarshal([]byte(e.data), &result))
	return result
}

// pendingEvents returns the parsed pending events of s.
func pendingEvents(t *testing.T, s *Subscription) []event {
	t.Helper()
	var result []event
	for _, frame := range s.Pending() {
		result = append(result, parseEvent(t, frame))
	}
	return result
}

func TestGeneration(t *testing.T) {
	assert.Equal(t, "1700000000000000005-0", Generation(time.Unix(1700000000, 5), 0))
	assert.Equal(t, "42-3", Generation(time.Unix(0, 42), 3))
}

func TestCyclesFor(t *testing.T) {
	for _, tc := range []struct {
		interval time.Duration
		expected uint64
	}{
		{0, 1},
		{time.Millisecond, 1},
		{testTickRate, 1},
		{testTickRate + 1, 2},
		{500 * time.Millisecond, 3},
		{time.Second, 5},
		{-time.Second, 1},
	} {
		assert.Equal(t, tc.expected, cyclesFor(tc.interval, testTickRate), tc.interval.String())
	}
}

// The snapshot holds all items, with the same config JSON as the REST API.
func TestHub_Snapshot(t *testing.T) {
	reg := createTestRegistry(t)
	reg.Warnings().Set(warnings.KindFan, "fan", warnings.CodeFlatRpmCurve, "flat")
	hub, _ := newTestHub(t, reg)

	s, frames, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()

	require.Len(t, frames, 1, "nothing recorded yet: no history")
	e := parseEvent(t, frames[0])
	assert.Equal(t, apiv1.EventSnapshot, e.eventType)
	assert.Equal(t, "0", e.id)
	snapshot := decode[apiv1.Snapshot](t, e)
	assert.Equal(t, "42-3", snapshot.Generation)
	assert.Equal(t, uint64(0), snapshot.Seq)
	assert.True(t, snapshot.Time.Equal(testStart))

	require.Contains(t, snapshot.Fans, "fan")
	fan := snapshot.Fans["fan"]
	assert.Equal(t, "Fan 1", fan.Label)
	assert.Equal(t, intPtr(30), fan.MinPwm)
	assert.Equal(t, intPtr(40), fan.StartPwm)
	assert.Equal(t, intPtr(250), fan.MaxPwm)
	assert.Equal(t, map[int]float64{0: 0, 255: 1800}, fan.FanCurveData)
	assert.Equal(t, apiv1.FanValues{Pwm: intPtr(128), TargetPwm: intPtr(120), Rpm: intPtr(1200), RpmMovingAvg: floatPtr(1234.5)}, fan.FanValues)

	// the config is the "config" field of the REST API
	restFan, _ := reg.GetFan("fan")
	assert.JSONEq(t, restField(t, restFan, "config"), string(fan.Config))
	restSensor, _ := reg.GetSensor("sensor")
	assert.JSONEq(t, restField(t, restSensor, "config"), string(snapshot.Sensors["sensor"].Config))
	restCurve, _ := reg.GetCurve("curve")
	assert.JSONEq(t, restField(t, restCurve, "config"), string(snapshot.Curves["curve"].Config))

	sensor := snapshot.Sensors["sensor"]
	assert.Equal(t, floatPtr(45000), sensor.Value)
	require.NotNil(t, sensor.LastReadingTime)
	assert.True(t, sensor.LastReadingTime.Equal(testStart))
	assert.False(t, sensor.Stale)
	curve := snapshot.Curves["curve"]
	assert.Equal(t, floatPtr(100), curve.Value)
	assert.Empty(t, curve.Error)
	require.NotNil(t, curve.EvaluatedAt)
	assert.Equal(t, apiv1.ControllerState{State: "running", Since: &testStart}, normalize(snapshot.Controllers["fan"]))
	assert.Equal(t, []apiv1.WarningEntry{{Kind: "fan", ID: "fan", Code: "flatRpmCurve", Message: "flat"}}, snapshot.Warnings)
}

// normalize drops the location of the times, so that they compare equal
func normalize(state apiv1.ControllerState) apiv1.ControllerState {
	if state.Since != nil {
		since := state.Since.UTC()
		state.Since = &since
	}
	return state
}

func restField(t *testing.T, item any, field string) string {
	t.Helper()
	data, err := json.Marshal(item)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.Contains(t, fields, field)
	return string(fields[field])
}

// Each cycle produces one values event with the values of all items, encoded once for all subscribers.
func TestHub_ValuesPerCycle(t *testing.T) {
	reg := createTestRegistry(t)
	hub, clock := newTestHub(t, reg)
	a, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	b, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)

	fan, _ := reg.GetFan("fan")
	fan.SetRpmAvg(999)
	clock.Advance(testTickRate)
	require.True(t, hub.tick())

	select {
	case <-a.Ready():
	default:
		t.Fatal("no signal for pending events")
	}
	framesA, framesB := a.Pending(), b.Pending()
	require.Len(t, framesA, 1)
	require.Len(t, framesB, 1)
	assert.Same(t, &framesA[0][0], &framesB[0][0], "the event is encoded once")

	e := parseEvent(t, framesA[0])
	assert.Equal(t, apiv1.EventValues, e.eventType)
	assert.Equal(t, "1", e.id)
	values := decode[apiv1.Values](t, e)
	assert.Equal(t, "42-3", values.Generation)
	assert.Equal(t, uint64(1), values.Seq)
	assert.True(t, values.Time.Equal(testStart.Add(testTickRate)))
	assert.Equal(t, apiv1.FanValues{Pwm: intPtr(128), TargetPwm: intPtr(120), Rpm: intPtr(1200), RpmMovingAvg: floatPtr(999)}, values.Fans["fan"])
	assert.Equal(t, floatPtr(45000), values.Sensors["sensor"].Value)
	assert.Equal(t, floatPtr(100), values.Curves["curve"].Value)
	assert.Equal(t, "running", values.Controllers["fan"].State)

	// nothing else pending
	assert.Empty(t, a.Pending())
}

// A subscriber gets a values event at most every interval, rounded up to whole cycles.
func TestHub_Interval(t *testing.T) {
	hub, _ := newTestHub(t, createTestRegistry(t))
	every, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	slow, _, err := hub.Subscribe(SubscribeOptions{Interval: 500 * time.Millisecond}) // 3 cycles

	require.NoError(t, err)
	var slowSeqs []string
	for i := 0; i < 9; i++ {
		require.True(t, hub.tick())
		require.Len(t, every.Pending(), 1, "cycle %d", i+1)
		for _, e := range pendingEvents(t, slow) {
			slowSeqs = append(slowSeqs, e.id)
		}
	}
	assert.Equal(t, []string{"3", "6", "9"}, slowSeqs)
}

// A pending values event is replaced by a newer one (drop oldest), fan and warnings events are kept.
func TestHub_DropOldestValues_KeepsEvents(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _ := newTestHub(t, reg)
	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)

	fan, _ := reg.GetFan("fan")
	fan.DisableSanityCheck(fans.SanityCheckPwmValueChangedByThirdParty)
	reg.Warnings().Set(warnings.KindFan, "fan", warnings.CodeFlatRpmCurve, "flat")

	// the client doesn't read for two static checks
	cycles := 2 * int(hub.staticCheckEvery)
	for i := 0; i < cycles; i++ {
		require.True(t, hub.tick())
	}

	events := pendingEvents(t, s)
	require.Len(t, events, 3)
	assert.Equal(t, apiv1.EventFan, events[0].eventType)
	assert.Equal(t, apiv1.EventWarnings, events[1].eventType)
	assert.Equal(t, apiv1.EventValues, events[2].eventType)
	assert.Equal(t, strconv.Itoa(cycles), events[2].id, "only the newest values event")
	assert.Empty(t, events[0].id, "fan events have no id")
	assert.Empty(t, events[1].id, "warnings events have no id")
}

// Changes of the static data of a fan and of the warnings are sent once, at the next static check.
func TestHub_FanAndWarningsEvents(t *testing.T) {
	reg := createTestRegistry(t)
	hub, _ := newTestHub(t, reg)
	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	assert.Equal(t, uint64(5), hub.staticCheckEvery, "once per second")

	tickUntilStaticCheck := func() []event {
		var result []event
		for i := uint64(0); i < hub.staticCheckEvery; i++ {
			require.True(t, hub.tick())
			for _, e := range pendingEvents(t, s) {
				if e.eventType != apiv1.EventValues {
					result = append(result, e)
				}
			}
		}
		return result
	}

	// no change: no events
	assert.Empty(t, tickUntilStaticCheck())

	// WHEN the RPM curve of the fan changes
	fan, _ := reg.GetFan("fan")
	require.NoError(t, fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 100: 900, 255: 1800}))
	events := tickUntilStaticCheck()
	require.Len(t, events, 1)
	assert.Equal(t, apiv1.EventFan, events[0].eventType)
	update := decode[apiv1.FanUpdate](t, events[0])
	assert.Equal(t, "fan", update.ID)
	assert.Equal(t, map[int]float64{0: 0, 100: 900, 255: 1800}, update.Fan.FanCurveData)
	assert.Equal(t, intPtr(128), update.Fan.Pwm)
	assert.Empty(t, tickUntilStaticCheck(), "sent once")

	// WHEN the config changes at runtime
	fan.DisableSanityCheck(fans.SanityCheckPwmValueChangedByThirdParty)
	events = tickUntilStaticCheck()
	require.Len(t, events, 1)
	update = decode[apiv1.FanUpdate](t, events[0])
	assert.Contains(t, string(update.Fan.Config), `"pwmValueChangedByThirdParty":{"enabled":false}`)

	// WHEN a warning is set and cleared
	reg.Warnings().Set(warnings.KindFan, "fan", warnings.CodeFlatRpmCurve, "flat")
	events = tickUntilStaticCheck()
	require.Len(t, events, 1)
	assert.Equal(t, apiv1.EventWarnings, events[0].eventType)
	assert.Equal(t, []apiv1.WarningEntry{{Kind: "fan", ID: "fan", Code: "flatRpmCurve", Message: "flat"}}, decode[[]apiv1.WarningEntry](t, events[0]))

	reg.Warnings().Clear(warnings.KindFan, "fan", warnings.CodeFlatRpmCurve)
	events = tickUntilStaticCheck()
	require.Len(t, events, 1)
	assert.Equal(t, "[]", events[0].data, "an empty list, not null")
	assert.Empty(t, tickUntilStaticCheck(), "sent once")
}

// Without subscribers, the hub does nothing: it doesn't count cycles or read the registry.
func TestHub_NoWorkWithoutSubscribers(t *testing.T) {
	hub, _ := newTestHub(t, createTestRegistry(t))
	assert.False(t, hub.tick())
	assert.Equal(t, uint64(0), hub.seq)

	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	require.True(t, hub.tick())
	assert.Equal(t, uint64(1), hub.seq)
	assert.NotNil(t, hub.fanStatic)

	s.Close()
	assert.False(t, hub.tick())
	assert.Equal(t, uint64(1), hub.seq)
	assert.Nil(t, hub.fanStatic, "the base of the change detection is dropped")
}

// Run only receives the cycles of the evaluator while a subscriber is connected, and closes the hub when ctx is
// done.
func TestHub_Run_ConsumesCyclesOnlyWithSubscribers(t *testing.T) {
	cycles := make(chan struct{})
	hub := NewHub(createTestRegistry(t), Options{Generation: "g", TickRate: testTickRate, Cycles: cycles, SensorStaleTimeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()

	cycleConsumed := func() bool {
		select {
		case cycles <- struct{}{}:
			return true
		case <-time.After(50 * time.Millisecond):
			return false
		}
	}

	assert.False(t, cycleConsumed(), "no subscriber")

	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	require.Eventually(t, cycleConsumed, 5*time.Second, time.Millisecond)
	select {
	case <-s.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("no values event")
	}

	s.Close()
	// the hub notices on the next cycle that nobody listens anymore
	require.Eventually(t, func() bool { return !cycleConsumed() }, 5*time.Second, time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("the streams of the subscribers didn't end")
	}
	_, _, err = hub.Subscribe(SubscribeOptions{})
	assert.ErrorIs(t, err, ErrClosed)
}

// Without an evaluator, the hub ticks on its own every TickRate while a subscriber is connected.
func TestHub_Run_OwnTicker(t *testing.T) {
	hub, clock := newTestHub(t, createTestRegistry(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()
	for i := 1; i <= 3; i++ {
		// wait until the ticker exists, then advance the clock past its next tick. A signal of Ready can be left over
		// from events a previous Pending already took, so wait for events, not only for the signal.
		var events []event
		require.Eventually(t, func() bool {
			clock.Advance(testTickRate)
			select {
			case <-s.Ready():
				events = pendingEvents(t, s)
				return len(events) > 0
			default:
				return false
			}
		}, 5*time.Second, time.Millisecond)
		assert.Equal(t, apiv1.EventValues, events[len(events)-1].eventType)
	}
}

// Ticks, subscribes and changes of the items can happen concurrently (run with -race).
func TestHub_Concurrency(t *testing.T) {
	reg := createTestRegistry(t)
	cycles := make(chan struct{})
	// a check of the static data in every cycle
	hub := NewHub(reg, Options{Generation: "g", TickRate: staticCheckInterval, Cycles: cycles, SensorStaleTimeout: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go hub.Run(ctx)

	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		fan, _ := reg.GetFan("fan")
		sensor, _ := reg.GetSensor("sensor")
		curve, _ := reg.GetCurve("curve")
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case cycles <- struct{}{}:
			default:
			}
			// the writers of everything the hub reads: values, static data, reading status, curve results
			fan.SetRpmAvg(float64(i))
			fan.SetMinPwm(i%100, true)
			_ = fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 255: float64(i)})
			fan.DisableSanityCheck(fans.SanityCheckPwmValueChangedByThirdParty)
			sensor.SetMovingAvg(float64(i))
			sensor.RecordReading(sensors.Reading{Value: float64(i), Time: testStart.Add(time.Duration(i))})
			curve.(interface{ SetValue(float64) }).SetValue(float64(i % 256))
			reg.Warnings().Set(warnings.KindFan, "fan", warnings.CodeFlatRpmCurve, strconv.Itoa(i%3))
		}
	}()

	for i := 0; i < 20; i++ {
		s, frames, err := hub.Subscribe(SubscribeOptions{Interval: time.Duration(i) * time.Millisecond, MaxHistory: time.Duration(i) * time.Second})
		require.NoError(t, err)
		require.NotEmpty(t, frames)
		deadline := time.After(time.Second)
	read:
		for received := 0; received < 3; {
			select {
			case <-s.Ready():
				received += len(s.Pending())
			case <-deadline:
				break read
			}
		}
		s.Close()
	}
	close(stop)
	<-finished
}

func TestHub_Stats(t *testing.T) {
	hub, _ := newTestHub(t, createTestRegistry(t))
	before := CurrentStats()

	s, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	afterSubscribe := CurrentStats()
	assert.Equal(t, before.Clients+1, afterSubscribe.Clients)
	assert.Equal(t, before.Events[eventSnapshot]+1, afterSubscribe.Events[eventSnapshot])

	// two cycles without reading: the first values event is replaced by the second
	require.True(t, hub.tick())
	require.True(t, hub.tick())
	require.Len(t, s.Pending(), 1)
	afterTicks := CurrentStats()
	assert.Equal(t, before.ValuesDropped+1, afterTicks.ValuesDropped)
	assert.Equal(t, before.Events[eventValues]+1, afterTicks.Events[eventValues])

	s.Close()
	s.Close()
	assert.Equal(t, before.Clients, CurrentStats().Clients, "a second Close doesn't count")
}

func TestRecordDisconnect(t *testing.T) {
	before := CurrentStats()
	RecordDisconnect(DisconnectWriteTimeout)
	RecordDisconnect(DisconnectReason("unknown"))
	after := CurrentStats()
	assert.Equal(t, before.Disconnects[1]+1, after.Disconnects[1])
	assert.Equal(t, before.Disconnects[0], after.Disconnects[0])
	assert.Equal(t, before.Disconnects[2], after.Disconnects[2])
}

// Values an item doesn't have are null, not 0: a fan without PWM readback and RPM sensor, a controller that doesn't
// control its fan, a sensor before its first reading and a curve before its first evaluation.
func TestHub_MissingValuesAreNull(t *testing.T) {
	reg := registry.NewRegistry()
	reg.RegisterFan(&fans.CmdFan{Config: configuration.FanConfig{
		ID: "fan", Curve: "curve", Cmd: &configuration.CmdFanConfig{SetPwm: &configuration.ExecConfig{Exec: "/bin/true"}},
	}})
	reg.RegisterSensor(&sensors.FileSensor{
		Config: configuration.SensorConfig{ID: "sensor", File: &configuration.FileSensorConfig{Path: "/tmp/sensor"}},
	})
	curve, err := curves.NewSpeedCurve(configuration.CurveConfig{
		ID: "curve", Linear: &configuration.LinearCurveConfig{Sensor: "sensor", Min: 30, Max: 80},
	})
	require.NoError(t, err)
	reg.RegisterCurve(curve)
	reg.RegisterFanController(&fakeFanController{status: status.Status{FanId: "fan", State: status.StateStopped}})
	hub, _ := newTestHub(t, reg)

	s, frames, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()

	e := parseEvent(t, frames[0])
	var raw struct {
		Fans        map[string]map[string]json.RawMessage
		Sensors     map[string]map[string]json.RawMessage
		Curves      map[string]map[string]json.RawMessage
		Controllers map[string]map[string]json.RawMessage
	}
	require.NoError(t, json.Unmarshal([]byte(e.data), &raw))
	for _, field := range []string{"pwm", "targetPwm", "rpm", "rpmMovingAvg", "fanCurveData"} {
		assert.Equal(t, "null", string(raw.Fans["fan"][field]), field)
	}
	// a cmd fan knows its limits from the config
	assert.Equal(t, "0", string(raw.Fans["fan"]["minPwm"]))
	assert.Equal(t, "null", string(raw.Sensors["sensor"]["value"]))
	assert.Equal(t, "null", string(raw.Sensors["sensor"]["lastReadingTime"]))
	assert.Equal(t, "null", string(raw.Curves["curve"]["value"]))
	assert.Equal(t, "null", string(raw.Curves["curve"]["evaluatedAt"]))
	assert.Equal(t, `""`, string(raw.Curves["curve"]["error"]))
	assert.Equal(t, "null", string(raw.Controllers["fan"]["since"]))
}

// JSON has no NaN or infinite numbers: such values are null (or left out of the RPM curve), the events can be encoded.
func TestHub_NonFiniteValuesAreNull(t *testing.T) {
	reg := registry.NewRegistry()
	reg.RegisterFan(&fans.HwMonFan{
		RpmMovingAvg: floatPtr(math.NaN()),
		Config: configuration.FanConfig{
			ID: "fan", Curve: "curve",
			HwMon: &configuration.HwMonFanConfig{Platform: "nct6798", Index: 1, PwmPath: "/sys/class/hwmon/hwmon4/pwm1"},
		},
		FanCurveData: &map[int]float64{0: 0, 128: math.Inf(1), 255: 1800},
	})
	hub, _ := newTestHub(t, reg)
	before := CurrentStats().EncodeErrors

	s, frames, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer s.Close()

	var snapshot apiv1.Snapshot
	require.NoError(t, json.Unmarshal([]byte(parseEvent(t, frames[0]).data), &snapshot))
	assert.Nil(t, snapshot.Fans["fan"].RpmMovingAvg)
	assert.Equal(t, map[int]float64{0: 0, 255: 1800}, snapshot.Fans["fan"].FanCurveData)
	assert.Equal(t, before, CurrentStats().EncodeErrors)
}

// Above MaxClients, Subscribe refuses new subscribers (and counts them), until one leaves.
func TestHub_MaxClients(t *testing.T) {
	clock := util.NewFakeClock(testStart)
	hub := NewHub(createTestRegistry(t), Options{Generation: "gen", TickRate: testTickRate, Clock: clock, MaxClients: 2})
	before := CurrentStats().Rejected

	first, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	second, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	defer second.Close()

	_, _, err = hub.Subscribe(SubscribeOptions{})
	assert.ErrorIs(t, err, ErrTooManyClients)
	assert.Equal(t, before+1, CurrentStats().Rejected)

	first.Close()
	third, _, err := hub.Subscribe(SubscribeOptions{})
	require.NoError(t, err)
	third.Close()
	assert.Equal(t, before+1, CurrentStats().Rejected)
}
