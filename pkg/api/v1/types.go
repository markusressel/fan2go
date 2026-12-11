// Package apiv1 is the public contract of the fan2go push API: the wire types of the event stream at
// GET /stream/ on the REST API port, and a client for it.
//
// The types are part of fan2go's semantic versioning: fields are only removed or renamed in a major release, new
// fields can be added in any release. They are independent of fan2go's internal structures. Config objects are passed
// on as raw JSON: they follow the config file keys (see docs/reference/api.md, "Stability and formats").
//
// Clients must ignore what they don't know: fields, event types, and values of the open sets (WarningEntry.Kind
// and Code, ControllerState.State).
//
// The import path follows fan2go's major version: with fan2go 2.0.0 it becomes
// github.com/markusressel/fan2go/v2/pkg/api/v1, even if the types don't change.
//
// # Missing values
//
// Every field is always present. A number, time, map or object that an item doesn't have is null (a nil pointer,
// map or json.RawMessage in Go): the fan has no RPM sensor, can't report its PWM value, the value hasn't been read
// or evaluated yet, and the like. 0 is a value: a fan with rpm 0 is stopped, a fan with rpm null has no RPM sensor.
// Strings without a value are empty.
//
// # Units
//
// Units are the same as in the REST API: sensor values in millidegrees Celsius (46000 is 46 °C), curve values 0-255
// (255 is 100 %, before the scaling to the minPwm..maxPwm of a fan), PWM values 0-255 (see "PWM values"), RPM in
// revolutions per minute, durations in integer nanoseconds and points in time as RFC 3339.
//
// # PWM values
//
// PWM values are 0-255, in one of two domains:
//
//   - Target values are what fan2go controls with: the curve value scaled to minPwm..maxPwm, before the fan's
//     pwmMap. Fan.MinPwm, StartPwm, MaxPwm, the keys of Fan.FanCurveData and FanValues.TargetPwm are target values,
//     so they can be compared with each other (e.g. to mark the current target on the RPM curve).
//   - Raw values are what the device gets and reports: the target after the pwmMap. FanValues.Pwm is the raw value
//     the fan reported when it was read last.
//
// The two are the same for a fan whose pwmMap is the identity (the default for most hwmon fans), and can differ
// otherwise (e.g. a device with only a few distinct speed steps).
package apiv1

import (
	"encoding/json"
	"time"
)

// StreamPath is the path of the event stream on the REST API port.
const StreamPath = "/stream/"

// IntervalParam is the query parameter of StreamPath that sets the minimum time between two values events, as a Go
// duration (e.g. "500ms"). It is rounded up to whole control cycles (fanController.adjustmentTickRate). Without it,
// or with a value below one cycle, a values event is sent every cycle.
const IntervalParam = "interval"

// HistoryParam is the query parameter of StreamPath that limits the history sent after the snapshot, as a Go
// duration (e.g. "5m"): only the cycles of the last HistoryParam. "0" sends no history event. Without it, all recorded
// cycles are sent.
const HistoryParam = "history"

// PingInterval is the time between two keep-alive comments (": ping") on the stream. The daemon sends them whether or
// not events are sent, so a client can take a connection that sent nothing (no event and no comment) for clearly
// longer than PingInterval, e.g. twice as long, for dead. StreamOptions.OnPing reports them to the caller.
const PingInterval = 15 * time.Second

// Event types, the "event:" field of the stream.
const (
	// EventSnapshot is the first event of every connection, data: Snapshot.
	EventSnapshot = "snapshot"
	// EventHistory is sent right after the snapshot if the daemon has recorded values, data: History.
	EventHistory = "history"
	// EventValues is sent once per interval, data: Values.
	EventValues = "values"
	// EventFan is sent when the static data of a fan changes (config, curve data, PWM limits), data: FanUpdate.
	EventFan = "fan"
	// EventWarnings is sent when the set of warnings changes, data: []WarningEntry with all current warnings.
	EventWarnings = "warnings"
)

