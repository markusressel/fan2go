package util

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/markusressel/fan2go/internal/ui"
	"github.com/natefinch/atomic"
)

// CheckFilePermissionsForExecution checks whether the given filePath owner, group and permissions
// are safe to use this file for execution by fan2go: see CheckOwnerAndMode, with root as the only owner.
func CheckFilePermissionsForExecution(filePath string) (bool, error) {
	file, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return false, err
	}

	info, err := os.Stat(file)
	if os.IsNotExist(err) {
		return false, errors.New("file not found")
	}
	if err != nil {
		return false, err
	}
	if err := CheckOwnerAndMode(info, 0); err != nil {
		return false, err
	}
	return true, nil
}

// CheckOwnerAndMode checks that the file (or directory) of info is owned by one of the given owners (uids, root
// is 0), isn't writable by its group unless that is root, and isn't writable by others. So only the owners and
// root can change it.
func CheckOwnerAndMode(info os.FileInfo, owners ...uint32) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("unable to read the owner")
	}
	ownerOk := false
	for _, owner := range owners {
		if stat.Uid == owner {
			ownerOk = true
		}
	}
	if !ownerOk {
		if len(owners) == 1 && owners[0] == 0 {
			return errors.New("owner is not root")
		}
		return fmt.Errorf("owner (uid %d) is not root or the user fan2go runs as", stat.Uid)
	}

	if stat.Gid != 0 {
		mode := info.Mode()
		groupWrite := mode & (os.FileMode(0o020))
		if groupWrite != 0 {
			return errors.New("group is not root but has write permission")
		}
	}

	otherWrite := info.Mode() & (os.FileMode(0o002))
	if otherWrite != 0 {
		return errors.New("others have write permission")
	}

	return nil
}

func ReadIntFromFile(path string) (value int, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1, err
	}
	text := string(data)
	if len(text) <= 0 {
		return -1, fmt.Errorf("file is empty: %s", path)
	}
	text = strings.TrimSpace(text)
	value, err = strconv.Atoi(text)
	return value, err
}

// WriteIntToFile write a single integer to a file.go path
func WriteIntToFile(value int, path string) error {
	evaluatedPath, err := resolvePath(path)
	if len(evaluatedPath) > 0 && err == nil {
		path = evaluatedPath
	}
	valueAsString := fmt.Sprintf("%d", value)

	err = os.WriteFile(path, []byte(valueAsString), 0644)
	return err
}

// CurrentUserHomeDir returns the home directory of the user fan2go runs as. It is a variable so tests can
// replace it.
var CurrentUserHomeDir = func() (string, error) {
	currentUser, err := user.Current()
	if err != nil {
		return "", err
	}
	return currentUser.HomeDir, nil
}

// ExpandHomeDir replaces a leading "~" (the whole path, or followed by "/") in path with the home directory of the
// user fan2go runs as. Other paths, also "~user/...", are returned unchanged.
func ExpandHomeDir(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	homeDir, err := CurrentUserHomeDir()
	if err != nil {
		return path, err
	}
	return filepath.Join(homeDir, path[1:]), nil
}

func resolvePath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func WriteIntToFileAtomic(value int, path string) error {
	evaluatedPath, err := resolvePath(path)
	if len(evaluatedPath) > 0 && err == nil {
		path = evaluatedPath
	}
	valueAsString := fmt.Sprintf("%d", value)
	valueReader := strings.NewReader(valueAsString)
	return atomic.WriteFile(path, valueReader)
}

// HashFile computes the SHA-256 hash of the file at configPath
func HashFile(configPath string) (string, error) {
	f, err := os.Open(configPath)
	if err != nil {
		return "", err
	}
	defer func(f *os.File) {
		err := f.Close()
		if err != nil {
			ui.Warning("File close error: %v", err)
		}
	}(f)

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
