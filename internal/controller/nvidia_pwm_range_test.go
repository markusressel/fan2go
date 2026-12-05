package controller

import (
	"context"
	"testing"

	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// savedNvidiaPercentData saves analysis data of an nvidia fan in percent, as fan2go saved it before 1.0.0.
func savedNvidiaPercentData(p *fakePersistence, info *persistence.FanAnalysisInfo) {
	p.rpmData["gpu"] = map[int]float64{0: 0, 30: 800, 50: 1500, 100: 3000, 180: 3000}
	p.setPwmToGetPwmMaps["gpu"] = map[int]int{0: 0, 100: 100}
	p.pwmMaps["gpu"] = make([]int, 256)
	if info != nil {
		p.analysisInfos["gpu"] = *info
	}
}

func TestConvertNvidiaPercentCurve(t *testing.T) {
	tests := map[string]struct {
		curve map[int]float64
		want  map[int]float64
	}{
		"nil": {curve: nil, want: nil},
		"keys in percent": {
			curve: map[int]float64{0: 0, 1: 100, 50: 1500, 100: 3000},
			want:  map[int]float64{0: 0, 2: 100, 127: 1500, 255: 3000},
		},
		"keys above 100 were clamped to 100 %": {
			curve: map[int]float64{0: 0, 100: 3000, 150: 3010, 255: 2990},
			want:  map[int]float64{0: 0, 255: 3000},
		},
		"no key 100: the lowest key above it is full speed": {
			curve: map[int]float64{0: 0, 90: 2900, 127: 3000, 255: 2990},
			want:  map[int]float64{0: 0, 229: 2900, 255: 3000},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, convertNvidiaPercentCurve(tt.curve))
		})
	}
}

func TestMigrateSavedNvidiaPercentData_ConvertsOnce(t *testing.T) {
	for name, info := range map[string]*persistence.FanAnalysisInfo{
		"saved by 0.16 (no analysis info)": nil,
		"analysis info without pwmRange":   {SaturationRule: fans.SaturationRulePeakRatio, BreakawayPwm: new(20)},
	} {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p := newFakePersistence()
			savedNvidiaPercentData(p, info)
			fan := &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}}
			controller := newInitTestController(p, fan)

			// WHEN
			var curve map[int]float64
			var err error
			log := captureLog(t, func() {
				curve, err = controller.runInitializationIfNeeded(context.Background())
			})

			// THEN: the curve keys and the breakaway PWM value are converted, the maps are computed again
			require.NoError(t, err)
			want := map[int]float64{0: 0, 76: 800, 127: 1500, 255: 3000}
			assert.Equal(t, want, curve)
			assert.Equal(t, want, p.rpmData["gpu"])
			assert.NotContains(t, p.setPwmToGetPwmMaps, "gpu")
			assert.NotContains(t, p.pwmMaps, "gpu")
			saved := p.analysisInfos["gpu"]
			assert.Equal(t, fans.MaxPwmValue, saved.PwmRange)
			if info != nil {
				assert.Equal(t, fans.SaturationRulePeakRatio, saved.SaturationRule)
				require.NotNil(t, saved.BreakawayPwm)
				assert.Equal(t, 51, *saved.BreakawayPwm)
			} else {
				assert.Nil(t, saved.BreakawayPwm)
			}
			assert.Contains(t, log, "Fan gpu: converted the saved analysis data from percent")

			// WHEN: the controller starts again
			require.NoError(t, controller.migrateSavedNvidiaPercentData())

			// THEN: the data isn't converted twice
			assert.Equal(t, want, p.rpmData["gpu"])
		})
	}
}

func TestMigrateSavedNvidiaPercentData_KeepsData(t *testing.T) {
	tests := map[string]struct {
		fan     fans.Fan
		info    *persistence.FanAnalysisInfo
		infoErr error
	}{
		"saved in the PWM range": {
			fan:  &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}},
			info: &persistence.FanAnalysisInfo{PwmRange: fans.MaxPwmValue},
		},
		"analysis info is corrupt, the range is unknown": {
			fan:     &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}},
			infoErr: persistence.ErrCorruptData,
		},
		"not an nvidia fan": {
			fan: &MockFan{ID: "gpu"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p := newFakePersistence()
			savedNvidiaPercentData(p, tt.info)
			if tt.infoErr != nil {
				p.loadAnalysisInfoErrors = []error{tt.infoErr}
			}
			curve := p.rpmData["gpu"]
			controller := newInitTestController(p, tt.fan)

			// WHEN
			err := controller.migrateSavedNvidiaPercentData()

			// THEN
			require.NoError(t, err)
			assert.Equal(t, curve, p.rpmData["gpu"])
			assert.Contains(t, p.setPwmToGetPwmMaps, "gpu")
			assert.Contains(t, p.pwmMaps, "gpu")
		})
	}
}

func TestMigrateSavedNvidiaPercentData_NoSavedCurve_NothingToConvert(t *testing.T) {
	// GIVEN: a fan that hasn't been analyzed yet
	p := newFakePersistence()
	controller := newInitTestController(p, &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}})

	// WHEN
	err := controller.migrateSavedNvidiaPercentData()

	// THEN: the analysis saves its data in the PWM range
	require.NoError(t, err)
	assert.NotContains(t, p.rpmData, "gpu")
	assert.NotContains(t, p.analysisInfos, "gpu")
}