// Snapshot is everything a client needs to show the daemon's state. It is the first event of every connection.
type Snapshot struct {
	// Generation identifies the daemon run and config reload the stream belongs to. A reload ends the stream; after
	// reconnecting, a different generation means that the items may have changed. It is opaque: compare it for
	// equality only, its format can change in any release.
	Generation string `json:"generation"`
	// Seq orders the snapshot and the values events of a stream: each values event has a higher Seq than the
	// snapshot and the values events before it. It counts the control cycles in which a client was connected, so it
	// isn't the number of all cycles since the start, and it has gaps if a client's interval spans several cycles.
	Seq uint64 `json:"seq"`
	// Time is when the snapshot was taken.
	Time time.Time `json:"time"`

	Fans        map[string]Fan             `json:"fans"`
	Sensors     map[string]Sensor          `json:"sensors"`
	Curves      map[string]Curve           `json:"curves"`
	Controllers map[string]ControllerState `json:"controllers"`
	Warnings    []WarningEntry             `json:"warnings"`
}

// Fan is a configured fan, keyed by its id.
type Fan struct {
	Label string `json:"label"`
	// Config is the fan's entry of the config file, as in the "config" field of GET /fan/<id>.
	Config json.RawMessage `json:"config"`

	// MinPwm, StartPwm and MaxPwm are the limits the controller uses (configured, derived from the fan analysis, or
	// in later releases learned at runtime), without the runtime offset that neverStop adds after a stall. They are
	// target values (see "PWM values"). A limit is null while the fan has none of its own: not configured and not
	// derived from an RPM curve (e.g. before the analysis of the fan). Other kinds of limits (e.g. measured or learned
	// ones) will be added as new fields, these keep their meaning.
	MinPwm   *int `json:"minPwm"`
	StartPwm *int `json:"startPwm"`
	MaxPwm   *int `json:"maxPwm"`
	// FanCurveData maps target PWM values to the RPM measured at them (the fan's RPM curve), null if the fan has
	// none (not analyzed yet, or no RPM sensor).
	FanCurveData map[int]float64 `json:"fanCurveData"`

	FanValues
}

// FanValues are the values of a fan that change during control.
type FanValues struct {
	// Pwm is the PWM value the fan reported when it was read last: a raw value (see "PWM values"), like "pwm" of
	// GET /fan/<id>. null if the fan can't report its PWM value (e.g. nvidia fans, cmd fans without getPwm) or
	// hasn't been read yet.
	Pwm *int `json:"pwm"`
	// TargetPwm is the PWM value the controller last chose for the fan: a target value (see "PWM values"), comparable
	// with MinPwm, MaxPwm and the keys of FanCurveData. null while fan2go doesn't control the fan (before its first
	// write, during the fan analysis, after it handed the fan back, after the controller stopped).
	TargetPwm *int `json:"targetPwm"`
	// Rpm is the RPM value the fan reported when it was read last, null if the fan has no RPM sensor or it hasn't
	// been read yet.
	Rpm *int `json:"rpm"`
	// RpmMovingAvg is the moving average of Rpm (rpmRollingWindowSize), which the controller uses, null like Rpm.
	RpmMovingAvg *float64 `json:"rpmMovingAvg"`
}

// FanUpdate is the data of an EventFan event.
type FanUpdate struct {
	ID  string `json:"id"`
	Fan Fan    `json:"fan"`
}

// Sensor is a configured sensor, keyed by its id.
type Sensor struct {
	Label string `json:"label"`
	// Config is the sensor's entry of the config file, as in the "config" field of GET /sensor/<id>.
	Config json.RawMessage `json:"config"`

	SensorValues
}

// SensorValues are the values of a sensor that change during control.
type SensorValues struct {
	// Value is the moving average of the sensor's readings (tempRollingWindowSize), in millidegrees Celsius: the
	// value the curves use. null before the first successful reading.
	Value *float64 `json:"value"`
	// LastReadingTime is the time of the last successful reading, null before the first one.
	LastReadingTime     *time.Time `json:"lastReadingTime"`
	ConsecutiveFailures int        `json:"consecutiveFailures"`
	ReadFailures        int        `json:"readFailures"`
	// Stale is true if the last successful reading is older than sensorStaleTimeout.
	Stale bool `json:"stale"`
}

