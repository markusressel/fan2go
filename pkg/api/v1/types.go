// Package apiv1 is the public contract of the fan2go push API: the wire types of the event stream at
// GET /stream/ on the REST API port, and a client for it.
//
// The types are part of fan2go's semantic versioning: fields are only removed or renamed in a major release, new
// fields can be added in any release. They are independent of fan2go's internal structures. Config objects are passed
// on as raw JSON: they follow the config file keys (see the README, "Stability and formats").
//
// Units are the same as in the REST API: sensor values in the raw unit of the sensor (millidegrees Celsius for
// temperatures), PWM values 0-255, RPM in revolutions per minute, durations in integer nanoseconds and points in time
// as RFC 3339.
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
	// reconnecting, a different generation means that the items may have changed.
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
	Label string `json:"label,omitempty"`
	// Config is the fan's entry of the config file, as in the "config" field of GET /fan/<id>.
	Config json.RawMessage `json:"config"`

	MinPwm   int `json:"minPwm"`
	StartPwm int `json:"startPwm"`
	MaxPwm   int `json:"maxPwm"`
	// FanCurveData maps PWM values to the RPM measured at them (the fan's RPM curve), empty if not analyzed.
	FanCurveData map[int]float64 `json:"fanCurveData,omitempty"`

	FanValues
}

// FanValues are the values of a fan that change during control.
type FanValues struct {
	Pwm          int     `json:"pwm"`
	Rpm          int     `json:"rpm"`
	RpmMovingAvg float64 `json:"rpmMovingAvg"`
}

// FanUpdate is the data of an EventFan event.
type FanUpdate struct {
	ID  string `json:"id"`
	Fan Fan    `json:"fan"`
}

// Sensor is a configured sensor, keyed by its id.
type Sensor struct {
	Label string `json:"label,omitempty"`
	// Config is the sensor's entry of the config file, as in the "configuration" field of GET /sensor/<id>.
	Config json.RawMessage `json:"config"`

	SensorValues
}

// SensorValues are the values of a sensor that change during control.
type SensorValues struct {
	// Value is the moving average of the sensor's readings, in the sensor's raw unit.
	Value float64 `json:"value"`
	// LastReadingTime is the time of the last successful reading, zero before the first one.
	LastReadingTime     time.Time `json:"lastReadingTime,omitzero"`
	ConsecutiveFailures int       `json:"consecutiveFailures"`
	ReadFailures        int       `json:"readFailures"`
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
	// Value is the result of the last successful evaluation.
	Value float64 `json:"value"`
	// Error is why the last evaluation failed, empty if it succeeded.
	Error string `json:"error,omitempty"`
	// EvaluatedAt is the time of the last evaluation, zero before the first one.
	EvaluatedAt time.Time `json:"evaluatedAt,omitzero"`
}

// ControllerState is the state of the controller of a fan, keyed by the fan's id. State has the same values as
// GET /controller/ and the fan2go_controller_state metric (e.g. "running", "stopped").
type ControllerState struct {
	State string    `json:"state"`
	Since time.Time `json:"since,omitzero"`
	Error string    `json:"error,omitempty"`
}

// Values is the data of an EventValues event: the changing values of all items.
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
	// Kind is the kind of the item: "fan", "sensor" or "curve".
	Kind string `json:"kind"`
	ID   string `json:"id"`
	// Code is a stable identifier to match on (e.g. "flatRpmCurve").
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
// not a finite number in a cycle repeats the previous one. The last entry can be the same cycle as the snapshot.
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
	Pwm          []int     `json:"pwm"`
	Rpm          []int     `json:"rpm"`
	RpmMovingAvg []float64 `json:"rpmMovingAvg"`
}

// SensorSeries are the recorded values of a sensor (SensorValues.Value), see History.
type SensorSeries struct {
	Value []float64 `json:"value"`
}

// CurveSeries are the recorded values of a curve (CurveValues.Value), see History.
type CurveSeries struct {
	Value []float64 `json:"value"`
}
