package fan

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

func TestOpenPersistenceExclusively_DaemonRunning_Refuses(t *testing.T) {
	// GIVEN: the daemon holds the lock of the database
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	release, err := persistence.AcquireProcessLock(dbPath)
	require.NoError(t, err)
	defer release()

	// WHEN
	_, _, err = openPersistenceExclusively(dbPath)

	// THEN
	var locked *persistence.ProcessLockedError
	assert.True(t, errors.As(err, &locked))
	assert.ErrorContains(t, err, "Stop it first")
}

func TestOpenPersistenceExclusively_FreshInstall_CreatesTheDirectory(t *testing.T) {
	// GIVEN: the database directory doesn't exist yet
	dbPath := filepath.Join(t.TempDir(), "var", "lib", "fan2go", "fan2go.db")

	// WHEN
	p, release, err := openPersistenceExclusively(dbPath)

	// THEN: the data can be deleted (fan reset on a system where the daemon never ran)
	require.NoError(t, err)
	defer release()
	assert.NoError(t, p.DeleteFanPwmMap("fan"))
}

// A database of a newer fan2go: the command refuses to run before it touches a fan (fan init would analyze the fan,
// which stops it, and then fail to save the result), and releases the lock.
func TestOpenPersistenceExclusively_NewerDatabaseFormat_Refuses(t *testing.T) {
	// GIVEN
	dbPath := filepath.Join(t.TempDir(), "fan2go.db")
	writeNewerFormatVersion(t, dbPath)

	// WHEN
	_, _, err := openPersistenceExclusively(dbPath)

	// THEN
	assert.ErrorIs(t, err, persistence.ErrUnsupportedFormat)
	release, err := persistence.AcquireProcessLock(dbPath)
	require.NoError(t, err)
	release()
}

// writeNewerFormatVersion creates a database at dbPath with a format version newer than persistence.FormatVersion.
func writeNewerFormatVersion(t *testing.T, dbPath string) {
	t.Helper()
	db, err := bolt.Open(dbPath, 0600, nil)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte(persistence.BucketMeta))
		if err != nil {
			return err
		}
		return b.Put([]byte("formatVersion"), []byte(strconv.Itoa(persistence.FormatVersion+1)))
	}))
}
