package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/control_loop"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/curves"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/sensors"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type MockSensor struct {
	sensors.ReadingTracker

	ID        string
	Name      string
	MovingAvg float64
}

func (sensor *MockSensor) GetId() string {
	return sensor.ID
}

func (sensor *MockSensor) GetLabel() string {
	return sensor.Name
}

func (sensor *MockSensor) GetConfig() configuration.SensorConfig {
	panic("not implemented")
}

func (sensor *MockSensor) GetValue() (result float64, err error) {
	return sensor.MovingAvg, nil
}

func (sensor *MockSensor) GetMovingAvg() (avg float64) {
	return sensor.MovingAvg
}

func (sensor *MockSensor) SetMovingAvg(avg float64) {
	sensor.MovingAvg = avg
}

type MockCurve struct {
	ID    string
	Value *float64
	Err   error
}

func (c MockCurve) GetId() string {
	return c.ID
}

func (c MockCurve) Evaluate() (value float64, err error) {
	if c.Err != nil {
		return 0, c.Err
	}
	return *c.Value, nil
}

func (c MockCurve) CurrentValue() float64 {
	if c.Value == nil {
		return 0
	}
	return *c.Value
}

// CurrentResult returns the value (or error) of the mock as if the curve evaluator had just evaluated it.
func (c MockCurve) CurrentResult() curves.CurveResult {
	value, err := c.Evaluate()
	return curves.CurveResult{Value: value, Err: err, EvaluatedAt: time.Unix(1, 0)}
}

// MockFan is safe for concurrent use: the RPM monitor and the update loop of a running
// controller access it from different goroutines.
type MockFan struct {
	ID                                           string
	ControlMode                                  fans.ControlMode
	PWM                                          int
	MinPWM                                       int
	MaxPWM                                       int
	RPM                                          int
	curveId                                      string
	shouldNeverStop                              bool
	sanityCheckFanModeChangedByThirdPartyEnabled bool
	useUnscaledCurveValues                       bool
	speedCurve                                   *map[int]float64
	PwmMap                                       *configuration.PwmMapConfig
	SetPwmToGetPwmMap                            *configuration.SetPwmToGetPwmMapConfig
	ControlModeConfig                            *configuration.ControlModeConfig
	PwmSetDelay                                  *time.Duration
	setPwmAlwaysFails                            bool
	onSensorFailure                              configuration.OnSensorFailureAction
	simulatedMaxRpm                              int
	noRpmSensor                                  bool
	// spinningRpmReads is the number of RPM reads that return 60 RPM (a slowly spinning fan) instead of RPM, so the
	// tach of the fan has been seen working (see tachIsCredible)
	spinningRpmReads int
	// sanity checks disabled at runtime via DisableSanityCheck
	disabledSanityChecks []fans.SanityCheck

	mu sync.Mutex
}

func (fan *MockFan) GetStartPwm() int {
	return 0
}

func (fan *MockFan) GetLabel() string {
	return "Mock Fan " + fan.GetId()
}

func (fan *MockFan) GetIndex() int {
	return 1
}

func (fan *MockFan) SetStartPwm(pwm int, force bool) {
	panic("not supported")
}

func (fan *MockFan) GetMinPwm() int {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.MinPWM
}

func (fan *MockFan) SetMinPwm(pwm int, force bool) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.MinPWM = pwm
}

func (fan *MockFan) GetMaxPwm() int {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.getMaxPwm()
}

func (fan *MockFan) getMaxPwm() int {
	if fan.MaxPWM == 0 { // test didn't set an explicit value, use default
		return fans.MaxPwmValue
	} else {
		return fan.MaxPWM
	}
}

func (fan *MockFan) SetMaxPwm(pwm int, force bool) {
	panic("not supported")
}

func (fan *MockFan) GetRpm() (int, error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.spinningRpmReads > 0 {
		fan.spinningRpmReads--
		return 60, nil
	}
	return fan.RPM, nil
}

func (fan *MockFan) GetRpmAvg() float64 {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return float64(fan.RPM)
}

func (fan *MockFan) SetRpmAvg(rpm float64) {
	_ = rpm
}

func (fan *MockFan) GetPwm() (result int, err error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.PWM, nil
}

func (fan *MockFan) SetPwm(pwm int) (err error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.setPwmAlwaysFails {
		return errors.New("write rejected by hardware")
	}
	fan.PWM = pwm
	return nil
}

func (fan *MockFan) GetFanRpmCurveData() *map[int]float64 {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if fan.speedCurve == nil {
		return nil
	}
	// return a copy, like the real fans do
	result := make(map[int]float64, len(*fan.speedCurve))
	for pwm, rpm := range *fan.speedCurve {
		result[pwm] = rpm
	}
	return &result
}

func (fan *MockFan) AttachFanRpmCurveData(curveData *map[int]float64) (err error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.speedCurve = curveData
	return err
}

func (fan *MockFan) UpdateFanRpmCurveValue(pwm int, rpm float64) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	if (fan.speedCurve) == nil {
		fan.speedCurve = &map[int]float64{}
	}
	(*fan.speedCurve)[pwm] = rpm
}

func (fan *MockFan) GetControlMode() (fans.ControlMode, error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.ControlMode, nil
}

func (fan *MockFan) SetControlMode(value fans.ControlMode) (err error) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.ControlMode = value
	return nil
}

func (fan *MockFan) GetId() string {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.ID
}

func (fan *MockFan) GetName() string {
	return fan.GetId()
}

func (fan *MockFan) GetCurveId() string {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.curveId
}

func (fan *MockFan) ShouldNeverStop() bool {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	return fan.shouldNeverStop
}

func (fan *MockFan) GetConfig() configuration.FanConfig {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	startPwm := 0
	minPwm := fan.MinPWM
	maxPwm := fan.getMaxPwm()
	config := configuration.FanConfig{
		ID:                     fan.ID,
		Curve:                  fan.curveId,
		NeverStop:              fan.shouldNeverStop,
		StartPwm:               &startPwm,
		MinPwm:                 &minPwm,
		MaxPwm:                 &maxPwm,
		PwmMap:                 fan.PwmMap,
		SetPwmToGetPwmMap:      fan.SetPwmToGetPwmMap,
		ControlMode:            fan.ControlModeConfig,
		PwmSetDelay:            fan.PwmSetDelay,
		UseUnscaledCurveValues: fan.useUnscaledCurveValues,
		OnSensorFailure:        fan.onSensorFailure,
		SimulatedMaxRpm:        fan.simulatedMaxRpm,
		HwMon:                  nil, // Not used in this mock
		File:                   nil, // Not used in this mock
		Cmd:                    nil, // Not used in this mock
		SanityCheck: configuration.SanityCheckConfig{
			FanModeChangedByThirdParty: configuration.FanModeChangedByThirdPartyConfig{
				Enabled: configuration.DefaultTrueBool{
					Optional: configuration.Optional[bool]{
						Value:   fan.sanityCheckFanModeChangedByThirdPartyEnabled,
						Present: true,
					},
				},
			},
			PwmValueChangedByThirdParty: configuration.PwmValueChangedByThirdPartyConfig{
				Enabled: configuration.DefaultTrueBool{
					Optional: configuration.Optional[bool]{
						Value:   true,
						Present: true,
					},
				},
			},
		},
	}
	for _, check := range fan.disabledSanityChecks {
		switch check {
		case fans.SanityCheckPwmValueChangedByThirdParty:
			config.SanityCheck.PwmValueChangedByThirdParty.Enabled.SetOverride(false)
		case fans.SanityCheckFanModeChangedByThirdParty:
			config.SanityCheck.FanModeChangedByThirdParty.Enabled.SetOverride(false)
		}
	}
	return config
}

func (fan *MockFan) SetConfig(config configuration.FanConfig) {
	// Not needed for this mock
}

func (fan *MockFan) DisableSanityCheck(check fans.SanityCheck) {
	fan.mu.Lock()
	defer fan.mu.Unlock()
	fan.disabledSanityChecks = append(fan.disabledSanityChecks, check)
}

func (fan *MockFan) Supports(feature fans.FeatureFlag) bool {
	return feature != fans.FeatureRpmSensor || !fan.noRpmSensor
}

