package api

import (
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/warnings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateGolden = flag.Bool("update", false, "update the golden files in testdata/")

func intPtr(v int) *int { return &v }

func floatPtr(v float64) *float64 { return &v }

// createTestRegistry creates a registry with one fan, sensor and curve of every type
// (except nvidia, which needs hardware), all in a fixed state.
func createTestRegistry(t testing.TB) *registry.Registry {
	t.Helper()
	reg := registry.NewRegistry()

	enabled := configuration.DefaultTrueBool{Optional: configuration.Optional[bool]{Value: false, Present: true}}
	reg.RegisterFan(&fans.HwMonFan{
		Label:        "hwmon_fan",
		Index:        1,
		RpmMovingAvg: floatPtr(1234.5),
		Config: configuration.FanConfig{
			ID:        "hwmon_fan",
			Curve:     "linear_curve",
			NeverStop: true,
			MinPwm:    intPtr(30),
			SanityCheck: configuration.SanityCheckConfig{
				PwmValueChangedByThirdParty: configuration.PwmValueChangedByThirdPartyConfig{Enabled: enabled},
			},
			KickStart: &configuration.KickStartConfig{Duration: configuration.UnitDuration(1500 * time.Millisecond)},
			ControlAlgorithm: &configuration.ControlAlgorithmConfig{
				Direct: &configuration.DirectControlAlgorithmConfig{TimeConstant: configuration.UnitDuration(2 * time.Second)},
			},
			HwMon: &configuration.HwMonFanConfig{
				Platform:      "nct6798-isa-0290",
				Index:         1,
				RpmChannel:    1,
				PwmChannel:    1,
				SysfsPath:     "/sys/class/hwmon/hwmon4",
				RpmInputPath:  "/sys/class/hwmon/hwmon4/fan1_input",
				PwmPath:       "/sys/class/hwmon/hwmon4/pwm1",
				PwmEnablePath: "/sys/class/hwmon/hwmon4/pwm1_enable",
				HwmonName:     "nct6798",
				Modalias:      "platform:nct6775",
			},
		},
		MinPwm:       intPtr(30),
		StartPwm:     intPtr(40),
		MaxPwm:       intPtr(250),
		FanCurveData: &map[int]float64{0: 0, 128: 900.5, 255: 1800},
		Rpm:          intPtr(1200),
		Pwm:          intPtr(128),
	})
	reg.RegisterFan(&fans.FileFan{
		Config: configuration.FanConfig{
			ID:    "file_fan",
			Curve: "pid_curve",
			File:  &configuration.FileFanConfig{Path: "/tmp/file_fan_pwm", RpmPath: "/tmp/file_fan_rpm"},
		},
		Pwm: intPtr(100),
		Rpm: intPtr(1000),
	})
	reg.RegisterFan(&fans.CmdFan{
		Config: configuration.FanConfig{
			ID:    "cmd_fan",
			Curve: "function_curve",
			Cmd: &configuration.CmdFanConfig{
				SetPwm: &configuration.ExecConfig{Exec: "/usr/bin/setpwm", Args: []string{"%pwm%"}},
				GetPwm: &configuration.ExecConfig{Exec: "/usr/bin/getpwm"},
				GetRpm: &configuration.ExecConfig{Exec: "/usr/bin/getrpm", Args: []string{"-a"}},
			},
		},
		Pwm: intPtr(50),
		Rpm: intPtr(500),
	})

	reg.RegisterSensor(&sensors.HwmonSensor{
		Label:     "Package id 0",
		Index:     1,
		Channel:   1,
		Input:     "/sys/class/hwmon/hwmon2/temp1_input",
		Max:       100000,
		Min:       0,
		Config:    configuration.SensorConfig{ID: "hwmon_sensor", HwMon: &configuration.HwMonSensorConfig{Platform: "coretemp", Index: 1, Channel: 1, TempInput: "/sys/class/hwmon/hwmon2/temp1_input"}},
		MovingAvg: 45250.5,
	})
	fileSensor := &sensors.FileSensor{
		Config:    configuration.SensorConfig{ID: "file_sensor", File: &configuration.FileSensorConfig{Path: "/tmp/file_sensor"}},
		MovingAvg: 40000,
	}
	// a reading long ago (so it is stale at any time the test runs), followed by failed readings
	fileSensor.RecordReading(sensors.Reading{Value: 40000, Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)})
	fileSensor.RecordFailure()
	fileSensor.RecordFailure()
	reg.RegisterSensor(fileSensor)
	reg.RegisterSensor(&sensors.CmdSensor{
		Name:      "cmd",
		Config:    configuration.SensorConfig{ID: "cmd_sensor", Cmd: &configuration.CmdSensorConfig{Exec: "/usr/bin/temp", Args: []string{"--json"}}},
		MovingAvg: 38000,
	})
	reg.RegisterSensor(&sensors.DiskSensor{
		Config:    configuration.SensorConfig{ID: "disk_sensor", Disk: &configuration.DiskSensorConfig{Device: "/dev/sda"}},
		MovingAvg: 35000,
	})

	curveConfigs := []configuration.CurveConfig{
		{ID: "linear_curve", Linear: &configuration.LinearCurveConfig{Sensor: "hwmon_sensor", Min: 30, Max: 80, Steps: map[int]float64{30: 0, 80: 255}}},
		{ID: "staircase_curve", Staircase: &configuration.StaircaseCurveConfig{Sensor: "file_sensor", Hysteresis: configuration.HysteresisConfig{Down: 2}, Steps: map[int]float64{40: 100, 60: 200}}},
		{ID: "pid_curve", PID: &configuration.PidCurveConfig{Sensor: "cmd_sensor", SetPoint: 60, P: 0.03, I: 0.002, D: 0.0005}},
		{ID: "function_curve", Function: &configuration.FunctionCurveConfig{Type: configuration.FunctionMaximum, Curves: []string{"linear_curve", "staircase_curve"}}},
	}
	for i, config := range curveConfigs {
		curve, err := curves.NewSpeedCurve(config)
		require.NoError(t, err)
		curve.(interface{ SetValue(float64) }).SetValue(float64(10 * (i + 1)))
		reg.RegisterCurve(curve)
	}

	reg.RegisterFanController(&fakeFanController{status: status.Status{
		FanId: "hwmon_fan", State: status.StateRunning, Since: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
	}, targetPwm: intPtr(120)})
	reg.RegisterFanController(&fakeFanController{status: status.Status{
		FanId: "file_fan", State: status.StateSensorFailureMax, Since: time.Date(2024, 1, 2, 3, 4, 6, 0, time.UTC),
		Error: "curve pid_curve: sensor cmd_sensor: sensor value is stale: no successful reading yet",
	}})
	reg.RegisterFanController(&fakeFanController{status: status.Status{FanId: "cmd_fan", State: status.StateStopped}})

	reg.Warnings().Set(warnings.KindFan, "hwmon_fan", warnings.CodeFlatRpmCurve, "RPM stays at ~1800 across the whole PWM range.")

	return reg
}

