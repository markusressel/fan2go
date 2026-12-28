package configuration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestValidateFans_CmdFanMode(t *testing.T) {
	setMode := &ExecConfig{Exec: "/usr/bin/true", Args: []string{"--mode=%mode%"}}
	getMode := &ExecConfig{Exec: "/usr/bin/true"}
	tests := map[string]struct {
		setMode, getMode *ExecConfig
		active           string
		wantErr          string
	}{
		"none":              {},
		"setMode":           {setMode: setMode},
		"setMode, getMode":  {setMode: setMode, getMode: getMode, active: "auto"},
		"getMode only":      {getMode: getMode, wantErr: "fan fan: cmd.getMode needs cmd.setMode"},
		"no placeholder":    {setMode: &ExecConfig{Exec: "/usr/bin/true", Args: []string{"%pwm%"}}, wantErr: "cmd.setMode.args must contain %mode%"},
		"setMode, no exec":  {setMode: &ExecConfig{Args: []string{"%mode%"}}, wantErr: "setMode executable is missing"},
		"getMode, no exec":  {setMode: setMode, getMode: &ExecConfig{}, wantErr: "getMode executable is missing"},
		"negative timeout":  {setMode: &ExecConfig{Exec: "/usr/bin/true", Args: []string{"%mode%"}, Timeout: UnitDuration(-time.Second)}, wantErr: "cmd.setMode.timeout must be >= 0"},
		"number of a mode":  {setMode: setMode, active: "2"},
		"driver mode":       {setMode: setMode, active: "5", wantErr: "invalid controlMode.active 5: cmd fans support only auto (2), pwm (1) and disabled (0)"},
		"driver mode, none": {active: "5"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fan := FanConfig{ID: "fan", Curve: "curve", Cmd: &CmdFanConfig{
				SetPwm: &ExecConfig{Exec: "/usr/bin/true"}, SetMode: tt.setMode, GetMode: tt.getMode,
			}}
			if tt.active != "" {
				active := ControlModeValue(tt.active)
				fan.ControlMode = &ControlModeConfig{Active: &active}
			}

			err := validateFans(&Configuration{Curves: []CurveConfig{{ID: "curve"}}, Fans: []FanConfig{fan}})

			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestContainsCmdRunningAsCmdUser_ModeCommands(t *testing.T) {
	root := &ExecConfig{Exec: "/usr/bin/true", RunAsRoot: true}
	config := func(cmd *CmdFanConfig) *Configuration {
		return &Configuration{Fans: []FanConfig{{ID: "fan", Cmd: cmd}}}
	}

	assert.False(t, containsCmdRunningAsCmdUser(config(&CmdFanConfig{SetPwm: root, SetMode: root, GetMode: root})))
	assert.True(t, containsCmdRunningAsCmdUser(config(&CmdFanConfig{SetPwm: root, SetMode: &ExecConfig{Exec: "/usr/bin/true"}})))
	assert.True(t, containsCmdRunningAsCmdUser(config(&CmdFanConfig{SetPwm: root, SetMode: root, GetMode: &ExecConfig{Exec: "/usr/bin/true"}})))
}

func TestWarnAboutControlModeWithoutEffect(t *testing.T) {
	auto, pwm := ControlModeValue("auto"), ControlModeValue("pwm")
	autoOnExit := &ControlModeConfig{Active: &pwm, OnExit: &OnExitConfig{ControlMode: &auto}}
	file := FanConfig{ID: "fan", File: &FileFanConfig{Path: "/tmp/fan"}, ControlMode: autoOnExit}
	cmd := FanConfig{ID: "fan", Cmd: &CmdFanConfig{}, ControlMode: autoOnExit}
	cmdWithMode := FanConfig{ID: "fan", Cmd: &CmdFanConfig{SetMode: &ExecConfig{}}, ControlMode: autoOnExit}
	cmdManual := FanConfig{ID: "fan", Cmd: &CmdFanConfig{}, ControlMode: &ControlModeConfig{Active: &pwm, OnExit: &OnExitConfig{ControlMode: &pwm}}}
	hwmon := FanConfig{ID: "fan", HwMon: &HwMonFanConfig{}, ControlMode: autoOnExit}

	warnings := captureWarnings(t)
	for _, fan := range []FanConfig{cmdWithMode, cmdManual, hwmon, {ID: "fan", Cmd: &CmdFanConfig{}}} {
		warnAboutControlModeWithoutEffect(fan)
	}
	assert.Empty(t, warnings.String())

	warnAboutControlModeWithoutEffect(cmd)
	assert.Contains(t, warnings.String(), "controlMode.onExit.mode: auto has no effect, a cmd fan needs cmd.setMode for it")
	assert.NotContains(t, warnings.String(), "controlMode.active")

	warnings.Reset()
	warnAboutControlModeWithoutEffect(file)
	assert.Contains(t, warnings.String(), "controlMode.onExit.mode: auto has no effect, a file fan has no control mode")
}