var (
	PwmMapForFanWithLimitedRange = map[int]int{
		0:   0,
		3:   1,
		5:   2,
		8:   3,
		10:  4,
		13:  5,
		15:  6,
		18:  7,
		20:  8,
		23:  9,
		25:  10,
		28:  11,
		31:  12,
		33:  13,
		36:  14,
		38:  15,
		41:  16,
		43:  17,
		46:  18,
		48:  19,
		51:  20,
		54:  21,
		56:  22,
		59:  23,
		61:  24,
		64:  25,
		66:  26,
		69:  27,
		71:  28,
		74:  29,
		77:  30,
		79:  31,
		82:  32,
		85:  33,
		87:  34,
		90:  35,
		92:  36,
		95:  37,
		97:  38,
		100: 39,
		103: 40,
		105: 41,
		108: 42,
		110: 43,
		113: 44,
		116: 45,
		118: 46,
		121: 47,
		123: 48,
		126: 49,
		128: 50,
		131: 51,
		134: 52,
		136: 53,
		139: 54,
		141: 55,
		144: 56,
		147: 57,
		149: 58,
		152: 59,
		154: 60,
		157: 61,
		160: 62,
		162: 63,
		165: 64,
		167: 65,
		170: 66,
		172: 67,
		175: 68,
		178: 69,
		180: 70,
		183: 71,
		185: 72,
		188: 73,
		190: 74,
		193: 75,
		196: 76,
		198: 77,
		201: 78,
		203: 79,
		206: 80,
		208: 81,
		211: 82,
		214: 83,
		216: 84,
		219: 85,
		221: 86,
		224: 87,
		226: 88,
		229: 89,
		232: 90,
		234: 91,
		237: 92,
		239: 93,
		242: 94,
		244: 95,
		247: 96,
		250: 97,
		252: 98,
		255: 100,
	}

	LinearFan, _ = util.InterpolateLinearly(
		&map[int]float64{
			0:   0.0,
			255: 255.0,
		},
		0, 255,
	)

	NeverStoppingFan, _ = util.InterpolateLinearly(
		&map[int]float64{
			0:   50.0,
			50:  50.0,
			255: 255.0,
		},
		0, 255,
	)

	CappedFan, _ = util.InterpolateLinearly(
		&map[int]float64{
			0:   0.0,
			1:   0.0,
			2:   0.0,
			3:   0.0,
			4:   0.0,
			5:   0.0,
			6:   20.0,
			200: 200.0,
		},
		0, 255,
	)

	CappedNeverStoppingFan, _ = util.InterpolateLinearly(
		&map[int]float64{
			0:   50.0,
			50:  50.0,
			200: 200.0,
		},
		0, 255,
	)

	DutyCycleFan = map[int]float64{
		0:   0.0,
		50:  50.0,
		100: 50.0,
		200: 200.0,
	}
)

type mockPersistence struct {
	hasPwmMap       bool
	hasSavedPwmData bool
}

func (p mockPersistence) Init() (err error) { return nil }

func (p mockPersistence) SaveFanRpmData(fan fans.Fan) (err error) { return nil }
func (p mockPersistence) LoadFanRpmData(fan fans.Fan) (map[int]float64, error) {
	if p.hasSavedPwmData {
		fanCurveDataMap := map[int]float64{}
		return fanCurveDataMap, nil
	} else {
		return nil, fmt.Errorf("no pwm data found: %w", os.ErrNotExist)
	}
}
func (p mockPersistence) DeleteFanRpmData(fan fans.Fan) (err error) { return nil }

func (p mockPersistence) LoadFanSetPwmToGetPwmMap(fanId string) (map[int]int, error) {
	if p.hasPwmMap {
		pwmMap := map[int]int{}
		return pwmMap, nil
	} else {
		return nil, fmt.Errorf("no pwm map found: %w", os.ErrNotExist)
	}
}
func (p mockPersistence) SaveFanSetPwmToGetPwmMap(fanId string, pwmMap map[int]int) (err error) {
	return nil
}
func (p mockPersistence) DeleteFanSetPwmToGetPwmMap(fanId string) (err error) { return nil }

func (p mockPersistence) LoadFanPwmMap(fanId string) ([]int, error) {
	if p.hasPwmMap {
		pwmMap := make([]int, 256)
		return pwmMap, nil
	} else {
		return nil, fmt.Errorf("no pwm map found: %w", os.ErrNotExist)
	}
}
func (p mockPersistence) LoadFanSavedPwmMaps(fanId string) (persistence.SavedPwmMaps, error) {
	var saved persistence.SavedPwmMaps
	if p.hasPwmMap {
		saved.PwmMap, _ = p.LoadFanPwmMap(fanId)
		saved.SetPwmToGetPwmMap, _ = p.LoadFanSetPwmToGetPwmMap(fanId)
	}
	return saved, nil
}
func (p mockPersistence) SaveFanPwmMap(fanId string, pwmMap []int) (err error) { return nil }
func (p mockPersistence) DeleteFanPwmMap(fanId string) (err error)             { return nil }

func (p mockPersistence) LoadFanOriginalState(fanId string) (persistence.FanOriginalState, error) {
	return persistence.FanOriginalState{}, os.ErrNotExist
}
func (p mockPersistence) LoadFanOriginalStates() (map[string]persistence.FanOriginalState, error) {
	return map[string]persistence.FanOriginalState{}, nil
}
func (p mockPersistence) SaveFanOriginalState(fanId string, state persistence.FanOriginalState) error {
	return nil
}
func (p mockPersistence) DeleteFanOriginalState(fanId string) error { return nil }
func (p mockPersistence) LoadFanAnalysisInfo(fanId string) (persistence.FanAnalysisInfo, error) {
	return persistence.FanAnalysisInfo{}, os.ErrNotExist
}
func (p mockPersistence) SaveFanAnalysisInfo(fanId string, info persistence.FanAnalysisInfo) error {
	return nil
}
func (p mockPersistence) DeleteFanAnalysisInfo(fanId string) error { return nil }
func (p mockPersistence) ReplaceFanAnalysisData(fanId string, data persistence.FanAnalysisData) error {
	return nil
}

func createOneToOnePwmMap() [256]int {
	var pwmMap = [256]int{}
	for i := fans.MinPwmValue; i <= fans.MaxPwmValue; i++ {
		pwmMap[i] = i
	}
	return pwmMap
}

func CreateFan(neverStop bool, curveData map[int]float64, startPwm *int) (fan fans.Fan, err error) {
	configuration.CurrentConfig.RpmRollingWindowSize = 10

	fan = &fans.HwMonFan{
		Config: configuration.FanConfig{
			ID: "fan1",
			HwMon: &configuration.HwMonFanConfig{
				Platform: "platform",
				Index:    1,
			},
			NeverStop: neverStop,
			Curve:     "curve",
			StartPwm:  startPwm,
		},
		StartPwm: startPwm,
	}

	err = fan.AttachFanRpmCurveData(&curveData)

	return fan, err
}

func TestLinearFan(t *testing.T) {
	// GIVEN
	fan, _ := CreateFan(false, LinearFan, nil)

	// WHEN
	startPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	// startPwm: lowest PWM where RPM >= rpmNoiseThreshold (50.0). LinearFan has RPM == PWM,
	// so startPwm = 50 (RPM=50 is the first value that meets the >= 50 threshold).
	assert.Equal(t, 50, startPwm)
	// maxPwm: lowest PWM where RPM >= 98% of the peak (255 * 0.98 = 249.9)
	assert.Equal(t, 250, maxPwm)
}

func TestNeverStoppingFan(t *testing.T) {
	// GIVEN
	fan, _ := CreateFan(false, NeverStoppingFan, nil)

	// WHEN
	startPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	assert.Equal(t, 0, startPwm)
	// maxPwm: lowest PWM where RPM >= 98% of the peak
	assert.Equal(t, 250, maxPwm)
}

func TestCappedFan(t *testing.T) {
	// GIVEN
	fan, _ := CreateFan(false, CappedFan, nil)

	// WHEN
	startPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	// startPwm: CappedFan starts at RPM=20 at PWM 6, but 20 < rpmNoiseThreshold (50).
	// First PWM where RPM >= 50 is ~39 (interpolated value ≈ 50.62).
	assert.Equal(t, 39, startPwm)
	// maxPwm: peakRpm=200, 98% threshold=196. The interpolated curve reaches it at PWM 196, the plateau
	// above it doesn't make the fan faster.
	assert.Equal(t, 196, maxPwm)
}

func TestCappedNeverStoppingFan(t *testing.T) {
	// GIVEN
	fan, _ := CreateFan(false, CappedNeverStoppingFan, nil)

	// WHEN
	startPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	assert.Equal(t, 0, startPwm)
	// maxPwm: peakRpm=200, 98% threshold=196, reached at PWM 196 (the plateau above it is cut off)
	assert.Equal(t, 196, maxPwm)
}

