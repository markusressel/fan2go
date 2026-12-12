package nfpm_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests run postinstall.sh with stubs of systemctl and fan2go in PATH, which log their arguments. Nothing on the
// system is changed.

const systemctlStub = `#!/bin/sh
echo "systemctl $*" >> "$STUB_LOG"
case "$1" in
  is-active) exit "$STUB_ACTIVE_STATUS" ;;
  show) printf '%s\n' "$STUB_EXEC_START" ;;
esac
exit 0
`

const sysusersStub = `#!/bin/sh
echo "systemd-sysusers $*" >> "$STUB_LOG"
exit 0
`

const fan2goStub = `#!/bin/sh
echo "fan2go $* (cwd $(pwd))" >> "$STUB_LOG"
echo "Validation failed: some error"
exit "$STUB_VALIDATE_STATUS"
`

const defaultExecStart = "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go -c /etc/fan2go/fan2go.yaml --no-style ; " +
	"ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }"

type postinstallRun struct {
	log    string
	stderr string
}

// shells returns the POSIX shells to run the script with: sh, and dash if it is installed (on systems where sh is
// bash, dash catches bash-only syntax).
func shells() []string {
	result := []string{"sh"}
	if _, err := exec.LookPath("dash"); err == nil {
		result = append(result, "dash")
	}
	return result
}

func runPostinstall(t *testing.T, shell string, activeStatus int, validateStatus int, execStart string, args ...string) postinstallRun {
	t.Helper()
	dir := t.TempDir()
	// the script only acts if systemd runs (/run/systemd/system exists): run a copy that checks a directory of the
	// test instead, so the tests run (and behave the same) on every system
	systemdDir := filepath.Join(dir, "run-systemd-system")
	require.NoError(t, os.Mkdir(systemdDir, 0o755))
	script, err := os.ReadFile("postinstall.sh")
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(script), "/run/systemd/system"))
	scriptPath := filepath.Join(dir, "postinstall.sh")
	require.NoError(t, os.WriteFile(scriptPath,
		[]byte(strings.Replace(string(script), "/run/systemd/system", systemdDir, 1)), 0o755))

	binDir := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(binDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(systemctlStub), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "fan2go"), []byte(fan2goStub), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "systemd-sysusers"), []byte(sysusersStub), 0o755))
	logFile := filepath.Join(dir, "log")

	cmd := exec.Command(shell, append([]string{scriptPath}, args...)...)
	cmd.Env = []string{
		// the stubs come first; the rest is needed for sed, head, ...
		"PATH=" + binDir + ":/usr/bin:/bin",
		"STUB_LOG=" + logFile,
		"STUB_ACTIVE_STATUS=" + strconv.Itoa(activeStatus),
		"STUB_VALIDATE_STATUS=" + strconv.Itoa(validateStatus),
		"STUB_EXEC_START=" + execStart,
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), "postinstall.sh must always exit 0, stderr: %s", stderr.String())

	logData, err := os.ReadFile(logFile)
	if err != nil && !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return postinstallRun{log: string(logData), stderr: stderr.String()}
}

func TestPostinstall_UpgradeWithValidConfig_Restarts(t *testing.T) {
	for _, shell := range shells() {
		for _, args := range [][]string{{"configure", "0.16.0"}, {"2"}} {
			// WHEN
			run := runPostinstall(t, shell, 0, 0, defaultExecStart, args...)

			// THEN
			assert.Contains(t, run.log, "fan2go --no-style -c /etc/fan2go/fan2go.yaml config validate (cwd /)", shell)
			assert.Contains(t, run.log, "systemctl try-restart fan2go.service", shell)
			assert.Empty(t, run.stderr, shell)
		}
	}
}

func TestPostinstall_UpgradeWithInvalidConfig_DoesNotRestart(t *testing.T) {
	for _, shell := range shells() {
		for _, args := range [][]string{{"configure", "0.16.0"}, {"2"}} {
			// WHEN
			run := runPostinstall(t, shell, 0, 78, defaultExecStart, args...)

			// THEN
			assert.Contains(t, run.log, "config validate", shell)
			assert.NotContains(t, run.log, "try-restart", shell)
			assert.Contains(t, run.stderr, "exited with 78", shell)
			assert.Contains(t, run.stderr, "(config file: /etc/fan2go/fan2go.yaml;", shell)
			assert.Contains(t, run.stderr, "  Validation failed: some error", shell)
			assert.Contains(t, run.stderr, "NOT restarted", shell)
			assert.Contains(t, run.stderr, "sudo fan2go -c /etc/fan2go/fan2go.yaml config validate", shell)
			assert.Contains(t, run.stderr, "sudo systemctl restart fan2go", shell)
		}
	}
}

