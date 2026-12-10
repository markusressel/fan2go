package controller

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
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
		fan  fans.Fan
		info *persistence.FanAnalysisInfo
	}{
		"saved in the PWM range": {
			fan:  &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}},
			info: &persistence.FanAnalysisInfo{PwmRange: fans.MaxPwmValue},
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

func TestMigrateSavedNvidiaPercentData_ForgetsSavedPwmMapsForRestore(t *testing.T) {
	// GIVEN: the saved maps were loaded for the restore before the conversion
	p := newFakePersistence()
	savedNvidiaPercentData(p, nil)
	controller := newInitTestController(p, &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}})
	controller.savedPwmMaps = persistence.SavedPwmMaps{PwmMap: p.pwmMaps["gpu"], SetPwmToGetPwmMap: p.setPwmToGetPwmMaps["gpu"]}

	// WHEN
	require.NoError(t, controller.migrateSavedNvidiaPercentData())

	// THEN: they were deleted from the database, so the restore doesn't use them either
	assert.Equal(t, persistence.SavedPwmMaps{}, controller.savedPwmMaps)
}

// newBoltPersistence returns a real persistence in a temporary database file.
func newBoltPersistence(t *testing.T) (persistence.Persistence, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	p := persistence.NewPersistence(dbPath)
	require.NoError(t, p.Init())
	return p, dbPath
}

func TestMigrateSavedNvidiaPercentData_CorruptAnalysisInfo_ConvertsOnceAcrossStarts(t *testing.T) {
	// GIVEN: percent data whose analysis info is corrupt
	p, dbPath := newBoltPersistence(t)
	percentCurve := map[int]float64{0: 0, 30: 800, 50: 1500, 100: 3000}
	require.NoError(t, p.ReplaceFanAnalysisData("gpu", persistence.FanAnalysisData{RpmCurve: percentCurve}))
	db, err := bolt.Open(dbPath, 0600, nil)
	require.NoError(t, err)
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(persistence.BucketFanAnalysisInfo))
		if err != nil {
			return err
		}
		return b.Put([]byte("gpu"), []byte("{not json"))
	}))
	require.NoError(t, db.Close())
	want := map[int]float64{0: 0, 76: 800, 127: 1500, 255: 3000}

	for start := 1; start <= 2; start++ {
		// WHEN: the fan controller starts
		controller := newInitTestController(p, &nvidiaConfigFan{MockFan: MockFan{ID: "gpu"}})
		curve, err := controller.runInitializationIfNeeded(context.Background())

		// THEN: the corrupt record counts as missing: the data is converted on the first start, and only then
		require.NoError(t, err)
		assert.Equal(t, want, curve, "start %d", start)
		info, err := p.LoadFanAnalysisInfo("gpu")
		require.NoError(t, err)
		assert.Equal(t, fans.MaxPwmValue, info.PwmRange)
	}
}

// nvidiaAnalysisTestFan is an analysisTestFan configured as an nvidia fan.
type nvidiaAnalysisTestFan struct {
	*analysisTestFan
}

func (fan *nvidiaAnalysisTestFan) GetConfig() configuration.FanConfig {
	config := fan.analysisTestFan.GetConfig()
	config.HwMon = nil
	config.Nvidia = &configuration.NvidiaFanConfig{}
	return config
}

// failingSavePersistence fails SaveFanAnalysisInfo or SaveFanRpmData.
type failingSavePersistence struct {
	persistence.Persistence
	failInfo  bool
	failCurve bool
}

func (p *failingSavePersistence) SaveFanAnalysisInfo(fanId string, info persistence.FanAnalysisInfo) error {
	if p.failInfo {
		return errors.New("disk full")
	}
	return p.Persistence.SaveFanAnalysisInfo(fanId, info)
}

func (p *failingSavePersistence) SaveFanRpmData(fan fans.Fan) error {
	if p.failCurve {
		return errors.New("disk full")
	}
	return p.Persistence.SaveFanRpmData(fan)
}

func TestRunInitializationIfNeeded_NvidiaFan_FailedSaveOfFirstAnalysis_AnalyzesAgainWithoutConversion(t *testing.T) {
	for name, failing := range map[string]failingSavePersistence{
		"saving the analysis info fails": {failInfo: true},
		"saving the curve fails":         {failCurve: true},
	} {
		t.Run(name, func(t *testing.T) {
			setUpAnalysisTestConfig(t)
			clock := util.NewAutoAdvancingFakeClock(time.Unix(1000, 0))
			p, _ := newBoltPersistence(t)

			// GIVEN: the first analysis of the daemon can't save all of its data
			failing.Persistence = p
			fan := &nvidiaAnalysisTestFan{newAnalysisTestFan(clock)}
			_, err := newAnalysisTestController(&failing, fan, clock).runInitializationIfNeeded(context.Background())
			require.Error(t, err)

			// WHEN: the daemon starts again
			fan = &nvidiaAnalysisTestFan{newAnalysisTestFan(clock)}
			controller := newAnalysisTestController(p, fan, clock)
			var curve map[int]float64
			log := captureLog(t, func() {
				curve, err = controller.runInitializationIfNeeded(context.Background())
			})

			// THEN: the fan is analyzed again, its data isn't taken for percent data of an older version
			require.NoError(t, err)
			assert.NotContains(t, log, "converted the saved analysis data")
			assert.NotEmpty(t, fan.writes)
			assert.Contains(t, curve, fans.MaxPwmValue)
			info, err := p.LoadFanAnalysisInfo(fan.GetId())
			require.NoError(t, err)
			assert.Equal(t, fans.MaxPwmValue, info.PwmRange)
		})
	}
}