func TestCalculateTargetSpeedLinear(t *testing.T) {
	// GIVEN
	curveValue := 127.0
	curve := &MockCurve{
		ID:    "curve",
		Value: &curveValue,
	}

	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		shouldNeverStop: false,
		curveId:         curve.GetId(),
		speedCurve:      &LinearFan,
	}

	controlLoop := control_loop.NewDirectControlLoop()

	controller := DefaultFanController{
		persistence: mockPersistence{},
		fan:         fan,
		curve:       curve,
		updateRate:  time.Duration(100),
		controlLoop: controlLoop,
		pwmMapping:  createOneToOnePwmMap(),
	}
	controller.updateDistinctPwmValues()

	// WHEN
	optimal, err := controller.calculateTargetSpeed()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 127.0, optimal)
}

func TestCalculateTargetSpeedNeverStop(t *testing.T) {
	// GIVEN
	curveValue := 0.0
	curve := &MockCurve{
		ID:    "curve",
		Value: &curveValue,
	}

	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          10,
		curveId:         curve.GetId(),
		shouldNeverStop: true,
		speedCurve:      &NeverStoppingFan,
	}

	controlLoop := control_loop.NewDirectControlLoop()

	controller := DefaultFanController{
		persistence: mockPersistence{},
		fan:         fan,
		curve:       curve,
		updateRate:  time.Duration(100),
		controlLoop: controlLoop,
		pwmMapping:  createOneToOnePwmMap(),
	}
	controller.updateDistinctPwmValues()

	// WHEN
	target, err := controller.calculateTargetSpeed()

	// THEN
	assert.NoError(t, err)
	assert.Greater(t, fan.GetMinPwm(), 0)
	assert.Equal(t, 0.0, target)
}

func TestFanWithStartPwmConfig(t *testing.T) {
	// GIVEN
	startPwm := 50
	fan, _ := CreateFan(false, LinearFan, &startPwm)

	// WHEN
	newStartPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	assert.Equal(t, startPwm, newStartPwm)
	assert.Equal(t, 250, maxPwm)
}

func TestFanController_ComputePwmBoundaries_FanCurveGaps(t *testing.T) {
	// GIVEN
	fan, _ := CreateFan(false, DutyCycleFan, nil)

	// WHEN
	startPwm, maxPwm := fans.ComputePwmBoundaries(fan)

	// THEN
	assert.Equal(t, 50, startPwm)
	assert.Equal(t, 200, maxPwm)
}

func TestFanController_UpdateFanSpeed_FanCurveGaps(t *testing.T) {
	// GIVEN
	curveValue := 5.0
	curve := &MockCurve{
		ID:    "curve",
		Value: &curveValue,
	}

	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		curveId:         curve.GetId(),
		shouldNeverStop: true,
		speedCurve:      &DutyCycleFan,
	}

	pts := configuration.PwmMapValuesConfig{
		0:   0,
		1:   1,
		40:  40,
		58:  50,
		100: 120,
		222: 200,
		255: 255,
	}
	fan.PwmMap = &configuration.PwmMapConfig{Values: &pts}

	controlLoop := control_loop.NewDirectControlLoop()

	controller := DefaultFanController{
		persistence: mockPersistence{},
		fan:         fan,
		curve:       curve,
		updateRate:  time.Duration(100),
		controlLoop: controlLoop,
	}
	comperr := controller.computePwmMap() // uses fan.PwmMap
	controller.updateDistinctPwmValues()

	// WHEN
	targetPwm, err := controller.calculateTargetSpeed()

	// THEN
	assert.NoError(t, comperr)
	assert.NoError(t, err)
	assert.Equal(t, 5.0, targetPwm)

	rawFanSpeed := controller.applyPwmMapToTarget(int(targetPwm))
	assert.Equal(t, 1, rawFanSpeed)
}

func TestFanController_ComputePwmMap_FullRange(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &DutyCycleFan,
	}

	expectedPwmMapping := [256]int{}
	for i := 0; i <= 255; i++ {
		expectedPwmMapping[i] = i
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}

	// WHEN
	err := controller.computePwmMap()

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, expectedPwmMapping, controller.pwmMapping)
}

func TestFanController_ComputePwmMap_UserOverride(t *testing.T) {
	// GIVEN
	userDefinedPwmMap := PwmMapForFanWithLimitedRange
	userDefinedPwmMapValues := configuration.PwmMapValuesConfig(userDefinedPwmMap)
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &LinearFan,
		PwmMap:          &configuration.PwmMapConfig{Values: &userDefinedPwmMapValues},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}
	controller.updateDistinctPwmValues()

	// WHEN
	err := controller.computePwmMap()

	// THEN
	assert.NoError(t, err)

	// expected: step interpolation of user's pwmMap over [0..255]
	expectedExpanded, err := util.InterpolateStepInt(&userDefinedPwmMap, 0, 255)
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, expectedExpanded[i], controller.pwmMapping[i], "at index %d", i)
	}
}

func TestFanController_SetPwm(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &LinearFan,
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}
	err := controller.computeFanSpecificMappings(context.Background())
	assert.NoError(t, err)

	// WHEN
	err = controller.setTargetPwm(100)

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 100, fan.PWM)
}

func TestFanController_SetPwm_UserOverridePwmMap(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &LinearFan,
		PwmMap: func() *configuration.PwmMapConfig {
			pts := configuration.PwmMapValuesConfig(PwmMapForFanWithLimitedRange)
			return &configuration.PwmMapConfig{Values: &pts}
		}(),
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}
	err := controller.computeFanSpecificMappings(context.Background())
	assert.NoError(t, err)

	// WHEN
	err = controller.setTargetPwm(100)

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 39, fan.PWM)
}

func TestFanController_PwmMapping(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &LinearFan,
		PwmMap: func() *configuration.PwmMapConfig {
			pts := configuration.PwmMapValuesConfig{0: 0, 64: 1, 128: 2}
			return &configuration.PwmMapConfig{Values: &pts}
		}(),
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, controller.pwmMapping[0], 0)
	assert.Equal(t, controller.pwmMapping[1], 0)
	assert.Equal(t, controller.pwmMapping[2], 0)
	assert.Equal(t, controller.pwmMapping[31], 0)
	assert.Equal(t, controller.pwmMapping[32], 0) // step: transition at key 64, not midpoint 32
	assert.Equal(t, controller.pwmMapping[33], 0) // step: transition at key 64, not midpoint 32
	assert.Equal(t, controller.pwmMapping[64], 1)
	assert.Equal(t, controller.pwmMapping[65], 1)
	assert.Equal(t, controller.pwmMapping[95], 1)
	assert.Equal(t, controller.pwmMapping[96], 1) // step: transition at key 128, not midpoint 96
	assert.Equal(t, controller.pwmMapping[97], 1) // step: transition at key 128, not midpoint 96
	assert.Equal(t, controller.pwmMapping[128], 2)
	assert.Equal(t, controller.pwmMapping[129], 2)
	assert.Equal(t, controller.pwmMapping[130], 2)
	assert.Equal(t, controller.pwmMapping[180], 2)
	assert.Equal(t, controller.pwmMapping[254], 2)
	assert.Equal(t, controller.pwmMapping[255], 2)
}

func tryUpdateFanSpeed(t *testing.T, controller *DefaultFanController) {
	err := controller.UpdateFanSpeed()
	assert.NoError(t, err)
}

func assertPwm(t *testing.T, expectedPWM int, fan fans.Fan) {
	pwm, err := fan.GetPwm()
	assert.NoError(t, err)
	assert.Equal(t, expectedPWM, pwm)
}

func TestFanController_RunStopsOnFanStallError(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()

	configuration.CurrentConfig.TempSensorPollingRate = 1 * time.Millisecond
	// long enough that the RPM monitor ticks rarely during the test
	configuration.CurrentConfig.RpmPollingRate = 1 * time.Hour
	// the automatic setPwm -> getPwm detection must not wait on the fake clock
	configuration.CurrentConfig.FanController.PwmSetDelay = 0
	configuration.CurrentConfig.RpmRollingWindowSize = 10
	configuration.CurrentConfig.FanController.AdjustmentTickRate = 1 * time.Millisecond

	fan := &MockFan{
		ID:                     "fan",
		PWM:                    100,
		MinPWM:                 20,
		MaxPWM:                 100,
		RPM:                    0,
		shouldNeverStop:        true,
		useUnscaledCurveValues: true,
		speedCurve:             &map[int]float64{100: 0},
		// the tach works: the fan spins slowly at first, then stops
		spinningRpmReads: 2,
	}

	curveValue := 100.0
	lastTarget := 100
	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap:       false,
			hasSavedPwmData: true,
		},
		fan:        fan,
		updateRate: 1 * time.Millisecond,
		curve: MockCurve{
			ID:    "curve",
			Value: &curveValue,
		},
		controlLoop:         control_loop.NewDirectControlLoop(),
		lastTarget:          &lastTarget,
		clock:               clock,
		startupSensorWarmup: defaultStartupSensorWarmup,
		startupUpdateDelay:  defaultStartupUpdateDelay,
	}
	// the RPM monitor doesn't tick before the first update, so measure once by hand:
	// stall detection only starts once the RPM average has been seeded (with 0 RPM here)
	controller.measureRpm(fan)

	done := make(chan error, 1)
	go func() {
		done <- controller.Run(context.Background())
	}()

	advanceThroughRunStartup(t, clock)

	// the fan gets minPwmIncreaseRpmPollingPeriods RPM polling periods (3h here) to spin up before it counts as stalled
	deadline := time.After(5 * time.Second)
	for running := true; running; {
		select {
		case err := <-done:
			assert.NoError(t, err)
			running = false
		case <-deadline:
			t.Fatal("Run() did not return after the fan stalled at max pwm")
		default:
			clock.Advance(time.Minute)
		}
	}
	assert.Equal(t, 0, controller.GetStatistics().IncreasedMinPwmCount)
	// the stall is what stopped the controller
	assert.ErrorIs(t, controller.UpdateFanSpeed(), ErrFanStalledAtMaxPwm)
}