// fakeFanController returns a fixed status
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

func get(t *testing.T, handler http.Handler, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// The REST API is consumed by external tools, so its JSON output must not change shape unintentionally.
// Update the golden files with -update, and review the diff.
func TestRestApi_JsonOutputMatchesGoldenFiles(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)

	for _, path := range []string{
		"/fan/", "/fan/hwmon_fan/", "/fan/file_fan/", "/fan/cmd_fan/",
		"/sensor/", "/sensor/hwmon_sensor/", "/sensor/file_sensor/", "/sensor/cmd_sensor/", "/sensor/disk_sensor/",
		"/curve/", "/curve/linear_curve/", "/curve/staircase_curve/", "/curve/pid_curve/", "/curve/function_curve/",
		"/controller/", "/controller/hwmon_fan/", "/controller/file_fan/", "/controller/cmd_fan/",
		"/warnings/",
		"/fan/unknown/", "/controller/unknown/",
	} {
		t.Run(path, func(t *testing.T) {
			code, body := get(t, rest, path)

			name := strings.ReplaceAll(strings.Trim(path, "/"), "/", "_") + ".json"
			golden := filepath.Join("testdata", name)
			if *updateGolden {
				require.NoError(t, os.MkdirAll("testdata", 0755))
				require.NoError(t, os.WriteFile(golden, []byte(body), 0644))
			}
			expected, err := os.ReadFile(golden)
			require.NoError(t, err)

			if strings.HasSuffix(path, "/unknown/") {
				assert.Equal(t, http.StatusNotFound, code)
			} else {
				assert.Equal(t, http.StatusOK, code)
			}
			assert.Equal(t, string(expected), body)
		})
	}
}

// All object keys are camelCase: no Go field names leak into the API.
func TestRestApi_JsonKeysAreCamelCase(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)
	for _, path := range []string{"/fan/", "/sensor/", "/curve/", "/controller/", "/warnings/"} {
		t.Run(path, func(t *testing.T) {
			code, body := get(t, rest, path)
			require.Equal(t, http.StatusOK, code)
			var value any
			require.NoError(t, json.Unmarshal([]byte(body), &value))
			for _, key := range objectKeys(value) {
				assert.False(t, unicode.IsUpper([]rune(key)[0]), "key %q is not camelCase", key)
			}
		})
	}
}

// objectKeys returns the keys of all JSON objects in value, recursively.
func objectKeys(value any) []string {
	var keys []string
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			keys = append(keys, key)
			keys = append(keys, objectKeys(child)...)
		}
	case []any:
		for _, child := range v {
			keys = append(keys, objectKeys(child)...)
		}
	}
	return keys
}

