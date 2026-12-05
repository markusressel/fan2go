package persistence

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTrustTestDb returns the path of a new database with the saved original state of a fan "fan".
func newTrustTestDb(t *testing.T) (Persistence, string) {
	t.Helper()
	p, dbPath := newTempPersistence(t)
	require.NoError(t, p.SaveFanOriginalState("fan", FanOriginalState{Hardware: "file:/fan", Pwm: intPtr(120)}))
	return p, dbPath
}

func loadedTrust(t *testing.T, p Persistence) (FanOriginalState, map[string]FanOriginalState) {
	t.Helper()
	state, err := p.LoadFanOriginalState("fan")
	require.NoError(t, err)
	all, err := p.LoadFanOriginalStates()
	require.NoError(t, err)
	return state, all
}

// The tests run as a normal user: their databases are owned by the user fan2go runs as, which passes.
func TestCheckDatabaseTrust_OwnedByTheUserFan2goRunsAs_Passes(t *testing.T) {
	p, dbPath := newTrustTestDb(t)

	assert.NoError(t, CheckDatabaseTrust(dbPath))
	state, all := loadedTrust(t, p)
	assert.True(t, state.Trusted)
	assert.NoError(t, state.UntrustedReason)
	assert.True(t, all["fan"].Trusted)
}

func TestCheckDatabaseTrust_Fails(t *testing.T) {
	tests := map[string]func(t *testing.T, dbPath string){
		"file writable by others": func(t *testing.T, dbPath string) {
			require.NoError(t, os.Chmod(dbPath, 0o666))
		},
		"file writable by its group (not root)": func(t *testing.T, dbPath string) {
			require.NoError(t, os.Chmod(dbPath, 0o660))
			if os.Getegid() == 0 {
				t.Skip("the group of the files is root")
			}
		},
		"directory writable by others": func(t *testing.T, dbPath string) {
			require.NoError(t, os.Chmod(filepath.Dir(dbPath), 0o777))
		},
		"owned by another user": func(t *testing.T, dbPath string) {
			previous := geteuid
			geteuid = func() int { return previous() + 1 }
			t.Cleanup(func() { geteuid = previous })
			if previous() == 0 {
				t.Skip("the files are owned by root")
			}
		},
		"symlink": func(t *testing.T, dbPath string) {
			target := filepath.Join(filepath.Dir(dbPath), "target.db")
			require.NoError(t, os.Rename(dbPath, target))
			require.NoError(t, os.Symlink(target, dbPath))
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			p, dbPath := newTrustTestDb(t)
			prepare(t, dbPath)

			// WHEN
			err := CheckDatabaseTrust(dbPath)
			state, all := loadedTrust(t, p)

			// THEN: the path fails, and so do the states read from the file
			assert.Error(t, err)
			assert.False(t, state.Trusted)
			assert.Error(t, state.UntrustedReason)
			assert.False(t, all["fan"].Trusted)
			assert.Error(t, all["fan"].UntrustedReason)
		})
	}
}

// A dangling symlink at the database path in a directory others can write is not followed: O_CREATE would create
// its target (e.g. a file in /etc) as root.
func TestPersistence_DanglingSymlinkInUntrustedDirectory_IsNotFollowed(t *testing.T) {
	// GIVEN
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o777))
	target := filepath.Join(t.TempDir(), "created")
	dbPath := filepath.Join(dir, "fan2go.db")
	require.NoError(t, os.Symlink(target, dbPath))
	p := NewPersistence(dbPath)

	// WHEN
	err := p.SaveFanOriginalState("fan", FanOriginalState{Hardware: "file:/fan"})

	// THEN
	assert.Error(t, err)
	assert.NoFileExists(t, target)
}

// In a trusted directory, a symlinked database still works (it isn't trusted for the saved configs of cmd and file
// fans, see CheckDatabaseTrust).
func TestPersistence_SymlinkInTrustedDirectory_IsFollowed(t *testing.T) {
	// GIVEN
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.db")
	dbPath := filepath.Join(dir, "fan2go.db")
	require.NoError(t, os.Symlink(target, dbPath))
	p := NewPersistence(dbPath)

	// WHEN
	err := p.SaveFanOriginalState("fan", FanOriginalState{Hardware: "file:/fan"})

	// THEN
	require.NoError(t, err)
	assert.FileExists(t, target)
}

// The check of the opened database file uses that file (fstat), not the path: a file swapped in at the path after the
// open (here: a trusted one in place of the opened one that others can write) doesn't change the result.
func TestTrustOfOpenedFile_ChecksTheOpenedFileNotThePath(t *testing.T) {
	// GIVEN: the opened file is writable by others
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "fan2go.db")
	require.NoError(t, os.WriteFile(dbPath, nil, 0o600))
	require.NoError(t, os.Chmod(dbPath, 0o666))
	file, err := os.Open(dbPath)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	// a trusted file is moved to the path after the open
	trusted := filepath.Join(dir, "trusted.db")
	require.NoError(t, os.WriteFile(trusted, nil, 0o600))
	require.NoError(t, os.Rename(trusted, dbPath))
	require.NoError(t, CheckDatabaseTrust(dbPath), "the path itself passes now")

	// WHEN
	err = trustOfOpenedFile(dbPath, file)

	// THEN
	assert.Error(t, err)
}