// advanceThroughRunStartup drives a Run() that uses the given fake clock through its startup delays,
// up to (and including) the first UpdateFanSpeed call.
// Expects the RPM monitor ticker to be active (fan supports RPM) and the default startup delays.
func advanceThroughRunStartup(t *testing.T, clock *util.FakeClock) {
	t.Helper()
	// startup sensor warm-up
	clock.BlockUntil(1)
	clock.Advance(defaultStartupSensorWarmup + configuration.CurrentConfig.TempSensorPollingRate)
	// RPM monitor ticker + startup delay of the update loop
	clock.BlockUntil(2)
	clock.Advance(defaultStartupUpdateDelay)
}

// A curve error doesn't stop the controller anymore: with onSensorFailure: max,
// the fan is set to its maxPwm and the controller keeps running.
func TestFanController_RunKeepsRunningOnCurveEvaluationError(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()

	configuration.CurrentConfig.TempSensorPollingRate = 1 * time.Millisecond
	// long enough that the RPM monitor never ticks during the test
	configuration.CurrentConfig.RpmPollingRate = 1 * time.Hour
	// the automatic setPwm -> getPwm detection must not wait on the fake clock
	configuration.CurrentConfig.FanController.PwmSetDelay = 0
	configuration.CurrentConfig.RpmRollingWindowSize = 10
	configuration.CurrentConfig.FanController.AdjustmentTickRate = 1 * time.Millisecond

	fan := &MockFan{
		ID:                     "fan",
		PWM:                    50,
		MinPWM:                 20,
		MaxPWM:                 100,
		RPM:                    1000,
		shouldNeverStop:        true,
		useUnscaledCurveValues: true,
		speedCurve:             &map[int]float64{100: 0},
		onSensorFailure:        configuration.OnSensorFailureMax,
	}

	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap:       false,
			hasSavedPwmData: true,
		},
		fan:        fan,
		updateRate: 1 * time.Millisecond,
		curve: MockCurve{
			ID:    "curve",
			Value: nil,
			Err:   errors.New("evaluation failed"),
		},
		controlLoop:         control_loop.NewDirectControlLoop(),
		clock:               clock,
		startupSensorWarmup: defaultStartupSensorWarmup,
		startupUpdateDelay:  defaultStartupUpdateDelay,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- controller.Run(ctx)
	}()

	advanceThroughRunStartup(t, clock)

	// the fan goes to its maxPwm
	require.Eventually(t, func() bool { pwm, _ := fan.GetPwm(); return pwm == 100 }, 5*time.Second, time.Millisecond)

	// and the controller keeps running: it keeps the fan at its maxPwm on the following ticks
	require.NoError(t, fan.SetPwm(30))
	require.Eventually(t, func() bool {
		clock.Advance(time.Millisecond)
		pwm, _ := fan.GetPwm()
		return pwm == 100
	}, 5*time.Second, time.Millisecond)

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run() did not return")
	}
}

func TestFanController_PwmMapping2(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          1,
		MaxPWM:          3,
		shouldNeverStop: true,
		PwmMap: func() *configuration.PwmMapConfig {
			pts := configuration.PwmMapValuesConfig{0: 0, 1: 1, 2: 2, 3: 3}
			return &configuration.PwmMapConfig{Values: &pts}
		}(),
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 0, controller.pwmMapping[0])
	assert.Equal(t, 1, controller.pwmMapping[1])
	assert.Equal(t, 2, controller.pwmMapping[2])
	assert.Equal(t, 3, controller.pwmMapping[3])
	assert.Equal(t, 3, controller.pwmMapping[4])
	assert.Equal(t, 3, controller.pwmMapping[255])

	// several WHEN/THENs
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 1, fan) // even if the curve returns 0, PWM should be 1 because shouldNeverStop is true

	curveValue = 20
	assert.Equal(t, 20.0, controller.curve.CurrentValue())
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 1, fan) // 20 is about at the beginning of the range from 0-255, so it should use speed 1

	curveValue = 120
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 2, fan) // 120 is about at the mid of the range from 0-255, so it should use speed 2

	curveValue = 210
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 3, fan) // 210 is at the end of the range from 0-255, so it should use speed 3
}

func TestFanController_PwmMapping3(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          1,
		MaxPWM:          3,
		shouldNeverStop: true,
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 0, controller.pwmMapping[0])
	assert.Equal(t, 1, controller.pwmMapping[1])
	assert.Equal(t, 2, controller.pwmMapping[2])
	assert.Equal(t, 3, controller.pwmMapping[3])
	// basically the same as before, except here pwmMapping[i] = i for all cases
	// because it's initialized to standard 1-to-1 mapping (as PwmMap wasn't set)
	// however all the actual PWM checks below behave just like in TestFanController_PwmMapping2
	assert.Equal(t, 4, controller.pwmMapping[4])
	assert.Equal(t, 255, controller.pwmMapping[255])

	// several WHEN/THENs
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 1, fan) // even if the curve returns 0, PWM should be 1 because shouldNeverStop is true

	curveValue = 20
	assert.Equal(t, 20.0, controller.curve.CurrentValue())
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 1, fan) // 20 is about at the beginning of the range from 0-255, so it should use speed 1

	curveValue = 120
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 2, fan) // 120 is about at the mid of the range from 0-255, so it should use speed 2

	curveValue = 210
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 3, fan) // 210 is at the end of the range from 0-255, so it should use speed 3
}

func TestFanController_PwmMapping4(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          1,
		MaxPWM:          3,
		shouldNeverStop: false, // this is different in this test
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 0, controller.pwmMapping[0])
	assert.Equal(t, 1, controller.pwmMapping[1])
	assert.Equal(t, 2, controller.pwmMapping[2])
	assert.Equal(t, 3, controller.pwmMapping[3])
	assert.Equal(t, 4, controller.pwmMapping[4])
	assert.Equal(t, 255, controller.pwmMapping[255])

	// several WHEN/THENs

	// ... this one is different in this test
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 0, fan) // if the curve returns 0, PWM should be 0 because shouldNeverStop is false

	// ... the remaining ones are the same as in the previous tests
	curveValue = 20
	assert.Equal(t, 20.0, controller.curve.CurrentValue())
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 1, fan) // 20 is about at the beginning of the range from 0-255, so it should use speed 1

	curveValue = 120
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 2, fan) // 120 is about at the mid of the range from 0-255, so it should use speed 2

	curveValue = 210
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 3, fan) // 210 is at the end of the range from 0-255, so it should use speed 3
}

func TestFanController_UseUnscaledCurveValues(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:                     "fan",
		PWM:                    0,
		RPM:                    100,
		MinPWM:                 20,
		MaxPWM:                 100,
		shouldNeverStop:        false,
		useUnscaledCurveValues: true,
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)

	// several WHEN/THENs

	// curve value 0 means PWM 0
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 0, fan)

	curveValue = 20
	assert.Equal(t, 20.0, controller.curve.CurrentValue())
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 20, fan) // curve value is applied unmodified (if >= MinPWM)

	curveValue = 10
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 20, fan) // 10 < MinPWM (20) so it's raised to MinPWM by UpdateFanSpeed()

	curveValue = 12
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 20, fan) // ... same for 12

	curveValue = 0
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 0, fan) // only 0 stops the fan

	curveValue = 30
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 30, fan) // 30 > MinPwm (20) so it's applied unmodified

	curveValue = 42.6
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 43, fan) // non-integers value from curve should be rounded to nearest int

	curveValue = 98
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 98, fan)

	curveValue = 100
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 100, fan)

	// MaxPWM is 100 - bigger curve values are still passed on to the fan as they are,
	// but real fan implementations might clamp to MaxPWM (MockFan doesn't)
	curveValue = 150
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 150, fan)
}

