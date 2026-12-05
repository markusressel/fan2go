package persistence

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"
)

func TestPersistence_LoadFanSavedPwmMaps(t *testing.T) {
	// GIVEN
	p, _ := newTempPersistence(t)
	pwmMap := make([]int, 256)
	for i := range pwmMap {
		pwmMap[i] = i / 2
	}
	setPwmToGetPwmMap := map[int]int{0: 0, 128: 64, 255: 128}
	require.NoError(t, p.SaveFanPwmMap("fan", pwmMap))
	require.NoError(t, p.SaveFanSetPwmToGetPwmMap("fan", setPwmToGetPwmMap))

	// WHEN
	saved, err := p.LoadFanSavedPwmMaps("fan")
	missing, missingErr := p.LoadFanSavedPwmMaps("other")

	// THEN
	require.NoError(t, err)
	assert.Equal(t, pwmMap, saved.PwmMap)
	assert.Equal(t, setPwmToGetPwmMap, saved.SetPwmToGetPwmMap)
	require.NoError(t, missingErr, "missing maps are not an error")
	assert.Nil(t, missing.PwmMap)
	assert.Nil(t, missing.SetPwmToGetPwmMap)
}

func TestPersistence_LoadFanSavedPwmMaps_CorruptData(t *testing.T) {
	// GIVEN
	p, dbPath := newTempPersistence(t)
	putRaw(t, dbPath, BucketFanPwmMap, "fan", []byte("garbage"))
	require.NoError(t, p.SaveFanSetPwmToGetPwmMap("fan", map[int]int{0: 0, 255: 255}))

	// WHEN
	saved, err := p.LoadFanSavedPwmMaps("fan")

	// THEN: the corrupt map is nil, the other one is loaded
	require.NoError(t, err)
	assert.Nil(t, saved.PwmMap)
	assert.Equal(t, map[int]int{0: 0, 255: 255}, saved.SetPwmToGetPwmMap)
}

func TestPersistence_LoadFanSavedPwmMaps_LockedDatabase(t *testing.T) {
	// GIVEN: another process holds the database
	p, dbPath := newTempPersistence(t)
	db, err := bolt.Open(dbPath, 0600, nil)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	oldTimeout := originalStateDbTimeout
	originalStateDbTimeout = 10 * time.Millisecond
	defer func() { originalStateDbTimeout = oldTimeout }()

	// WHEN
	start := time.Now()
	_, err = p.LoadFanSavedPwmMaps("fan")

	// THEN: it waits only for the short timeout, and the error doesn't mean "missing"
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Error(t, err)
	assert.False(t, IsMissingOrCorrupt(err))
	assert.True(t, errors.Is(err, berrors.ErrTimeout), "%v", err)
}
