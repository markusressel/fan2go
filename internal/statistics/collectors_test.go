package statistics

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeFan only implements what the collectors may use. Any other method, e.g. a hardware read
// like GetPwm or GetRpm, panics because the embedded interface is nil.
type fakeFan struct {
	fans.Fan
	id       string
	readings fans.LastReadings
}

func (f *fakeFan) GetId() string                   { return f.id }
func (f *fakeFan) LastReadings() fans.LastReadings { return f.readings }

// fakeFanController only implements what the fan collector may use
type fakeFanController struct {
	controller.FanController
	targetPwm *int
	fanId     string
	state     status.State
}

func (c *fakeFanController) GetTargetPwm() (int, bool) {
	if c.targetPwm == nil {
		return 0, false
	}
	return *c.targetPwm, true
}

func (c *fakeFanController) GetFanId() string { return c.fanId }

func (c *fakeFanController) GetStatus() status.Status {
	return status.Status{FanId: c.fanId, State: c.state}
}

// fakeSensor only implements what the sensor collector may use. GetValue (a hardware read) panics.
type fakeSensor struct {
	sensors.Sensor
	id        string
	movingAvg float64
	status    sensors.ReadingStatus
}

func (s *fakeSensor) GetId() string                           { return s.id }
func (s *fakeSensor) GetMovingAvg() float64                   { return s.movingAvg }
func (s *fakeSensor) GetReadingStatus() sensors.ReadingStatus { return s.status }

// fakeCurve only implements what the curve collector may use. Evaluate panics.
type fakeCurve struct {
	curves.SpeedCurve
	id     string
	result curves.CurveResult
}

func (c *fakeCurve) GetId() string                     { return c.id }
func (c *fakeCurve) CurrentResult() curves.CurveResult { return c.result }

func TestFanCollector_UsesTheValuesOfTheApisWithoutHardwareReads(t *testing.T) {
	// GIVEN
	pwm, target, rpm, rpmAvg := 120, 100, 1200, 1234.5
	collector := NewFanCollector(map[fans.Fan]controller.FanController{
		&fakeFan{id: "all", readings: fans.LastReadings{Pwm: &pwm, Rpm: &rpm, RpmMovingAvg: &rpmAvg}}: &fakeFanController{targetPwm: &target},
		// no PWM readback and no RPM sensor, not controlled by fan2go (yet): nothing to export
		&fakeFan{id: "none"}: &fakeFanController{},
	})

	// WHEN / THEN
	expected := `
# HELP fan2go_fan_pwm PWM value the fan reported when it was read last (raw value, after the pwmMap), not exported if the fan can't report it
# TYPE fan2go_fan_pwm gauge
fan2go_fan_pwm{id="all"} 120
# HELP fan2go_fan_target_pwm PWM value fan2go last chose for the fan (target value, before the pwmMap, like minPwm and maxPwm), not exported while fan2go doesn't control the fan
# TYPE fan2go_fan_target_pwm gauge
fan2go_fan_target_pwm{id="all"} 100
# HELP fan2go_fan_rpm RPM value the fan reported when it was read last, not exported if the fan has no RPM sensor
# TYPE fan2go_fan_rpm gauge
fan2go_fan_rpm{id="all"} 1200
# HELP fan2go_fan_rpm_moving_avg Moving average of the RPM value of the fan (rpmRollingWindowSize), which fan2go uses, not exported if the fan has no RPM sensor
# TYPE fan2go_fan_rpm_moving_avg gauge
fan2go_fan_rpm_moving_avg{id="all"} 1234.5
`
	assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected)))
}

