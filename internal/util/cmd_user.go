package util

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// CmdUser is the user that a command of a cmd fan or sensor runs as, instead of the root user fan2go runs as.
type CmdUser struct {
	Name   string
	Uid    uint32
	Gid    uint32
	Groups []uint32
	Home   string
}

// geteuid is os.Geteuid, replaced in tests.
var geteuid = os.Geteuid

// LookupCmdUser looks up the user with the given name in the user database, with its supplementary
// groups. A user with uid 0 is rejected: a command that needs root has to ask for it with runAsRoot.
func LookupCmdUser(name string) (*CmdUser, error) {
	u, err := user.Lookup(name)
	if err != nil {
		var unknownUser user.UnknownUserError
		if errors.As(err, &unknownUser) {
			return nil, fmt.Errorf("user %s doesn't exist", name)
		}
		return nil, fmt.Errorf("unable to look up user %s: %w", name, err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("user %s has no numeric uid: %s", name, u.Uid)
	}
	if uid == 0 {
		return nil, fmt.Errorf("user %s is root: use runAsRoot for the commands that need root", name)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("user %s has no numeric gid: %s", name, u.Gid)
	}
	groupIds, err := u.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("unable to look up the groups of user %s: %w", name, err)
	}
	groups := make([]uint32, 0, len(groupIds))
	for _, groupId := range groupIds {
		g, err := strconv.ParseUint(groupId, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("user %s has a group without numeric gid: %s", name, groupId)
		}
		groups = append(groups, uint32(g))
	}
	return &CmdUser{Name: u.Username, Uid: uint32(uid), Gid: uint32(gid), Groups: groups, Home: u.HomeDir}, nil
}

// credential returns the credential of the user for SysProcAttr.Credential.
func (u *CmdUser) credential() *syscall.Credential {
	return &syscall.Credential{Uid: u.Uid, Gid: u.Gid, Groups: u.Groups}
}

// environment returns env with HOME, USER and LOGNAME of the user, so that a command doesn't write into the home
// directory of root (which it can't anyway) or think it runs as root.
func (u *CmdUser) environment(env []string) []string {
	result := make([]string, 0, len(env)+3)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if key == "HOME" || key == "USER" || key == "LOGNAME" {
			continue
		}
		result = append(result, entry)
	}
	home := u.Home
	if home == "" {
		home = "/"
	}
	return append(result, "HOME="+home, "USER="+u.Name, "LOGNAME="+u.Name)
}

// hint returns a note for the log of a failed command that ran as the user, or "" for a nil user: a command that
// needs root fails as another user.
func (u *CmdUser) hint() string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf(" (it ran as user %s: set runAsRoot: true on the command if it needs root)", u.Name)
}
