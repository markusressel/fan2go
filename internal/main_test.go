package internal

import (
	"errors"
	"os"
	"testing"

	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/hwmon"
	"github.com/markusressel/fan2go/internal/persistence"
)

// unrestrictedCreateFanForHandBack is createFanForHandBack without the restrictions of TestMain, for tests that
// check that a cmd fan is never created (its command would run if it was)
var unrestrictedCreateFanForHandBack func(saved persistence.FanOriginalStateFan, id string, getChips func() []*hwmon.HwMonController) (fans.Fan, error)

// TestMain makes sure that no test scans the hwmon chips of the machine or hands back one of its fans: tests that
// need hwmon chips replace getHwmonChips, and the hand back only creates file and hwmon fans (from those chips),
// no cmd fans (which would run their commands) or nvidia fans.
func TestMain(m *testing.M) {
	getHwmonChips = func() []*hwmon.HwMonController { return nil }
	createFan := createFanForHandBack
	unrestrictedCreateFanForHandBack = createFan
	createFanForHandBack = func(saved persistence.FanOriginalStateFan, id string, getChips func() []*hwmon.HwMonController) (fans.Fan, error) {
		if saved.Cmd != nil || saved.Nvidia != nil {
			return nil, errors.New("cmd and nvidia fans are not created in tests")
		}
		return createFan(saved, id, getChips)
	}
	os.Exit(m.Run())
}
