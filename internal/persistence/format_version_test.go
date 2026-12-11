package persistence

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatVersion_NewDatabase_StoresTheVersion(t *testing.T) {
	// GIVEN
	_, dbPath := newTempPersistence(t)

	// WHEN
	require.NoError(t, CheckFormatVersion(dbPath))

	// THEN
	assert.Equal(t, strconv.Itoa(FormatVersion), string(getRaw(t, dbPath, BucketMeta, keyFormatVersion)))
}

// A database of a version before the format version was introduced has version 1: its data is read, and the version
// is stored.
func TestFormatVersion_DatabaseWithoutVersion_IsVersion1(t *testing.T) {
	// GIVEN
	p, dbPath := newTempPersistence(t)
	putRaw(t, dbPath, BucketFanPwmMap, "fan", []byte(identityPwmMapJson()))

	// WHEN
	pwmMap, err := p.LoadFanPwmMap("fan")

	// THEN
	require.NoError(t, err)
	assert.Len(t, pwmMap, 256)
	assert.Equal(t, "1", string(getRaw(t, dbPath, BucketMeta, keyFormatVersion)))
}

// A database of a newer fan2go is neither read nor changed: entries this version can't parse are not deleted, and
// nothing is written.
func TestFormatVersion_NewerVersion_RefusesToReadOrChangeTheDatabase(t *testing.T) {
	for _, stored := range []string{strconv.Itoa(FormatVersion + 1), "2.0", ""} {
		t.Run(stored, func(t *testing.T) {
			// GIVEN: an entry that this version can't parse
			p, dbPath := newTempPersistence(t)
			putRaw(t, dbPath, BucketMeta, keyFormatVersion, []byte(stored))
			putRaw(t, dbPath, BucketFanPwmMap, "fan", []byte(`{"format":"new"}`))

			// WHEN
			_, loadErr := p.LoadFanPwmMap("fan")
			saveErr := p.SaveFanPwmMap("other", make([]int, 256))
			deleteErr := p.DeleteFanPwmMap("fan")
			checkErr := CheckFormatVersion(dbPath)

			// THEN
			for _, err := range []error{loadErr, saveErr, deleteErr, checkErr} {
				assert.ErrorIs(t, err, ErrUnsupportedFormat)
				assert.False(t, IsMissingOrCorrupt(err), "a newer database must not be treated as missing data: %v", err)
				assert.ErrorContains(t, err, dbPath)
				assert.ErrorContains(t, err, "move the database away")
			}
			assert.Equal(t, `{"format":"new"}`, string(getRaw(t, dbPath, BucketFanPwmMap, "fan")))
			assert.Nil(t, getRaw(t, dbPath, BucketFanPwmMap, "other"))
			assert.Equal(t, stored, string(getRaw(t, dbPath, BucketMeta, keyFormatVersion)))
		})
	}
}

func TestFormatVersion_NewerVersion_ErrorNamesBothVersions(t *testing.T) {
	// GIVEN
	_, dbPath := newTempPersistence(t)
	putRaw(t, dbPath, BucketMeta, keyFormatVersion, []byte(strconv.Itoa(FormatVersion+1)))

	// WHEN
	err := CheckFormatVersion(dbPath)

	// THEN
	assert.ErrorContains(t, err, "format version "+strconv.Itoa(FormatVersion+1)+" was written by a newer version of fan2go, "+
		"this version supports up to "+strconv.Itoa(FormatVersion))
}

// identityPwmMapJson returns the JSON of a pwmMap with 256 entries.
func identityPwmMapJson() string {
	s := "["
	for i := 0; i < 256; i++ {
		if i > 0 {
			s += ","
		}
		s += strconv.Itoa(i)
	}
	return s + "]"
}