// Clients written for fan2go 0.16 decode the hwmon paths into Go fields without json tags (e.g. fan2go-tui), which
// encoding/json matches case-insensitively, so they still get the values after the keys became camelCase.
func TestRestApi_HwmonPathsDecodeIntoClientsOf016(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)

	_, body := get(t, rest, "/fan/hwmon_fan/")
	var fan struct {
		Config struct {
			HwMon struct {
				SysfsPath     string
				RpmInputPath  string
				PwmPath       string
				PwmEnablePath string
			} `json:"hwMon"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &fan))
	assert.Equal(t, "/sys/class/hwmon/hwmon4", fan.Config.HwMon.SysfsPath)
	assert.Equal(t, "/sys/class/hwmon/hwmon4/fan1_input", fan.Config.HwMon.RpmInputPath)
	assert.Equal(t, "/sys/class/hwmon/hwmon4/pwm1", fan.Config.HwMon.PwmPath)
	assert.Equal(t, "/sys/class/hwmon/hwmon4/pwm1_enable", fan.Config.HwMon.PwmEnablePath)

	_, body = get(t, rest, "/sensor/hwmon_sensor/")
	var sensor struct {
		Config struct {
			HwMon struct {
				TempInput string
			} `json:"hwMon"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &sensor))
	assert.Equal(t, "/sys/class/hwmon/hwmon2/temp1_input", sensor.Config.HwMon.TempInput)
}

// All durations are integer nanoseconds, the format of fan2go 0.16, also those added in 1.0.
func TestRestApi_DurationsAreNanoseconds(t *testing.T) {
	_, body := get(t, CreateRestService(createTestRegistry(t), nil), "/fan/hwmon_fan/")
	var fan struct {
		Config struct {
			KickStart struct {
				Duration json.Number `json:"duration"`
			} `json:"kickStart"`
			ControlAlgorithm struct {
				Direct struct {
					TimeConstant json.Number `json:"timeConstant"`
				} `json:"direct"`
			} `json:"controlAlgorithm"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &fan))
	assert.Equal(t, json.Number("1500000000"), fan.Config.KickStart.Duration)
	assert.Equal(t, json.Number("2000000000"), fan.Config.ControlAlgorithm.Direct.TimeConstant)
}

// Optional config bools (sanity checks) show their effective value, not the internal fields of the config type.
func TestRestApi_FanConfigShowsEffectiveSanityCheckValues(t *testing.T) {
	code, body := get(t, CreateRestService(createTestRegistry(t), nil), "/fan/file_fan/")
	require.Equal(t, http.StatusOK, code)

	assert.NotContains(t, body, `"Present"`)
	assert.NotContains(t, body, `"RuntimeOverride"`)

	var fan struct {
		Config struct {
			SanityCheck map[string]struct {
				Enabled bool `json:"enabled"`
			} `json:"sanityCheck"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &fan))
	// unset in the config, so enabled by default
	for _, check := range []string{"pwmValueChangedByThirdParty", "fanModeChangedByThirdParty", "fanStalled"} {
		require.Contains(t, fan.Config.SanityCheck, check)
		assert.True(t, fan.Config.SanityCheck[check].Enabled, check)
	}
	assert.Contains(t, body, `"enabled": true`)
}

// The monitors and fan controllers update sensors, fans and curves while the API serializes them.
func TestRestApi_ConcurrentUpdatesDuringGet(t *testing.T) {
	reg := createTestRegistry(t)
	rest := CreateRestService(reg, nil)

	sensor, _ := reg.GetSensor("file_sensor")
	fan, _ := reg.GetFan("hwmon_fan")
	staircase, _ := reg.GetCurve("staircase_curve")

	const iterations = 50
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			sensor.SetMovingAvg(float64(i))
			fan.SetRpmAvg(float64(i))
			fan.SetMinPwm(i%100, true)
			_ = fan.AttachFanRpmCurveData(&map[int]float64{0: 0, 255: float64(i)})
			_, _ = staircase.Evaluate()
			reg.Warnings().Set(warnings.KindFan, "hwmon_fan", warnings.CodeFlatRpmCurve, "flat")
			reg.Warnings().Clear(warnings.KindFan, "hwmon_fan", warnings.CodeFlatRpmCurve)
		}
	}()

	for i := 0; i < iterations; i++ {
		for _, path := range []string{"/sensor/", "/sensor/file_sensor/", "/fan/", "/fan/hwmon_fan/", "/curve/", "/curve/staircase_curve/", "/warnings/"} {
			code, _ := get(t, rest, path)
			assert.Equal(t, http.StatusOK, code)
		}
	}
	close(stop)
	wg.Wait()
	// THEN (no race reported)
}