func TestSensorCollector_UsesMovingAverageWithoutHardwareReads(t *testing.T) {
	// GIVEN
	now := time.Unix(1700000000, 0)
	clock := util.NewFakeClock(now)
	configuration.CurrentConfig.SensorStaleTimeout = nil
	staleTimeout := configuration.CurrentConfig.GetSensorStaleTimeout()
	collector := NewSensorCollector([]sensors.Sensor{
		&fakeSensor{id: "fresh", movingAvg: 45250, status: sensors.ReadingStatus{
			LastReading: sensors.Reading{Value: 45000, Time: now.Add(-time.Second)}, HasReading: true,
		}},
		// the last reading is too old, and the sensor failed since then
		&fakeSensor{id: "stale", movingAvg: 50000, status: sensors.ReadingStatus{
			LastReading: sensors.Reading{Value: 50000, Time: now.Add(-staleTimeout - time.Millisecond)}, HasReading: true,
			ConsecutiveFailures: 3, TotalFailures: 5,
		}},
		// never read successfully: no value (instead of 0), and no timestamp
		&fakeSensor{id: "never_read", status: sensors.ReadingStatus{ConsecutiveFailures: 2, TotalFailures: 2}},
	})
	collector.clock = clock

	// WHEN / THEN
	expected := fmt.Sprintf(`
# HELP fan2go_sensor_value Current value of the sensor (moving average), not exported until the first successful reading
# TYPE fan2go_sensor_value gauge
fan2go_sensor_value{id="fresh"} 45250
fan2go_sensor_value{id="stale"} 50000
# HELP fan2go_sensor_stale 1 if the value of the sensor is stale (no successful reading yet, or the last one is older than sensorStaleTimeout), so the curves using it fail; 0 otherwise
# TYPE fan2go_sensor_stale gauge
fan2go_sensor_stale{id="fresh"} 0
fan2go_sensor_stale{id="never_read"} 1
fan2go_sensor_stale{id="stale"} 1
# HELP fan2go_sensor_last_reading_timestamp_seconds Unix time of the last successful reading of the sensor, not exported until the first one
# TYPE fan2go_sensor_last_reading_timestamp_seconds gauge
fan2go_sensor_last_reading_timestamp_seconds{id="fresh"} 1.699999999e+09
fan2go_sensor_last_reading_timestamp_seconds{id="stale"} %v
# HELP fan2go_sensor_read_failures_total Number of failed readings of the sensor since it was created (start or config reload)
# TYPE fan2go_sensor_read_failures_total counter
fan2go_sensor_read_failures_total{id="fresh"} 0
fan2go_sensor_read_failures_total{id="never_read"} 2
fan2go_sensor_read_failures_total{id="stale"} 5
`, float64(now.Add(-staleTimeout-time.Millisecond).UnixNano())/1e9)
	assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected)))
}

func TestSensorCollector_StaleExactlyAtTimeout(t *testing.T) {
	// GIVEN: a reading exactly sensorStaleTimeout old, which the curves still accept
	now := time.Unix(1700000000, 0)
	configuration.CurrentConfig.SensorStaleTimeout = nil
	staleTimeout := configuration.CurrentConfig.GetSensorStaleTimeout()
	collector := NewSensorCollector([]sensors.Sensor{
		&fakeSensor{id: "s", status: sensors.ReadingStatus{LastReading: sensors.Reading{Time: now.Add(-staleTimeout)}, HasReading: true}},
	})
	collector.clock = util.NewFakeClock(now)

	// WHEN / THEN
	expected := `
# HELP fan2go_sensor_stale 1 if the value of the sensor is stale (no successful reading yet, or the last one is older than sensorStaleTimeout), so the curves using it fail; 0 otherwise
# TYPE fan2go_sensor_stale gauge
fan2go_sensor_stale{id="s"} 0
`
	assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected), "fan2go_sensor_stale"))
}

func TestCurveCollector_OmitsValueWhileTheCurveFails(t *testing.T) {
	// GIVEN
	at := time.Unix(1700000000, 0)
	collector := NewCurveCollector([]curves.SpeedCurve{
		&fakeCurve{id: "ok", result: curves.CurveResult{Value: 128, EvaluatedAt: at}},
		// the value is the last successful one, which doesn't control the fans anymore
		&fakeCurve{id: "failing", result: curves.CurveResult{Value: 80, Err: sensors.ErrSensorStale, EvaluatedAt: at}},
		&fakeCurve{id: "not_evaluated", result: curves.CurveResult{Err: curves.ErrCurveNotEvaluated}},
	})

	// WHEN / THEN
	expected := `
# HELP fan2go_curve_value Current value of the curve, not exported while the last evaluation failed (see fan2go_curve_failing) or before the first one
# TYPE fan2go_curve_value gauge
fan2go_curve_value{id="ok"} 128
# HELP fan2go_curve_failing 1 if the last evaluation of the curve failed (e.g. a sensor is stale), so the fans using it apply their onSensorFailure action; 0 otherwise. Not exported before the first evaluation
# TYPE fan2go_curve_failing gauge
fan2go_curve_failing{id="failing"} 1
fan2go_curve_failing{id="ok"} 0
`
	assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected)))
}