func TestFanController_UseScaledCurveValues(t *testing.T) {
	// same as before but with useUnscaledCurveValues = false (and thus different expected PWM values)
	// GIVEN
	fan := &MockFan{
		ID:                     "fan",
		PWM:                    0,
		RPM:                    100,
		MinPWM:                 20,
		MaxPWM:                 100,
		shouldNeverStop:        false,
		useUnscaledCurveValues: false,
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	// WHEN
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN
	assert.NoError(t, err)

	// several WHEN/THENs

	// curve value 0 means PWM 0 (except if shouldNeverStop = true, then it's MinPWM)
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 0, fan)

	// curve speed values between 1 and 255 are translated
	// to PWM values between MinPwm (20) and MaxPwm (100)

	// curve value 1 always translates to MinPWM
	curveValue = 1
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 20, fan)

	// curve value 255 always translates to MaxPWM
	curveValue = 255
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 100, fan)

	curveValue = 25
	assert.Equal(t, 25.0, controller.curve.CurrentValue())
	tryUpdateFanSpeed(t, &controller)
	// Example calculation for curve value 25, MinPWM 20 and MaxPWM 100:
	//   (25 - 1) / (255 - 1) scaled to [20..100] # -1 because this starts at speed 1, not 0
	//   (24 / 254) * (100 - 20) + 20 = 27.559
	//   => rounded to integer it's 28
	assertPwm(t, 28, fan)

	curveValue = 10
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 23, fan) // 22.83 rounded up

	curveValue = 12
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 23, fan) // 23.46 rounded down

	curveValue = 30
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 29, fan) // 29.13 rounded down

	curveValue = 42.6
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 33, fan) // 33.1 rounded down

	curveValue = 98
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 51, fan) // 50.55 rounded up

	curveValue = 100
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 51, fan) // 51.18 rounded down

	curveValue = 150
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 67, fan) // 66.93 rounded up

	curveValue = 200
	tryUpdateFanSpeed(t, &controller)
	assertPwm(t, 83, fan) // 82.99 rounded up
}

func assertControlMode(t *testing.T, expectedMode fans.ControlMode, fan fans.Fan) {
	cm, err := fan.GetControlMode()
	assert.NoError(t, err)
	assert.Equal(t, expectedMode, cm)
}

func TestFanController_AlwaysSetPwmMode(t *testing.T) {
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          1,
		MaxPWM:          3,
		shouldNeverStop: true,
		sanityCheckFanModeChangedByThirdPartyEnabled: true,
		// usually Run() in controller.go sets the control mode to PWM at startup,
		// for testing set it here in initialization
		ControlMode: fans.ControlModePWM,
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	clock := util.NewFakeClock(time.Unix(1000, 0))
	controller.SetClock(clock)

	err := controller.computeFanSpecificMappings(context.Background())
	assert.NoError(t, err)

	assertControlMode(t, fans.ControlModePWM, controller.fan)

	tryUpdateFanSpeed(t, &controller)
	assertControlMode(t, fans.ControlModePWM, controller.fan) // should still be ControlModePWM after UpdateFanSpeed()

	_ = controller.fan.SetControlMode(fans.ControlModeAutomatic)
	assertControlMode(t, fans.ControlModeAutomatic, controller.fan)

	// UpdateFanSpeed() should reset the control mode to manual/ControlModePWM
	// because sanityCheckFanModeChangedByThirdPartyEnabled is true, once a second read shows the change too
	tryUpdateFanSpeed(t, &controller)
	assertControlMode(t, fans.ControlModeAutomatic, controller.fan)
	clock.Advance(minThirdPartyConfirmationDelay)
	tryUpdateFanSpeed(t, &controller)
	assertControlMode(t, fans.ControlModePWM, controller.fan)
}

func TestFanController_AlwaysSetPwmModeDisabled(t *testing.T) {
	fan := &MockFan{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          1,
		MaxPWM:          3,
		shouldNeverStop: true,
		sanityCheckFanModeChangedByThirdPartyEnabled: false,
		// usually Run() in controller.go sets the control mode to PWM at startup,
		// for testing set it here in initialization
		ControlMode: fans.ControlModePWM,
	}

	curveValue := 0.0

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
		curve: MockCurve{
			ID:    "MC",
			Value: &curveValue,
		},
		controlLoop: control_loop.NewDirectControlLoop(),
	}

	err := controller.computeFanSpecificMappings(context.Background())
	assert.NoError(t, err)

	assertControlMode(t, fans.ControlModePWM, controller.fan)

	tryUpdateFanSpeed(t, &controller)
	assertControlMode(t, fans.ControlModePWM, controller.fan) // should still be ControlModePWM after UpdateFanSpeed()

	_ = controller.fan.SetControlMode(fans.ControlModeAutomatic)
	assertControlMode(t, fans.ControlModeAutomatic, controller.fan)

	// UpdateFanSpeed() should NOT reset the control mode to manual/ControlModePWM
	// because in this test sanityCheckFanModeChangedByThirdPartyEnabled is false
	tryUpdateFanSpeed(t, &controller)
	assertControlMode(t, fans.ControlModeAutomatic, controller.fan)
}

type MockFanWithOffsetPwm struct {
	ID              string
	ControlMode     fans.ControlMode
	PWM             int
	RPM             int
	MinPWM          int
	curveId         string
	shouldNeverStop bool
	speedCurve      *map[int]float64
	PwmMap          *configuration.PwmMapConfig
}

func (fan MockFanWithOffsetPwm) GetStartPwm() int {
	return 0
}

func (fan *MockFanWithOffsetPwm) SetStartPwm(pwm int, force bool) {
	panic("not supported")
}

func (fan MockFanWithOffsetPwm) GetMinPwm() int {
	return fan.MinPWM
}

func (fan *MockFanWithOffsetPwm) SetMinPwm(pwm int, force bool) {
	fan.MinPWM = pwm
}

func (fan MockFanWithOffsetPwm) GetMaxPwm() int {
	return fans.MaxPwmValue
}

func (fan *MockFanWithOffsetPwm) SetMaxPwm(pwm int, force bool) {
	panic("not supported")
}

func (fan MockFanWithOffsetPwm) GetRpm() (int, error) {
	return fan.RPM, nil
}

func (fan MockFanWithOffsetPwm) GetRpmAvg() float64 {
	return float64(fan.RPM)
}

func (fan *MockFanWithOffsetPwm) SetRpmAvg(rpm float64) {
	panic("not supported")
}

func (fan MockFanWithOffsetPwm) GetPwm() (result int, err error) {
	// intentional offset of 1 to simulate a fan that reports a different PWM value than the one that was set by us
	return fan.PWM + 1, nil
}

func (fan *MockFanWithOffsetPwm) SetPwm(pwm int) (err error) {
	fan.PWM = pwm
	return nil
}

func (fan MockFanWithOffsetPwm) GetFanRpmCurveData() *map[int]float64 {
	return fan.speedCurve
}

func (fan *MockFanWithOffsetPwm) AttachFanRpmCurveData(curveData *map[int]float64) (err error) {
	fan.speedCurve = curveData
	return err
}

func (fan *MockFanWithOffsetPwm) UpdateFanRpmCurveValue(pwm int, rpm float64) {
	if (fan.speedCurve) == nil {
		fan.speedCurve = &map[int]float64{}
	}
	(*fan.speedCurve)[pwm] = rpm
}

func (fan MockFanWithOffsetPwm) GetControlMode() (fans.ControlMode, error) {
	return fan.ControlMode, nil
}

func (fan *MockFanWithOffsetPwm) SetControlMode(value fans.ControlMode) (err error) {
	fan.ControlMode = value
	return nil
}

func (fan MockFanWithOffsetPwm) GetId() string {
	return fan.ID
}

func (fan *MockFanWithOffsetPwm) GetLabel() string {
	return "Mock Fan " + fan.ID
}

func (fan *MockFanWithOffsetPwm) GetIndex() int {
	return 1
}

func (fan MockFanWithOffsetPwm) GetName() string {
	return fan.ID
}

func (fan MockFanWithOffsetPwm) GetCurveId() string {
	return fan.curveId
}

func (fan MockFanWithOffsetPwm) ShouldNeverStop() bool {
	return fan.shouldNeverStop
}

func (fan MockFanWithOffsetPwm) GetConfig() configuration.FanConfig {
	startPwm := 0
	maxPwm := fans.MaxPwmValue
	return configuration.FanConfig{
		ID:        fan.ID,
		Curve:     fan.curveId,
		NeverStop: fan.shouldNeverStop,
		StartPwm:  &startPwm,
		MinPwm:    &fan.MinPWM,
		MaxPwm:    &maxPwm,
		PwmMap:    fan.PwmMap,
		HwMon:     nil, // Not used in this mock
		File:      nil, // Not used in this mock
		Cmd:       nil, // Not used in this mock
	}
}