func TestPostinstall_UpgradeWithInactiveService_DoesNotValidateOrRestart(t *testing.T) {
	for _, shell := range shells() {
		// WHEN
		run := runPostinstall(t, shell, 3, 78, defaultExecStart, "configure", "0.16.0")

		// THEN
		assert.Contains(t, run.log, "systemctl is-active", shell)
		assert.NotContains(t, run.log, "config validate", shell)
		// try-restart doesn't start an inactive service, the script doesn't need to call it
		assert.NotContains(t, run.log, "try-restart", shell)
		assert.Empty(t, run.stderr, shell)
	}
}

func TestPostinstall_NewInstall_DoesNothing(t *testing.T) {
	for _, shell := range shells() {
		for _, args := range [][]string{{"configure", ""}, {"configure"}, {"1"}} {
			// WHEN
			run := runPostinstall(t, shell, 0, 0, defaultExecStart, args...)

			// THEN
			assert.Equal(t, "systemd-sysusers /usr/lib/sysusers.d/fan2go.conf\nsystemctl daemon-reload\n", run.log, shell)
			assert.Empty(t, run.stderr, shell)
		}
	}
}

func TestPostinstall_ConfigFileFromExecStart(t *testing.T) {
	tests := []struct {
		name      string
		execStart string
		expected  string
	}{
		{"short flag", "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go -c /srv/f.yaml --no-style ; ignore_errors=no }",
			"fan2go --no-style -c /srv/f.yaml config validate"},
		{"long flag", "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go --no-style --config /srv/f.yaml ; ignore_errors=no }",
			"fan2go --no-style -c /srv/f.yaml config validate"},
		{"long flag with =", "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go --config=/srv/f.yaml ; ignore_errors=no }",
			"fan2go --no-style -c /srv/f.yaml config validate"},
		{"short flag attached", "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go -c/srv/f.yaml ; ignore_errors=no }",
			"fan2go --no-style -c /srv/f.yaml config validate"},
		{"no flag", "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go --no-style ; ignore_errors=no }",
			"fan2go --no-style config validate"},
		{"no ExecStart", "", "fan2go --no-style config validate"},
	}
	for _, shell := range shells() {
		for _, tt := range tests {
			t.Run(shell+"/"+tt.name, func(t *testing.T) {
				// WHEN
				run := runPostinstall(t, shell, 0, 0, tt.execStart, "configure", "0.16.0")

				// THEN
				assert.Contains(t, run.log, tt.expected+" (cwd /)")
				assert.Contains(t, run.log, "systemctl try-restart fan2go.service")
			})
		}
	}
}

// The ExecStart arguments are split into words, but not expanded as globs.
func TestPostinstall_ConfigFileFromExecStart_IsNotGlobbed(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a.yaml"))
	pattern := filepath.Join(dir, "*.yaml")
	execStart := "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go -c " + pattern + " ; ignore_errors=no }"
	for _, shell := range shells() {
		// WHEN
		run := runPostinstall(t, shell, 0, 78, execStart, "configure", "0.16.0")

		// THEN
		assert.Contains(t, run.log, "fan2go --no-style -c "+pattern+" config validate", shell)
		assert.Contains(t, run.stderr, "(config file: "+pattern+";", shell)
	}
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
}

func TestPostinstall_Upgrade_CreatesTheUserBeforeValidating(t *testing.T) {
	for _, shell := range shells() {
		// WHEN
		run := runPostinstall(t, shell, 0, 0, defaultExecStart, "configure", "0.16.0")

		// THEN: the validation checks that the cmdUser exists
		sysusers := strings.Index(run.log, "systemd-sysusers /usr/lib/sysusers.d/fan2go.conf")
		validate := strings.Index(run.log, "config validate")
		require.GreaterOrEqual(t, sysusers, 0, shell)
		assert.Less(t, sysusers, validate, shell)
	}
}
