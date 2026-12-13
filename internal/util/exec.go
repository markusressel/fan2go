package util

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/markusressel/fan2go/internal/ui"
)

// cmdWaitDelay is how long SafeCmdExecution waits for the output of a command to be closed after
// the command exited or was killed. Processes that left the command's process group (e.g. with
// setsid) and keep its output open would otherwise block the call until they exit.
const cmdWaitDelay = 500 * time.Millisecond

// SafeCmdExecution runs the given executable and returns its trimmed stdout.
// The executable must pass CheckFilePermissionsForExecution, and so must every file an argument names, e.g. the
// script in "bash /path/to/script.sh" (see checkFileArgs).
//
// If fan2go runs as root and runAs isn't empty, the command runs as the user runAs (see LookupCmdUser), with its
// groups and its HOME. With an empty runAs, or if fan2go doesn't run as root (and so can't switch users), the command
// runs as the user fan2go runs as.
//
// The command runs in its own process group. When the timeout is reached, the whole process
// group is killed, including processes the command started in the background.
func SafeCmdExecution(executable string, args []string, timeout time.Duration, runAs string) (string, error) {
	if _, err := CheckFilePermissionsForExecution(executable); err != nil {
		return "", fmt.Errorf("cannot execute %s: %s", executable, err)
	}
	if err := checkFileArgs(args); err != nil {
		return "", fmt.Errorf("cannot execute %s: %w", executable, err)
	}
	var cmdUser *CmdUser
	if runAs != "" && geteuid() == 0 {
		var err error
		cmdUser, err = LookupCmdUser(runAs)
		if err != nil {
			return "", fmt.Errorf("cannot execute %s: %w", executable, err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmdUser != nil {
		cmd.SysProcAttr.Credential = cmdUser.credential()
		cmd.Env = cmdUser.environment(os.Environ())
	}
	cmd.Cancel = func() error {
		// the process group ID is the PID of the command (Setpgid)
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = cmdWaitDelay

	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			ui.Warning("Command timed out: %s", executable)
			return "", fmt.Errorf("command %s timed out after %s: %w", executable, timeout, err)
		}

		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			ui.Warning("Command failed to execute: %s: %s%s", executable, string(exitError.Stderr), cmdUser.hint())
			return "", err
		}

		if errors.Is(err, exec.ErrWaitDelay) {
			// the command itself succeeded, but a process it started in the background
			// still holds its output open: use what the command wrote
			ui.Debug("Command %s exited, but a process it started keeps its output open", executable)
		} else {
			// e.g. the file is not executable (anymore)
			ui.Warning("Command failed to execute: %s: %v%s", executable, err, cmdUser.hint())
			return "", err
		}
	}

	strout := string(out)
	strout = strings.Trim(strout, "\n")

	return strout, nil
}

// checkFileArgs checks every file that an argument names with CheckFilePermissionsForExecution. An interpreter runs
// a script given as argument, so a script that a user can change would let that user run anything as root, although
// the interpreter itself passes the check.
//
// An argument names a file if it is a path (relative ones are taken from the working directory of fan2go, like the
// command does), if its part after the first "=" is an absolute path ("--file=/path"), or if it is a short option
// with an attached absolute path ("-r/path"). Every existing file counts except directories and devices owned by root,
// so a user can't replace a script with a FIFO and write the commands into it.
//
// This can't find every file a command reads: paths inside an argument (e.g. "bash -c 'source /path'"), files the
// command opens on its own, and the directories above a file are not checked.
func checkFileArgs(args []string) error {
	for _, arg := range args {
		for _, path := range pathsInArgument(arg) {
			if err := checkFileArg(path); err != nil {
				return fmt.Errorf("argument %s: %w", arg, err)
			}
		}
	}
	return nil
}

// pathsInArgument returns the paths that arg may name, see checkFileArgs.
func pathsInArgument(arg string) []string {
	if arg == "" {
		return nil
	}
	paths := []string{arg}
	if _, value, found := strings.Cut(arg, "="); found && filepath.IsAbs(value) {
		paths = append(paths, value)
	}
	if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' && filepath.IsAbs(arg[2:]) {
		paths = append(paths, arg[2:])
	}
	return paths
}

// checkFileArg checks the file at path, if there is one, see checkFileArgs.
func checkFileArg(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		// no file, e.g. a value like "128", or a path below a file
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return nil
	}
	if info.Mode()&os.ModeDevice != 0 {
		// only root can create a device, and one owned by root (e.g. /dev/null) can't hold a script
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == 0 {
			return nil
		}
	}
	_, err = CheckFilePermissionsForExecution(path)
	return err
}