func (fan MockFanWithOffsetPwm) SetConfig(config configuration.FanConfig) {
	// Not needed for this mock
}

func (fan *MockFanWithOffsetPwm) DisableSanityCheck(check fans.SanityCheck) {
	// Not needed for this mock
}

func (fan MockFanWithOffsetPwm) Supports(feature fans.FeatureFlag) bool {
	return true
}

func TestFanController_SetPwm_FanReportsDifferentPwmFromSetValue(t *testing.T) {
	// GIVEN
	fan := &MockFanWithOffsetPwm{
		ID:              "fan",
		PWM:             0,
		RPM:             100,
		MinPWM:          50,
		shouldNeverStop: true,
		speedCurve:      &LinearFan,
	}

	controller := DefaultFanController{
		persistence: mockPersistence{
			hasPwmMap: false,
		},
		fan:        fan,
		updateRate: time.Duration(100),
	}
	err := controller.computeFanSpecificMappings(context.Background())
	assert.NoError(t, err)

	// WHEN
	err = controller.setTargetPwm(100)

	// THEN
	assert.NoError(t, err)
	assert.Equal(t, 100, fan.PWM)

	reportedPwm, _ := fan.GetPwm()
	assert.Equal(t, 100+1, reportedPwm)

	/**
		Automatic detection
	1. Tests all PWM values X in [0, 255]
	  a. Setting the value X might fail, in that case this value is skipped
	  b. If setting the value X succeeds, it checks what PWM value Y is reported by the fan after setting the value X
	    i. an entry (X -> Y) is added to the pwmMap

	When applying a curve value to the fan:
	1. The controller calculates the target PWM value T based on the fan's speed curve
	2. The controller looks up target T directly in the pre-expanded pwmMapping array to get X
	3. The controller sets the PWM value X to the fan, which results in the fan reporting a PWM value Y
	4. When the controller lateron checks if the fan pwm value was changed by a third party it has to compare
	   the current PWM value reported by the fan (Y) with the Y value specified in the pwmMap for the X value that it has last set.
	*/

}

func TestFanController_ComputePwmMap_Identity(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		PwmMap: &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computePwmMap()

	// THEN
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, i, controller.pwmMapping[i], "at index %d", i)
	}
}

func TestFanController_ComputePwmMap_Values(t *testing.T) {
	// GIVEN
	points := map[int]int{0: 0, 128: 64, 255: 100}
	ptsValues := configuration.PwmMapValuesConfig(points)
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		PwmMap: &configuration.PwmMapConfig{Values: &ptsValues},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computePwmMap()

	// THEN
	assert.NoError(t, err)
	// step interpolation: values before next key stay at previous value
	expectedExpanded, err := util.InterpolateStepInt(&points, 0, 255)
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, expectedExpanded[i], controller.pwmMapping[i], "at index %d", i)
	}
}

func TestFanController_ComputePwmMap_Linear(t *testing.T) {
	// GIVEN
	points := map[int]int{0: 0, 255: 100}
	ptsLinear := configuration.PwmMapLinearConfig(points)
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		PwmMap: &configuration.PwmMapConfig{Linear: &ptsLinear},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computePwmMap()

	// THEN
	assert.NoError(t, err)
	expectedExpanded, err := util.InterpolateLinearlyInt(&points, 0, 255)
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, expectedExpanded[i], controller.pwmMapping[i], "at index %d", i)
	}
}

func TestFanController_ComputeSetPwmToGetPwmMap_Identity(t *testing.T) {
	// GIVEN
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		SetPwmToGetPwmMap: &configuration.SetPwmToGetPwmMapConfig{
			Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{},
		},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computeSetPwmToGetPwmMap(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.NotNil(t, controller.setPwmToGetPwmMap)
	for i := 0; i <= 255; i++ {
		assert.Equal(t, i, controller.setPwmToGetPwmMap[i], "at index %d", i)
	}
}

func TestFanController_ComputeSetPwmToGetPwmMap_Values(t *testing.T) {
	// GIVEN
	points := map[int]int{0: 0, 128: 100, 255: 200}
	ptsValues := configuration.SetPwmToGetPwmMapValuesConfig(points)
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		SetPwmToGetPwmMap: &configuration.SetPwmToGetPwmMapConfig{
			Values: &ptsValues,
		},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computeSetPwmToGetPwmMap(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.NotNil(t, controller.setPwmToGetPwmMap)
	expectedExpanded, err := util.InterpolateStepInt(&points, 0, 255)
	assert.NoError(t, err)
	for i := 0; i <= 255; i++ {
		assert.Equal(t, expectedExpanded[i], controller.setPwmToGetPwmMap[i], "at index %d", i)
	}
}

func TestFanController_ComputeSetPwmToGetPwmMap_Linear(t *testing.T) {
	// GIVEN
	points := map[int]int{0: 0, 255: 200}
	ptsLinear := configuration.SetPwmToGetPwmMapLinearConfig(points)
	fan := &MockFan{
		ID:     "fan",
		PWM:    0,
		RPM:    100,
		MinPWM: 0,
		SetPwmToGetPwmMap: &configuration.SetPwmToGetPwmMapConfig{
			Linear: &ptsLinear,
		},
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computeSetPwmToGetPwmMap(context.Background())

	// THEN
	assert.NoError(t, err)
	assert.NotNil(t, controller.setPwmToGetPwmMap)
	expectedExpanded, err := util.InterpolateLinearlyInt(&points, 0, 255)
	assert.NoError(t, err)
	for i := 0; i <= 255; i++ {
		assert.Equal(t, expectedExpanded[i], controller.setPwmToGetPwmMap[i], "at index %d", i)
	}
}

// --- parseControlModeValue tests ---

func TestParseControlModeValue_Pwm(t *testing.T) {
	for _, s := range []string{"pwm", "manual", "PWM", "Manual"} {
		mode, err := parseControlModeValue(configuration.ControlModeValue(s))
		assert.NoError(t, err, "input=%q", s)
		assert.Equal(t, fans.ControlModePWM, mode, "input=%q", s)
	}
}

func TestParseControlModeValue_Disabled(t *testing.T) {
	mode, err := parseControlModeValue("disabled")
	assert.NoError(t, err)
	assert.Equal(t, fans.ControlModeDisabled, mode)
}

func TestParseControlModeValue_Auto(t *testing.T) {
	for _, s := range []string{"auto", "automatic", "AUTO"} {
		mode, err := parseControlModeValue(configuration.ControlModeValue(s))
		assert.NoError(t, err, "input=%q", s)
		assert.Equal(t, fans.ControlModeAutomatic, mode, "input=%q", s)
	}
}

func TestParseControlModeValue_Integer(t *testing.T) {
	tests := []struct {
		input    string
		expected fans.ControlMode
	}{
		{"0", fans.ControlModeDisabled},
		{"1", fans.ControlModePWM},
		{"2", fans.ControlModeAutomatic},
		{"5", fans.ControlMode(5)},
	}
	for _, tt := range tests {
		mode, err := parseControlModeValue(configuration.ControlModeValue(tt.input))
		assert.NoError(t, err, "input=%q", tt.input)
		assert.Equal(t, tt.expected, mode, "input=%q", tt.input)
	}
}

func TestParseControlModeValue_Invalid(t *testing.T) {
	_, err := parseControlModeValue("bogus")
	assert.Error(t, err)
}

// --- trySetManualPwm tests ---

func TestTrySetManualPwm_Default_SetsPwmMode(t *testing.T) {
	// No ControlModeConfig → should set ControlModePWM
	fan := &MockFan{
		ID:          "fan",
		ControlMode: fans.ControlModeAutomatic,
	}

	err := trySetManualPwm(fan)
	assert.NoError(t, err)
	assert.Equal(t, fans.ControlModePWM, fan.ControlMode)
}

func TestTrySetManualPwm_ConfiguredDisabled(t *testing.T) {
	// active: disabled → should set ControlModeDisabled, no PWM fallback
	active := configuration.ControlModeValue("disabled")
	fan := &MockFan{
		ID:          "fan",
		ControlMode: fans.ControlModeAutomatic,
		ControlModeConfig: &configuration.ControlModeConfig{
			Active: &active,
		},
	}

	err := trySetManualPwm(fan)
	assert.NoError(t, err)
	assert.Equal(t, fans.ControlModeDisabled, fan.ControlMode)
}

func TestTrySetManualPwm_ConfiguredAuto(t *testing.T) {
	// active: auto → should set ControlModeAutomatic
	active := configuration.ControlModeValue("auto")
	fan := &MockFan{
		ID:          "fan",
		ControlMode: fans.ControlModePWM,
		ControlModeConfig: &configuration.ControlModeConfig{
			Active: &active,
		},
	}

	err := trySetManualPwm(fan)
	assert.NoError(t, err)
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
}

func TestTrySetManualPwm_ConfiguredInteger(t *testing.T) {
	// active: 2 (numeric string → ControlModeAutomatic)
	active := configuration.ControlModeValue("2")
	fan := &MockFan{
		ID:          "fan",
		ControlMode: fans.ControlModeDisabled,
		ControlModeConfig: &configuration.ControlModeConfig{
			Active: &active,
		},
	}

	err := trySetManualPwm(fan)
	assert.NoError(t, err)
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode)
}

// --- restoreControlMode tests ---

// mockFanForRestore is a fan that tracks all SetPwm and SetControlMode calls.
type mockFanForRestore struct {
	MockFan
	pwmHistory          []int
	controlModeHistory  []fans.ControlMode
	supportsControlMode bool
}

func (f *mockFanForRestore) SetPwm(pwm int) error {
	f.pwmHistory = append(f.pwmHistory, pwm)
	f.PWM = pwm
	return nil
}

func (f *mockFanForRestore) SetControlMode(mode fans.ControlMode) error {
	f.controlModeHistory = append(f.controlModeHistory, mode)
	f.ControlMode = mode
	return nil
}

func (f *mockFanForRestore) Supports(feature fans.FeatureFlag) bool {
	if feature == fans.FeatureControlModeWrite || feature == fans.FeatureControlModeRead {
		return f.supportsControlMode
	}
	return true
}

func (f *mockFanForRestore) GetConfig() configuration.FanConfig {
	return configuration.FanConfig{
		ID:          f.ID,
		ControlMode: f.ControlModeConfig,
		PwmMap:      f.PwmMap,
	}
}

func TestRestoreControlMode_Default_RestoresOriginal(t *testing.T) {
	// No onExit config → restore original PWM and control mode
	fan := &mockFanForRestore{
		MockFan:             MockFan{ID: "fan", PWM: 200},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModeAutomatic),
		},
	}

	controller.restoreControlMode()

	// in case the original control mode is Automatic, we don't restore the originalPwmValue
	assert.Empty(t, fan.pwmHistory, "should not set PWM when restoring to Automatic mode")
	assert.Contains(t, fan.controlModeHistory, fans.ControlModeAutomatic)
}