// The API is read-only: write methods on the resource paths are rejected.
func TestRestApi_WriteMethodsAreNotAllowed(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/fan/"}, {http.MethodDelete, "/fan/hwmon_fan/"},
		{http.MethodPost, "/sensor/"}, {http.MethodDelete, "/sensor/file_sensor/"},
		{http.MethodPost, "/curve/"}, {http.MethodDelete, "/curve/linear_curve/"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			rest.ServeHTTP(rec, req)
			decodeProblem(t, http.StatusMethodNotAllowed, rec.Body.String())
			assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		})
	}
}

// problem is an RFC 9457 problem detail, the body of every error.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

// decodeProblem decodes an error body and checks its status and title.
func decodeProblem(t *testing.T, status int, body string) problem {
	t.Helper()
	var result problem
	require.NoError(t, json.Unmarshal([]byte(body), &result), body)
	assert.Equal(t, status, result.Status)
	assert.Equal(t, http.StatusText(status), result.Title)
	assert.Equal(t, "about:blank", result.Type)
	return result
}

// Errors of the API and of echo have the same shape: an unknown id, an unknown path and an internal error.
func TestRestApi_ErrorsAreProblemDetails(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)
	rest.GET("/fail/", func(c *echo.Context) error { return errors.New("secret detail") })

	code, body := get(t, rest, "/fan/unknown/")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "No item with id 'unknown' found", decodeProblem(t, http.StatusNotFound, body).Detail)

	code, body = get(t, rest, "/nothing/here/")
	assert.Equal(t, http.StatusNotFound, code)
	decodeProblem(t, http.StatusNotFound, body)

	code, body = get(t, rest, "/fail/")
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.Empty(t, decodeProblem(t, http.StatusInternalServerError, body).Detail, "internal details are only logged")
}

// Every fan type has the same fields, with null for the values it doesn't have.
func TestRestApi_AllFanTypesHaveTheSameFields(t *testing.T) {
	rest := CreateRestService(createTestRegistry(t), nil)
	code, body := get(t, rest, "/fan/")
	require.Equal(t, http.StatusOK, code)
	var all map[string]map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &all))
	require.Len(t, all, 3)

	keys := func(fields map[string]json.RawMessage) []string {
		var result []string
		for key := range fields {
			result = append(result, key)
		}
		slices.Sort(result)
		return result
	}
	expected := []string{"config", "fanCurveData", "label", "maxPwm", "minPwm", "pwm", "quirks", "rpm", "rpmMovingAvg",
		"startPwm", "targetPwm", "warnings"}
	for id, fields := range all {
		assert.Equal(t, expected, keys(fields), id)
	}
	assert.Equal(t, "null", string(all["file_fan"]["targetPwm"]), "no target while not controlled")
	assert.Equal(t, "120", string(all["hwmon_fan"]["targetPwm"]))
}

// simulatedMaxRpm reaches clients in the config of the fan, for them to estimate the RPM of a fan without RPM sensor.
func TestRestApi_FanConfigHasSimulatedMaxRpm(t *testing.T) {
	reg := registry.NewRegistry()
	reg.RegisterFan(&fans.CmdFan{
		Config: configuration.FanConfig{
			ID: "cmd_fan", Curve: "c", SimulatedMaxRpm: 1500,
			Cmd: &configuration.CmdFanConfig{SetPwm: &configuration.ExecConfig{Exec: "/usr/bin/setpwm"}},
		},
		Pwm: intPtr(128),
	})
	code, body := get(t, CreateRestService(reg, nil), "/fan/cmd_fan/")
	require.Equal(t, http.StatusOK, code)

	var fan struct {
		Config map[string]json.RawMessage `json:"config"`
		Rpm    *int                       `json:"rpm"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &fan))
	assert.Equal(t, "1500", string(fan.Config["simulatedMaxRpm"]))
	assert.Nil(t, fan.Rpm)
}

// A fan with a known hardware quirks entry shows its id and version.
func TestRestApi_FanShowsItsKnownQuirks(t *testing.T) {
	reg := registry.NewRegistry()
	fan, err := fans.NewFan(configuration.FanConfig{ID: "pump", Curve: "c", HwMon: &configuration.HwMonFanConfig{HwmonName: "thinkpad"}})
	require.NoError(t, err)
	entry := fans.KnownQuirksOf(fan)
	require.NotNil(t, entry)
	reg.RegisterFan(fan)

	code, body := get(t, CreateRestService(reg, nil), "/fan/pump/")

	require.Equal(t, http.StatusOK, code)
	var result struct {
		Quirks *quirksJson `json:"quirks"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &result))
	assert.Equal(t, &quirksJson{ID: "thinkpad", Version: entry.Version}, result.Quirks)
}
