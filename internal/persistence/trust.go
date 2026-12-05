package persistence

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/markusressel/fan2go/internal/util"
)

// ErrUntrustedDatabase is the error of a saved original state that was read from a database that fails the
// permission check (see CheckDatabaseTrust, FanOriginalState.Trusted).
var ErrUntrustedDatabase = errors.New("untrusted database")

// geteuid returns the effective user id of the process, replaceable in tests
var geteuid = os.Geteuid

// trustedOwners are the owners a database file and its directory may have: root and the user fan2go runs as.
func trustedOwners() []uint32 {
	return []uint32{0, uint32(geteuid())}
}

// checkDirTrust checks the directory of the database: owned by root or the user fan2go runs as, not writable by
// group (unless it is root) or others (see util.CheckOwnerAndMode). Otherwise other users could replace the
// database file, or put a symlink in its place.
func checkDirTrust(dbPath string) error {
	dir := filepath.Dir(dbPath)
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if err := util.CheckOwnerAndMode(info, trustedOwners()...); err != nil {
		return fmt.Errorf("directory %s: %w", dir, err)
	}
	return nil
}

// checkFileTrust checks a database file that is open already (info from fstat, so it is the file that is read):
// a regular file, owned by root or the user fan2go runs as, not writable by group (unless it is root) or others.
func checkFileTrust(dbPath string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", dbPath)
	}
	if err := util.CheckOwnerAndMode(info, trustedOwners()...); err != nil {
		return fmt.Errorf("%s: %w", dbPath, err)
	}
	return nil
}

// checkNotSymlink checks that dbPath itself is not a symlink.
func checkNotSymlink(dbPath string) error {
	info, err := os.Lstat(dbPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink", dbPath)
	}
	return nil
}

// CheckDatabaseTrust checks whether the saved config of a fan in the database at dbPath may decide which command
// fan2go runs (cmd fans) or which file it writes (file fans), see FanOriginalState.Trusted: the database file is a
// regular file and no symlink, and it and its directory are owned by root or the user fan2go runs as and not
// writable by group (unless it is root) or others. The same rules as for a config with cmd fans, except that the
// user fan2go runs as may own the files: a database created by fan2go run as that user can't make it do anything
// that user can't do anyway.
//
// It checks the path, for a warning at startup. The loaders of the saved original states check the file they read
// (see openTrustChecked).
func CheckDatabaseTrust(dbPath string) error {
	if err := checkDirTrust(dbPath); err != nil {
		return err
	}
	if err := checkNotSymlink(dbPath); err != nil {
		return err
	}
	info, err := os.Stat(dbPath)
	if err != nil {
		return err
	}
	return checkFileTrust(dbPath, info)
}

// openDbFile is the OpenFile of bbolt. In a directory that fails checkDirTrust, it doesn't follow a symlink at
// dbPath (O_NOFOLLOW): an other user could have put it there, e.g. a dangling one, which O_CREATE would create as
// the target, as root. A symlinked database in a trusted directory still works. opened receives the opened file.
func openDbFile(opened **os.File) func(name string, flag int, perm os.FileMode) (*os.File, error) {
	return func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if checkDirTrust(name) != nil {
			flag |= syscall.O_NOFOLLOW
		}
		file, err := os.OpenFile(name, flag, perm)
		if err == nil && opened != nil {
			*opened = file
		}
		return file, err
	}
}

// trustOfOpenedFile checks the database file that was opened (fstat of file), its path and its directory, see
// CheckDatabaseTrust.
func trustOfOpenedFile(dbPath string, file *os.File) error {
	if file == nil {
		return errors.New("the database file is unknown")
	}
	if err := checkDirTrust(dbPath); err != nil {
		return err
	}
	if err := checkNotSymlink(dbPath); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	return checkFileTrust(dbPath, info)
}