func TestRestoreControlMode_None_SkipsRestore(t *testing.T) {
	// onExit: none → no SetPwm or SetControlMode calls
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:                "fan",
			PWM:               200,
			ControlModeConfig: &configuration.ControlModeConfig{OnExit: &configuration.OnExitConfig{None: &configuration.OnExitNoneConfig{}}},
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModeAutomatic),
		},
	}

	controller.restoreControlMode()

	assert.Empty(t, fan.pwmHistory)
	assert.Empty(t, fan.controlModeHistory)
}

func TestRestoreControlMode_ExplicitControlMode(t *testing.T) {
	// onExit: { controlMode: auto } → set original PWM + ControlModeAutomatic
	exitMode := configuration.ControlModeValue("auto")
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:  "fan",
			PWM: 200,
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{ControlMode: &exitMode},
			},
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModePWM),
		},
	}

	controller.restoreControlMode()

	assert.Empty(t, fan.pwmHistory)
	assert.Contains(t, fan.controlModeHistory, fans.ControlModeAutomatic)
}

func TestRestoreControlMode_ExplicitSpeed(t *testing.T) {
	// onExit: { speed: 128 } → set PWM 128, no control mode change
	speed := 128
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:  "fan",
			PWM: 200,
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{Speed: &speed},
			},
			// the pwmMap is known (configured), so the speed is mapped through it
			PwmMap: &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModePWM),
		},
	}

	controller.restoreControlMode()

	assert.Contains(t, fan.pwmHistory, 128, "should set speed=128")
	assert.Contains(t, fan.controlModeHistory, fans.ControlModePWM, "should restore original control mode")
}

func TestRestoreControlMode_ExplicitControlModeAndSpeed(t *testing.T) {
	// onExit: { controlMode: disabled, speed: 64 } → set PWM 64 + ControlModeDisabled
	exitMode := configuration.ControlModeValue("disabled")
	speed := 64
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:  "fan",
			PWM: 200,
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{ControlMode: &exitMode, Speed: &speed},
			},
			// the pwmMap is known (configured), so the speed is mapped through it
			PwmMap: &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModePWM),
		},
	}

	controller.restoreControlMode()

	assert.Contains(t, fan.pwmHistory, 64, "should set speed=64")
	assert.Contains(t, fan.controlModeHistory, fans.ControlModeDisabled)
}

func TestRestoreControlMode_Restore_Explicit(t *testing.T) {
	// onExit: restore (explicit) → same as default restore behavior
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:  "fan",
			PWM: 200,
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{Restore: &configuration.OnExitRestoreConfig{}},
			},
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(75),
			ControlMode: ptrTo(fans.ControlModeAutomatic),
		},
	}

	controller.restoreControlMode()

	assert.Empty(t, fan.pwmHistory)
	assert.Contains(t, fan.controlModeHistory, fans.ControlModeAutomatic)
}

func TestRestoreControlMode_StateNeverCaptured_DoesNothing(t *testing.T) {
	fan := &mockFanForRestore{
		MockFan:             MockFan{ID: "fan", PWM: 200},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
	}

	controller.restoreControlMode()

	assert.Empty(t, fan.pwmHistory)
	assert.Empty(t, fan.controlModeHistory)
}

// mockFanForFailedInit never spins (0 RPM at any PWM value) and tracks all control mode changes.
type mockFanForFailedInit struct {
	MockFan
	controlModeHistory []fans.ControlMode
}

func (f *mockFanForFailedInit) SetControlMode(mode fans.ControlMode) error {
	f.controlModeHistory = append(f.controlModeHistory, mode)
	f.ControlMode = mode
	return nil
}

func TestRunInitialization_FailedInit_RestoresOriginalControlMode(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()
	configuration.CurrentConfig.FanController.PwmSetDelay = 1 * time.Millisecond
	configuration.CurrentConfig.FanResponseDelay = 0
	configuration.CurrentConfig.Analysis.SampleCount = 1
	configuration.CurrentConfig.Analysis.SampleDelay = 0
	configuration.CurrentConfig.Analysis.SettleTimeout = 0

	fan := &mockFanForFailedInit{
		MockFan: MockFan{
			ID:          "fan",
			RPM:         0,
			ControlMode: fans.ControlModeAutomatic,
			PwmMap:      &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
			SetPwmToGetPwmMap: &configuration.SetPwmToGetPwmMapConfig{
				Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{},
			},
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{Restore: &configuration.OnExitRestoreConfig{}},
			},
		},
	}
	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	_, err := controller.RunInitialization(context.Background())

	assert.Error(t, err)
	assert.NotContains(t, fan.controlModeHistory, fans.ControlModeDisabled,
		"the zero value of ControlMode must never be written to the fan")
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode,
		"failed init must restore the original (automatic) control mode")
}

func TestRunInitialization_Cancelled_RestoresOriginalControlMode(t *testing.T) {
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()
	configuration.CurrentConfig.FanController.PwmSetDelay = 1 * time.Millisecond
	// non-zero so the cancelled context is the only ready channel in sleepWithContext
	configuration.CurrentConfig.FanResponseDelay = configuration.SecondsOrDuration(time.Second)
	configuration.CurrentConfig.Analysis.SampleCount = 1
	configuration.CurrentConfig.Analysis.SampleDelay = 0
	configuration.CurrentConfig.Analysis.SettleTimeout = 0

	fan := &mockFanForFailedInit{
		MockFan: MockFan{
			ID:          "fan",
			RPM:         0,
			ControlMode: fans.ControlModeAutomatic,
			PwmMap:      &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
			SetPwmToGetPwmMap: &configuration.SetPwmToGetPwmMapConfig{
				Identity: &configuration.SetPwmToGetPwmMapIdentityConfig{},
			},
			ControlModeConfig: &configuration.ControlModeConfig{
				OnExit: &configuration.OnExitConfig{Restore: &configuration.OnExitRestoreConfig{}},
			},
		},
	}
	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := controller.RunInitialization(ctx)

	assert.True(t, errors.Is(err, context.Canceled))
	assert.NotContains(t, fan.controlModeHistory, fans.ControlModeDisabled,
		"the zero value of ControlMode must never be written to the fan")
	assert.Equal(t, fans.ControlModeAutomatic, fan.ControlMode,
		"cancelled init must restore the original (automatic) control mode")
}

// --- setPwmToGetPwmMap / pwmMap edge-case tests ---