// Curve is a configured curve, keyed by its id.
type Curve struct {
	// Config is the curve's entry of the config file, as in the "config" field of GET /curve/<id>.
	Config json.RawMessage `json:"config"`

	CurveValues
}

// CurveValues are the values of a curve that change during control.
type CurveValues struct {
	// Value is the result of the last successful evaluation, 0-255 (0 if none succeeded yet), null before the first
	// evaluation.
	Value *float64 `json:"value"`
	// Error is why the last evaluation failed, empty if it succeeded.
	Error string `json:"error"`
	// EvaluatedAt is the time of the last evaluation, null before the first one.
	EvaluatedAt *time.Time `json:"evaluatedAt"`
}

// ControllerState is the state of the controller of a fan, keyed by the fan's id. State has the same values as
// GET /controller/ and the fan2go_controller_state metric (e.g. "running", "stopped"). The set of states is open:
// new releases can add states, clients handle states they don't know (e.g. show them as they are).
type ControllerState struct {
	State string `json:"state"`
	// Since is when the controller entered State, null if it has never been started.
	Since *time.Time `json:"since"`
	// Error is why the controller is in a failure state or stopped, empty otherwise.
	Error string `json:"error"`
}

// Values is the data of an EventValues event: the changing values of the items. An item that is missing from a
// values event keeps its last value: a daemon can leave out items whose values didn't change or weren't read.
type Values struct {
	// Generation and Seq are those of Snapshot.
	Generation string `json:"generation"`
	Seq        uint64 `json:"seq"`
	// Time is when the values were read, at the end of the control cycle Seq.
	Time time.Time `json:"time"`

	Fans        map[string]FanValues       `json:"fans"`
	Sensors     map[string]SensorValues    `json:"sensors"`
	Curves      map[string]CurveValues     `json:"curves"`
	Controllers map[string]ControllerState `json:"controllers"`
}

// WarningEntry is a problem fan2go currently detects about an item, as in GET /warnings/.
type WarningEntry struct {
	// Kind is the kind of the item: "fan", "sensor" or "curve" today. The set is open: new releases can add kinds
	// (e.g. warnings about the config), clients ignore or show as is what they don't know.
	Kind string `json:"kind"`
	// ID is the id of the item, empty for warnings that aren't about a single item.
	ID string `json:"id"`
	// Code is a stable identifier to match on (e.g. "flatRpmCurve"). Existing codes don't change, new ones can be
	// added in any release.
	Code string `json:"code"`
	// Message is meant for humans and can change in any release.
	Message string `json:"message"`
}

// History are the values the daemon recorded before the client connected, one entry per control cycle, oldest
// first. It is sent once, right after the snapshot.
//
// The daemon records the values of the last minutes while at least one client is connected (it does no work
// without clients), so the times can have gaps. A config reload starts a new history. The values of a cycle in
// Times[i] are at index i of every series; all series have the same length as Times. A value that was missing or
// not a finite number in a cycle is null (nil), like a value the item doesn't have: a gap in the series, not 0. The last entry can be the same cycle as
// the snapshot.
// The daemon keeps the event below 8 MiB: with many items or a short tick rate, it covers less time.
type History struct {
	Generation string      `json:"generation"`
	Times      []time.Time `json:"times"`

	Fans    map[string]FanSeries    `json:"fans"`
	Sensors map[string]SensorSeries `json:"sensors"`
	Curves  map[string]CurveSeries  `json:"curves"`
}

// FanSeries are the recorded values of a fan, see History.
type FanSeries struct {
	Pwm          []*int     `json:"pwm"`
	TargetPwm    []*int     `json:"targetPwm"`
	Rpm          []*int     `json:"rpm"`
	RpmMovingAvg []*float64 `json:"rpmMovingAvg"`
}

// SensorSeries are the recorded values of a sensor (SensorValues.Value), see History.
type SensorSeries struct {
	Value []*float64 `json:"value"`
}

// CurveSeries are the recorded values of a curve (CurveValues.Value), see History.
type CurveSeries struct {
	Value []*float64 `json:"value"`
}
