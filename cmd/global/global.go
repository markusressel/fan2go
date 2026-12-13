package global

import "errors"

var (
	Version, Commit, Date = "dev", "dev", ""

	CfgFile string
	NoColor bool
	NoStyle bool
	Verbose bool
)

// ErrNotSupported is returned (wrapped) by commands that print a value the device doesn't provide, e.g. the RPM of
// a fan without an RPM sensor. fan2go exits with ExitCodeNotSupported for it (see cmd/exitcodes.go).
var ErrNotSupported = errors.New("not supported")
