package util

import (
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireUser returns the user with the given name, or skips the test.
func requireUser(t *testing.T, name string) *user.User {
	t.Helper()
	u, err := user.Lookup(name)
	if err != nil {
		t.Skipf("user %s not found: %v", name, err)
	}
	return u
}

func TestLookupCmdUser_ExistingUser(t *testing.T) {
	u := requireUser(t, "nobody")

	cmdUser, err := LookupCmdUser("nobody")

	require.NoError(t, err)
	assert.Equal(t, "nobody", cmdUser.Name)
	assert.Equal(t, u.Uid, strconv.FormatUint(uint64(cmdUser.Uid), 10))
	assert.Equal(t, u.Gid, strconv.FormatUint(uint64(cmdUser.Gid), 10))
}

func TestLookupCmdUser_MissingUser(t *testing.T) {
	_, err := LookupCmdUser("fan2go-test-missing-user")

	assert.EqualError(t, err, "user fan2go-test-missing-user doesn't exist")
}

func TestLookupCmdUser_Root_IsRejected(t *testing.T) {
	requireUser(t, "root")

	_, err := LookupCmdUser("root")

	assert.ErrorContains(t, err, "user root is root")
}

func TestCmdUser_Environment_ReplacesHomeAndUser(t *testing.T) {
	cmdUser := &CmdUser{Name: "fan2go", Home: "/var/lib/fan2go"}

	env := cmdUser.environment([]string{"HOME=/root", "PATH=/usr/bin", "USER=root", "LOGNAME=root", "HOMEX=1"})

	assert.Equal(t, []string{"PATH=/usr/bin", "HOMEX=1", "HOME=/var/lib/fan2go", "USER=fan2go", "LOGNAME=fan2go"}, env)
}

func TestCmdUser_Environment_WithoutHome_UsesRootDirectory(t *testing.T) {
	cmdUser := &CmdUser{Name: "fan2go"}

	env := cmdUser.environment(nil)

	assert.Contains(t, env, "HOME=/")
}

func TestSafeCmdExecution_RunAs_RunsAsThatUserUnderRoot(t *testing.T) {
	// GIVEN
	sh := requireRootOwnedExecutable(t, "sh")
	nobody := requireUser(t, "nobody")

	// WHEN
	out, err := SafeCmdExecution(sh, []string{"-c", "id -u; echo $HOME"}, 2*time.Second, "nobody")

	// THEN: as root, the command runs as nobody; otherwise as the user running the test, who can't switch users
	require.NoError(t, err)
	if os.Geteuid() == 0 {
		assert.Equal(t, nobody.Uid+"\n"+nobody.HomeDir, out)
	} else {
		assert.Equal(t, strconv.Itoa(os.Getuid())+"\n"+os.Getenv("HOME"), out)
	}
}

func TestSafeCmdExecution_RunAs_SetsTheCredentialOfTheUser(t *testing.T) {
	// GIVEN: fan2go seems to run as root, but can't switch users, so starting the command fails if it tries to
	if os.Geteuid() == 0 {
		t.Skip("running as root: switching users works, see TestSafeCmdExecution_RunAs_RunsAsThatUserUnderRoot")
	}
	sh := requireRootOwnedExecutable(t, "sh")
	requireUser(t, "nobody")
	geteuid = func() int { return 0 }
	t.Cleanup(func() { geteuid = os.Geteuid })

	// WHEN
	_, err := SafeCmdExecution(sh, []string{"-c", "true"}, 2*time.Second, "nobody")

	// THEN
	require.Error(t, err)
	var exitError *exec.ExitError
	assert.NotErrorAs(t, err, &exitError, "the command must not have started")
}

func TestSafeCmdExecution_RunAs_MissingUser_IsNotRun(t *testing.T) {
	// GIVEN
	sh := requireRootOwnedExecutable(t, "sh")
	geteuid = func() int { return 0 }
	t.Cleanup(func() { geteuid = os.Geteuid })

	// WHEN
	_, err := SafeCmdExecution(sh, []string{"-c", "true"}, 2*time.Second, "fan2go-test-missing-user")

	// THEN
	assert.ErrorContains(t, err, "user fan2go-test-missing-user doesn't exist")
}