func TestControllerCollector_ExportsTheStateAsEnum(t *testing.T) {
	// GIVEN
	collector := NewControllerCollector([]controller.FanController{
		&fakeFanController{fanId: "a", state: status.StateSensorFailureRestored},
	})

	// WHEN / THEN: exactly the current state is 1
	expected := `
# HELP fan2go_controller_state State of the fan controller: 1 for the current state, 0 for all others (stopped, initializing, waitingForSensors, running, sensorFailureMax, sensorFailureRestored, stoppedPwmWriteFailed, stoppedStalled, stoppedError)
# TYPE fan2go_controller_state gauge
fan2go_controller_state{id="a",state="initializing"} 0
fan2go_controller_state{id="a",state="running"} 0
fan2go_controller_state{id="a",state="sensorFailureMax"} 0
fan2go_controller_state{id="a",state="sensorFailureRestored"} 1
fan2go_controller_state{id="a",state="stopped"} 0
fan2go_controller_state{id="a",state="stoppedError"} 0
fan2go_controller_state{id="a",state="stoppedPwmWriteFailed"} 0
fan2go_controller_state{id="a",state="stoppedStalled"} 0
fan2go_controller_state{id="a",state="waitingForSensors"} 0
`
	assert.NoError(t, testutil.CollectAndCompare(collector, strings.NewReader(expected)))
}

func TestControllerCollector_DescribesAllMetrics(t *testing.T) {
	// GIVEN a pedantic registry, which fails for metrics that were not described
	fanController := controller.NewFanController(nil, &fakeFan{id: "fan"}, nil, nil, 0, false)
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(NewControllerCollector([]controller.FanController{fanController})))

	// WHEN
	families, err := registry.Gather()

	// THEN
	require.NoError(t, err)
	var names []string
	for _, family := range families {
		names = append(names, family.GetName())
	}
	assert.ElementsMatch(t, []string{
		"fan2go_controller_unexpected_pwm_values_total",
		"fan2go_controller_pwm_read_glitches_total",
		"fan2go_controller_pwm_restores_total",
		"fan2go_controller_control_mode_read_glitches_total",
		"fan2go_controller_min_pwm_increases_total",
		"fan2go_controller_min_pwm_offset",
		"fan2go_controller_stalls_total",
		"fan2go_controller_kick_starts_total",
		"fan2go_controller_failed_kick_starts_total",
		"fan2go_controller_kick_start_pwm",
		"fan2go_controller_state",
	}, names)
}

func TestCollectors_PassPedanticRegistry(t *testing.T) {
	collectors := map[string]prometheus.Collector{
		"fan": NewFanCollector(map[fans.Fan]controller.FanController{
			&fakeFan{id: "fan", readings: allReadings()}: &fakeFanController{targetPwm: allReadings().Pwm},
		}),
		"sensor": NewSensorCollector([]sensors.Sensor{&fakeSensor{id: "sensor", movingAvg: 40000, status: sensors.ReadingStatus{
			LastReading: sensors.Reading{Time: time.Now()}, HasReading: true, TotalFailures: 1,
		}}}),
		"curve": NewCurveCollector([]curves.SpeedCurve{
			&fakeCurve{id: "ok", result: curves.CurveResult{Value: 1}},
			&fakeCurve{id: "failing", result: curves.CurveResult{Err: sensors.ErrSensorStale}},
		}),
		"controller": NewControllerCollector([]controller.FanController{controller.NewFanController(nil, &fakeFan{id: "fan"}, nil, nil, 0, false)}),
	}
	for name, collector := range collectors {
		t.Run(name, func(t *testing.T) {
			registry := prometheus.NewPedanticRegistry()
			require.NoError(t, registry.Register(collector))
			_, err := registry.Gather()
			assert.NoError(t, err)
		})
	}
}

// allReadings returns readings with every value of a fan.
func allReadings() fans.LastReadings {
	pwm, rpm, rpmAvg := 120, 1000, 1000.0
	return fans.LastReadings{Pwm: &pwm, Rpm: &rpm, RpmMovingAvg: &rpmAvg}
}

// metricInfo is the name, type and label names of a metric
type metricInfo struct {
	name   string
	typ    string
	labels []string
}

