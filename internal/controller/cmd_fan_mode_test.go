package controller

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cmdFanDevice is a device controlled by the commands of a cmd fan: every command that writes appends a line to log.
type cmdFanDevice struct {
	dir string
}

func (d cmdFanDevice) command(script string) *configuration.ExecConfig {
	script = strings.ReplaceAll(script, "$DIR", d.dir)
	return &configuration.ExecConfig{Exec: "/bin/sh", Args: []string{"-c", script}, RunAsRoot: true}
}

func (d cmdFanDevice) write(t *testing.T, name string, content string) {
	require.NoError(t, os.WriteFile(filepath.Join(d.dir, name), []byte(content), 0o600))
}

// takeLog returns the writes since the last call.
func (d cmdFanDevice) takeLog(t *testing.T) []string {
	content, err := os.ReadFile(filepath.Join(d.dir, "log"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(d.dir, "log")))
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}

func TestCmdFan_ControlMode_TakeControlAndRestore(t *testing.T) {
	const (
		setMode       = "echo mode=%mode% >> $DIR/log; echo %mode% > $DIR/mode"
		setModeNoAuto = "echo mode=%mode% >> $DIR/log; [ %mode% != auto ]"
		getMode       = "cat $DIR/mode"
		getPwm        = "cat $DIR/pwm"
	)
	auto := configuration.ControlModeValue("auto")
	speed := 90
	tests := map[string]struct {
		setMode, getMode, getPwm string
		originalMode             string
		onExit                   *configuration.OnExitConfig
		wantTakeControl          []string
		wantRestore              []string
	}{
		"original mode auto": {
			setMode: setMode, getMode: getMode, getPwm: getPwm, originalMode: "auto",
			wantTakeControl: []string{"mode=pwm"}, wantRestore: []string{"mode=auto"},
		},
		"original mode pwm": {
			setMode: setMode, getMode: getMode, getPwm: getPwm, originalMode: "pwm",
			wantTakeControl: []string{"mode=pwm"}, wantRestore: []string{"mode=pwm", "pwm=70"},
		},
		"no getMode: handed back to auto": {
			setMode: setMode, getPwm: getPwm, originalMode: "auto",
			wantTakeControl: []string{"mode=pwm"}, wantRestore: []string{"mode=auto"},
		},
		"no getMode, onExit speed": {
			setMode: setMode, originalMode: "auto", onExit: &configuration.OnExitConfig{Speed: &speed},
			wantTakeControl: []string{"mode=pwm"}, wantRestore: []string{"pwm=90"},
		},
		"auto fails, PWM unknown: full speed": {
			setMode: setModeNoAuto, originalMode: "auto",
			wantTakeControl: []string{"mode=pwm"}, wantRestore: []string{"mode=auto", "pwm=255"},
		},
		"no setMode, onExit mode auto: original PWM": {
			getPwm: getPwm, originalMode: "auto", onExit: &configuration.OnExitConfig{ControlMode: &auto},
			wantRestore: []string{"pwm=70"},
		},
		"no setMode, onExit mode auto, PWM unknown: full speed": {
			originalMode: "auto", onExit: &configuration.OnExitConfig{ControlMode: &auto},
			wantRestore: []string{"pwm=255"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			device := cmdFanDevice{dir: t.TempDir()}
			device.write(t, "mode", tt.originalMode)
			device.write(t, "pwm", "70")
			cmd := &configuration.CmdFanConfig{SetPwm: device.command("echo pwm=%pwm% >> $DIR/log; echo %pwm% > $DIR/pwm")}
			if tt.setMode != "" {
				cmd.SetMode = device.command(tt.setMode)
			}
			if tt.getMode != "" {
				cmd.GetMode = device.command(tt.getMode)
			}
			if tt.getPwm != "" {
				cmd.GetPwm = device.command(tt.getPwm)
			}
			fan := &fans.CmdFan{Config: configuration.FanConfig{
				ID: "fan", Cmd: cmd,
				PwmMap:      &configuration.PwmMapConfig{Identity: &configuration.PwmMapIdentityConfig{}},
				ControlMode: &configuration.ControlModeConfig{OnExit: tt.onExit},
			}}
			controller := &DefaultFanController{fan: fan}
			require.NoError(t, controller.storeCurrentFanState())

			// WHEN
			require.NoError(t, takeManualControl(fan))

			// THEN
			assert.Equal(t, tt.wantTakeControl, device.takeLog(t))

			// WHEN
			require.NoError(t, fan.SetPwm(20))
			device.takeLog(t)
			controller.restoreControlMode()

			// THEN
			assert.Equal(t, tt.wantRestore, device.takeLog(t))
		})
	}
}

func TestCmdFan_TakeManualControl_SetModeFails(t *testing.T) {
	device := cmdFanDevice{dir: t.TempDir()}
	cmd := &configuration.CmdFanConfig{SetMode: device.command("exit 1; : %mode%")}
	fan := &fans.CmdFan{Config: configuration.FanConfig{ID: "fan", Cmd: cmd}}

	assert.ErrorContains(t, takeManualControl(fan), "can't control the fan")

	// the fan is in manual mode anyway
	cmd.GetMode = device.command("echo pwm")
	assert.NoError(t, takeManualControl(fan))
}
