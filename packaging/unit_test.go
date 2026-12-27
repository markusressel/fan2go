package packaging

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The commands of cmd fans and sensors run as another user: without CAP_SETUID and CAP_SETGID, fan2go can't start them,
// and without CAP_KILL, it can't kill a command at its timeout. A hanging command then blocks every reload and stop.
func TestSystemdUnit_AllowsRunningAndKillingCommandsOfAnotherUser(t *testing.T) {
	unit, err := os.ReadFile("../fan2go.service")
	require.NoError(t, err)
	line := regexp.MustCompile(`(?m)^CapabilityBoundingSet=(.*)$`).FindSubmatch(unit)
	require.NotNil(t, line)
	assert.Subset(t, strings.Fields(string(line[1])), []string{"CAP_SETUID", "CAP_SETGID", "CAP_KILL"})
}
