package live

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"time"

	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/warnings"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// fanStatic is the data of a fan that only changes rarely (config at runtime, e.g. a disabled sanity check, the RPM
// curve after an analysis, the PWM limits derived from it). Changes are sent as fan events.
type fanStatic struct {
	label    string
	config   json.RawMessage
	minPwm   int
	startPwm int
	maxPwm   int
	// curveData is nil if the fan has no RPM curve data
	curveData map[int]float64
}

func (f fanStatic) equal(other fanStatic) bool {
	return f.label == other.label &&
		f.minPwm == other.minPwm && f.startPwm == other.startPwm && f.maxPwm == other.maxPwm &&
		bytes.Equal(f.config, other.config) &&
		maps.Equal(f.curveData, other.curveData)
}

// readFanStatic reads the static data of the fan through its accessors (they take the fan's lock, no I/O).
func readFanStatic(fan fans.Fan) (fanStatic, error) {
	// the same JSON as the "config" field of GET /fan/<id>: the fans marshal their config field as is
	config, err := json.Marshal(fan.GetConfig())
	if err != nil {
		return fanStatic{}, err
	}
	result := fanStatic{
		label:    fan.GetLabel(),
		config:   config,
		minPwm:   fan.GetMinPwm(),
		startPwm: fan.GetStartPwm(),
		maxPwm:   fan.GetMaxPwm(),
	}
	if curveData := fan.GetFanRpmCurveData(); curveData != nil && len(*curveData) > 0 {
		result.curveData = *curveData
	}
	return result, nil
}

func (f fanStatic) toApi(values apiv1.FanValues) apiv1.Fan {
	return apiv1.Fan{
		Label:        f.label,
		Config:       f.config,
		MinPwm:       f.minPwm,
		StartPwm:     f.startPwm,
		MaxPwm:       f.maxPwm,
		FanCurveData: f.curveData,
		FanValues:    values,
	}
}

func fanValues(fan fans.Fan) apiv1.FanValues {
	readings := fans.LastReadingsOf(fan)
	return apiv1.FanValues{Pwm: readings.Pwm, Rpm: readings.Rpm, RpmMovingAvg: readings.RpmMovingAvg}
}

func (h *Hub) sensorValues(sensor sensors.Sensor, now time.Time) apiv1.SensorValues {
	readingStatus := sensor.GetReadingStatus()
	result := apiv1.SensorValues{
		Value:               sensor.GetMovingAvg(),
		ConsecutiveFailures: readingStatus.ConsecutiveFailures,
		ReadFailures:        readingStatus.TotalFailures,
		Stale:               readingStatus.IsStale(now, h.opts.SensorStaleTimeout),
	}
	if readingStatus.HasReading {
		result.LastReadingTime = readingStatus.LastReading.Time
	}
	return result
}

func curveValues(curve curves.SpeedCurve) apiv1.CurveValues {
	result := curve.CurrentResult()
	values := apiv1.CurveValues{Value: result.Value, EvaluatedAt: result.EvaluatedAt}
	// like the REST API: no error before the first evaluation
	if result.Err != nil && !errors.Is(result.Err, curves.ErrCurveNotEvaluated) {
		values.Error = result.Err.Error()
	}
	return values
}

func controllerState(s status.Status) apiv1.ControllerState {
	return apiv1.ControllerState{State: string(s.State), Since: s.Since, Error: s.Error}
}

func warningEntries(entries []warnings.Entry) []apiv1.WarningEntry {
	result := make([]apiv1.WarningEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, apiv1.WarningEntry{
			Kind: string(entry.Kind), ID: entry.ID, Code: string(entry.Code), Message: entry.Message,
		})
	}
	return result
}