// gatherAllMetrics gathers the metrics of all collectors, with objects that export every metric.
func gatherAllMetrics(t *testing.T) []metricInfo {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(NewFanCollector(map[fans.Fan]controller.FanController{
		&fakeFan{id: "fan", readings: allReadings()}: &fakeFanController{targetPwm: allReadings().Pwm},
	})))
	require.NoError(t, registry.Register(NewSensorCollector([]sensors.Sensor{&fakeSensor{id: "sensor", status: sensors.ReadingStatus{
		LastReading: sensors.Reading{Time: time.Now()}, HasReading: true,
	}}})))
	require.NoError(t, registry.Register(NewCurveCollector([]curves.SpeedCurve{
		&fakeCurve{id: "curve", result: curves.CurveResult{Value: 1}},
	})))
	require.NoError(t, registry.Register(NewControllerCollector([]controller.FanController{
		controller.NewFanController(nil, &fakeFan{id: "fan"}, nil, nil, 0, false),
	})))
	require.NoError(t, registry.Register(NewStreamCollector()))
	families, err := registry.Gather()
	require.NoError(t, err)
	var result []metricInfo
	for _, family := range families {
		info := metricInfo{name: family.GetName(), typ: family.GetType().String()}
		for _, label := range family.GetMetric()[0].GetLabel() {
			info.labels = append(info.labels, label.GetName())
		}
		result = append(result, info)
	}
	return result
}

// The names, types and labels of all metrics are part of the public interface (see RELEASING.md): changing one
// breaks dashboards and alerts. Update this list only together with upgrade notes.
func TestCollectors_MetricNamesTypesAndLabels(t *testing.T) {
	// WHEN
	metrics := gatherAllMetrics(t)

	// THEN
	var actual []string
	for _, metric := range metrics {
		actual = append(actual, fmt.Sprintf("%s %s {%s}", metric.name, metric.typ, strings.Join(metric.labels, ",")))
	}
	assert.ElementsMatch(t, []string{
		// since 0.16 (fan2go_fan_pwm was the raw value written, fan2go_fan_rpm the moving average)
		"fan2go_fan_pwm GAUGE {id}",
		"fan2go_fan_rpm GAUGE {id}",
		"fan2go_sensor_value GAUGE {id}",
		"fan2go_curve_value GAUGE {id}",
		// since 1.0
		"fan2go_fan_target_pwm GAUGE {id}",
		"fan2go_fan_rpm_moving_avg GAUGE {id}",
		"fan2go_controller_unexpected_pwm_values_total COUNTER {id}",
		"fan2go_controller_min_pwm_increases_total COUNTER {id}",
		"fan2go_controller_min_pwm_offset GAUGE {id}",
		"fan2go_sensor_stale GAUGE {id}",
		"fan2go_sensor_last_reading_timestamp_seconds GAUGE {id}",
		"fan2go_sensor_read_failures_total COUNTER {id}",
		"fan2go_curve_failing GAUGE {id}",
		"fan2go_controller_pwm_read_glitches_total COUNTER {id}",
		"fan2go_controller_pwm_restores_total COUNTER {id}",
		"fan2go_controller_control_mode_read_glitches_total COUNTER {id}",
		"fan2go_controller_stalls_total COUNTER {id}",
		"fan2go_controller_kick_starts_total COUNTER {id}",
		"fan2go_controller_failed_kick_starts_total COUNTER {id}",
		"fan2go_controller_kick_start_pwm GAUGE {id}",
		"fan2go_controller_state GAUGE {id,state}",
		"fan2go_stream_clients GAUGE {}",
		"fan2go_stream_events_total COUNTER {type}",
		"fan2go_stream_values_dropped_total COUNTER {}",
		"fan2go_stream_disconnects_total COUNTER {reason}",
		"fan2go_stream_encode_errors_total COUNTER {}",
		"fan2go_stream_rejected_total COUNTER {}",
	}, actual)
}

// Every metric name is snake_case, every counter ends in _total (the Prometheus convention), and no gauge has a
// name that sounds like a counter.
func TestCollectors_MetricNamesFollowConventions(t *testing.T) {
	// WHEN
	metrics := gatherAllMetrics(t)

	// THEN
	snakeCase := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for _, metric := range metrics {
		name := metric.name
		assert.Regexp(t, snakeCase, name)
		if metric.typ == "COUNTER" {
			assert.True(t, strings.HasSuffix(name, "_total"), "counter %s doesn't end in _total", name)
		} else {
			assert.False(t, strings.HasSuffix(name, "_total"), "%s ends in _total, but isn't a counter", name)
			assert.False(t, strings.HasSuffix(name, "_count") || strings.HasSuffix(name, "_error"),
				"%s sounds like a counter, but is a %s", name, metric.typ)
		}
	}
}