func TestFanController_ComputeSetPwmToGetPwmMap_AllWritesFail(t *testing.T) {
	// GIVEN: a fan whose SetPwm always returns an error (e.g. AMD GPU fan that rejects writes)
	fan := &MockFan{
		ID:                "fan",
		PWM:               0,
		RPM:               100,
		MinPWM:            0,
		setPwmAlwaysFails: true,
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN
	err := controller.computeSetPwmToGetPwmMapAutomatically(context.Background())

	// THEN: no error, but map is nil because no data points were collected
	assert.NoError(t, err)
	assert.Nil(t, controller.setPwmToGetPwmMap)
}

func TestFanController_ComputePwmMapAutomatically_NilSetPwmMap(t *testing.T) {
	// GIVEN: setPwmToGetPwmMap is nil (never populated)
	fan := &MockFan{ID: "fan", PWM: 0, RPM: 100, MinPWM: 0}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}
	// setPwmToGetPwmMap left as nil

	// WHEN
	err := controller.computePwmMapAutomatically()

	// THEN: falls back to identity mapping, no error
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, i, controller.pwmMapping[i], "at index %d", i)
	}
}

func TestEvaluateAdaptiveSettling_FirstWindowStableTrend(t *testing.T) {
	window := []float64{1000, 1001, 999, 1000, 1001, 1000}
	stable, meanNow, rangeNow := evaluateAdaptiveSettling(window, nil, nil, 20)

	assert.True(t, stable)
	assert.InDelta(t, 1000.16, meanNow, 0.5)
	assert.Greater(t, rangeNow, 0.0)
}

func TestEvaluateAdaptiveSettling_DriftingMeanNotSettled(t *testing.T) {
	prevMean := 1000.0
	prevRange := 4.0
	window := []float64{1045, 1048, 1050, 1052, 1055, 1056}

	stable, _, _ := evaluateAdaptiveSettling(window, &prevMean, &prevRange, 20)
	assert.False(t, stable)
}

func TestEvaluateAdaptiveSettling_NoisyButConsistentSettled(t *testing.T) {
	prevMean := 1000.0
	prevRange := 30.0
	window := []float64{986, 1004, 1012, 995, 1008, 992, 1005, 998}

	stable, _, _ := evaluateAdaptiveSettling(window, &prevMean, &prevRange, 20)
	assert.True(t, stable)
}

func TestSettleTimeoutForPwmJump_UsesFullSettleForLargeJump(t *testing.T) {
	full := 30 * time.Second
	timeout := settleTimeoutForPwmJump(20, 50, full)
	assert.Equal(t, full, timeout)
}

func TestSettleTimeoutForPwmJump_UsesFastPathForSmallJump(t *testing.T) {
	full := 30 * time.Second
	timeout := settleTimeoutForPwmJump(40, 47, full)
	assert.Equal(t, time.Duration(0), timeout)
}

func TestFanController_ComputePwmMapAutomatically_EmptySetPwmMap(t *testing.T) {
	// GIVEN: setPwmToGetPwmMap is non-nil but empty — this must not panic
	fan := &MockFan{ID: "fan", PWM: 0, RPM: 100, MinPWM: 0}

	controller := DefaultFanController{
		persistence:       mockPersistence{hasPwmMap: false},
		fan:               fan,
		updateRate:        time.Duration(100),
		setPwmToGetPwmMap: map[int]int{}, // non-nil, empty
	}

	// WHEN
	err := controller.computePwmMapAutomatically()

	// THEN: falls back to identity mapping, no panic, no error
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, i, controller.pwmMapping[i], "at index %d", i)
	}
}

func TestFanController_ComputeFanSpecificMappings_AllWritesFail(t *testing.T) {
	// GIVEN: a fan that rejects every SetPwm call — end-to-end regression for issue #440
	fan := &MockFan{
		ID:                "fan",
		PWM:               0,
		RPM:               100,
		MinPWM:            0,
		setPwmAlwaysFails: true,
	}

	controller := DefaultFanController{
		persistence: mockPersistence{hasPwmMap: false},
		fan:         fan,
		updateRate:  time.Duration(100),
	}

	// WHEN: must not panic
	err := controller.computeFanSpecificMappings(context.Background())

	// THEN: completes without error, pwmMapping is identity
	assert.NoError(t, err)
	for i := 0; i < 256; i++ {
		assert.Equal(t, i, controller.pwmMapping[i], "at index %d", i)
	}
}

func TestGetPwmSetDelay_UsesPerFanOverride(t *testing.T) {
	// GIVEN
	perFanDelay := 10 * time.Millisecond
	fan := &MockFan{
		ID:          "fan",
		PWM:         0,
		RPM:         100,
		PwmSetDelay: &perFanDelay,
	}
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()
	configuration.CurrentConfig.FanController.PwmSetDelay = 5 * time.Millisecond

	controller := DefaultFanController{
		fan: fan,
	}

	// WHEN
	result := controller.getPwmSetDelay()

	// THEN
	assert.Equal(t, perFanDelay, result)
}

func TestGetPwmSetDelay_FallsBackToGlobal(t *testing.T) {
	// GIVEN
	globalDelay := 5 * time.Millisecond
	fan := &MockFan{
		ID:  "fan",
		PWM: 0,
		RPM: 100,
	}
	// PwmSetDelay is nil (not set on fan config)
	originalConfig := configuration.CurrentConfig
	defer func() {
		configuration.CurrentConfig = originalConfig
	}()
	configuration.CurrentConfig.FanController.PwmSetDelay = globalDelay

	controller := DefaultFanController{
		fan: fan,
	}

	// WHEN
	result := controller.getPwmSetDelay()

	// THEN
	assert.Equal(t, globalDelay, result)
}

func TestStoreInitialFanState_OnlyCapturesOnce(t *testing.T) {
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:          "fan",
			PWM:         100,
			ControlMode: fans.ControlModePWM,
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
	}

	err := controller.storeInitialFanState()
	assert.NoError(t, err)
	assert.NotNil(t, controller.originalFanState)
	assert.Equal(t, ptrTo(100), controller.originalFanState.PwmValue)

	// Change fan PWM to 200
	fan.PWM = 200

	// Subsequent storeInitialFanState call should not overwrite existing snapshot
	err = controller.storeInitialFanState()
	assert.NoError(t, err)
	assert.Equal(t, ptrTo(100), controller.originalFanState.PwmValue)
}

func TestStoreCurrentFanState_OverwritesSnapshot(t *testing.T) {
	fan := &mockFanForRestore{
		MockFan: MockFan{
			ID:          "fan",
			PWM:         100,
			ControlMode: fans.ControlModePWM,
		},
		supportsControlMode: true,
	}
	controller := DefaultFanController{
		fan: fan,
	}

	err := controller.storeInitialFanState()
	assert.NoError(t, err)
	assert.Equal(t, ptrTo(100), controller.originalFanState.PwmValue)

	// Change fan PWM to 200
	fan.PWM = 200

	// storeCurrentFanState should overwrite snapshot with new value
	err = controller.storeCurrentFanState()
	assert.NoError(t, err)
	assert.Equal(t, ptrTo(200), controller.originalFanState.PwmValue)
}

func TestClearInitialFanState_ResetsSnapshot(t *testing.T) {
	controller := DefaultFanController{
		originalFanState: &FanStateSnapshot{
			PwmValue:    ptrTo(100),
			ControlMode: ptrTo(fans.ControlModePWM),
		},
	}

	controller.clearInitialFanState()
	assert.Nil(t, controller.originalFanState)
}

func ptrTo[T any](v T) *T {
	return &v
}

// simulatedMaxRpm is for clients of fans without an RPM sensor: fan2go warns once at start if the fan has one.
func TestFanController_PrepareController_WarnsAboutSimulatedMaxRpmWithRpmSensor(t *testing.T) {
	tests := []struct {
		name string
		fan  *MockFan
		warn bool
	}{
		{name: "RPM sensor", fan: &MockFan{ID: "fan", simulatedMaxRpm: 1500}, warn: true},
		{name: "no RPM sensor", fan: &MockFan{ID: "fan", simulatedMaxRpm: 1500, noRpmSensor: true}},
		{name: "not set", fan: &MockFan{ID: "fan"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			controller := NewFanController(mockPersistence{}, tt.fan, nil, control_loop.NewDirectControlLoop(), time.Second, false)

			var err error
			log := captureLog(t, func() { err = controller.prepareController() })

			require.NoError(t, err)
			const warning = "Fan fan: simulatedMaxRpm is ignored, the fan has an RPM sensor"
			if tt.warn {
				assert.Contains(t, log, warning)
			} else {
				assert.NotContains(t, log, warning)
			}
		})
	}
}