// curveConfig returns the JSON of the config of the curve, the same as the "config" field of GET /curve/<id>.
// The curves don't expose their config, but it doesn't change at runtime, and this is only used for snapshots.
func curveConfig(curve curves.SpeedCurve) (json.RawMessage, error) {
	data, err := json.Marshal(curve)
	if err != nil {
		return nil, err
	}
	var withConfig struct {
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(data, &withConfig); err != nil {
		return nil, err
	}
	return withConfig.Config, nil
}

// buildSnapshot returns the snapshot of all items at now, and the static data of the fans in it. Items whose
// config can't be encoded (can't happen) are left out. Must be called with workMu held.
func (h *Hub) buildSnapshot(now time.Time) (apiv1.Snapshot, map[string]fanStatic) {
	allFans := h.reg.Fans()
	allSensors := h.reg.Sensors()
	allCurves := h.reg.Curves()
	allControllers := h.reg.SnapshotFanControllers()

	snapshot := apiv1.Snapshot{
		Generation:  h.opts.Generation,
		Seq:         h.seq,
		Time:        now,
		Fans:        make(map[string]apiv1.Fan, len(allFans)),
		Sensors:     make(map[string]apiv1.Sensor, len(allSensors)),
		Curves:      make(map[string]apiv1.Curve, len(allCurves)),
		Controllers: make(map[string]apiv1.ControllerState, len(allControllers)),
		Warnings:    warningEntries(h.reg.Warnings().All()),
	}
	fanStatics := make(map[string]fanStatic, len(allFans))
	for id, fan := range allFans {
		static, err := readFanStatic(fan)
		if err != nil {
			continue
		}
		fanStatics[id] = static
		snapshot.Fans[id] = static.toApi(fanValues(fan))
	}
	for id, sensor := range allSensors {
		config, err := json.Marshal(sensor.GetConfig())
		if err != nil {
			continue
		}
		snapshot.Sensors[id] = apiv1.Sensor{
			Label:        sensor.GetLabel(),
			Config:       config,
			SensorValues: h.sensorValues(sensor, now),
		}
	}
	for id, curve := range allCurves {
		config, err := curveConfig(curve)
		if err != nil {
			continue
		}
		snapshot.Curves[id] = apiv1.Curve{Config: config, CurveValues: curveValues(curve)}
	}
	for id, fanController := range allControllers {
		snapshot.Controllers[id] = controllerState(fanController.GetStatus())
	}
	return snapshot, fanStatics
}

// readValues reads the values of all items into h.values. Must be called with workMu held.
func (h *Hub) readValues(now time.Time) {
	v := &h.values
	v.Seq = h.seq
	v.Time = now
	clear(v.Fans)
	clear(v.Sensors)
	clear(v.Curves)
	clear(v.Controllers)
	for id, fan := range h.reg.Fans() {
		v.Fans[id] = fanValues(fan)
	}
	for id, sensor := range h.reg.Sensors() {
		v.Sensors[id] = h.sensorValues(sensor, now)
	}
	for id, curve := range h.reg.Curves() {
		v.Curves[id] = curveValues(curve)
	}
	for id, fanController := range h.reg.SnapshotFanControllers() {
		v.Controllers[id] = controllerState(fanController.GetStatus())
	}
}

// encodeValues returns the encoded values event of the values read last (readValues). Must be called with workMu
// held.
func (h *Hub) encodeValues() ([]byte, error) {
	v := &h.values
	frame, err := encodeEvent(apiv1.EventValues, &v.Seq, v, h.frameSize)
	if err != nil {
		return nil, err
	}
	h.frameSize = len(frame)
	return frame, nil
}

// checkStatic sends a fan event for every fan whose static data changed, and a warnings event if the warnings
// changed, to all subscribers. Must be called with workMu held.
func (h *Hub) checkStatic(subscribers []*Subscription) {
	if version := h.reg.Warnings().Version(); version != h.warningsVersion {
		h.warningsVersion = version
		frame, err := encodeEvent(apiv1.EventWarnings, nil, warningEntries(h.reg.Warnings().All()), 0)
		if err == nil {
			for _, s := range subscribers {
				s.pushWarnings(frame)
			}
		}
	}

	if h.fanStatic == nil {
		h.fanStatic = map[string]fanStatic{}
	}
	for id, fan := range h.reg.Fans() {
		static, err := readFanStatic(fan)
		if err != nil {
			continue
		}
		if previous, exists := h.fanStatic[id]; exists && previous.equal(static) {
			continue
		}
		h.fanStatic[id] = static
		update := apiv1.FanUpdate{ID: id, Fan: static.toApi(fanValues(fan))}
		frame, err := encodeEvent(apiv1.EventFan, nil, update, 0)
		if err != nil {
			continue
		}
		for _, s := range subscribers {
			s.pushFan(id, frame)
		}
	}
}

// encodeEvent returns the text/event-stream encoding of an event: its type, its id (if not nil) and its data as
// JSON on one line. sizeHint is the expected size of the event.
func encodeEvent(eventType string, id *uint64, data any, sizeHint int) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(max(sizeHint, 256))
	buf.WriteString("event: ")
	buf.WriteString(eventType)
	buf.WriteByte('\n')
	if id != nil {
		buf.WriteString("id: ")
		buf.WriteString(strconv.FormatUint(*id, 10))
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	// Encode writes the JSON on one line (newlines in strings are escaped) followed by a newline
	if err := json.NewEncoder(&buf).Encode(data); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
