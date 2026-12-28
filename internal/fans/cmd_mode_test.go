package fans

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellCommand returns a command that runs script in a shell, as the user running the tests.
func shellCommand(script string) *configuration.ExecConfig {
	return &configuration.ExecConfig{Exec: "/bin/sh", Args: []string{"-c", script}, RunAsRoot: true}
}

func TestCmdFan_SetControlMode_RunsSetModeWithTheNameOfTheMode(t *testing.T) {
	for mode, name := range map[ControlMode]string{
		ControlModeDisabled:  "disabled",
		ControlModePWM:       "pwm",
		ControlModeAutomatic: "auto",
	} {
		t.Run(name, func(t *testing.T) {
			// GIVEN
			modeFile := filepath.Join(t.TempDir(), "mode")
			fan := &CmdFan{Config: configuration.FanConfig{ID: "fan", Cmd: &configuration.CmdFanConfig{
				SetMode: shellCommand(fmt.Sprintf("echo %%mode%% > %s", modeFile)),
				GetMode: shellCommand("cat " + modeFile),
			}}}

			// WHEN
			require.NoError(t, fan.SetControlMode(mode))

			// THEN
			content, err := os.ReadFile(modeFile)
			require.NoError(t, err)
			assert.Equal(t, name+"\n", string(content))
			result, err := fan.GetControlMode()
			assert.NoError(t, err)
			assert.Equal(t, mode, result)
		})
	}
}

func TestCmdFan_SetControlMode_Errors(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker")
	fan := &CmdFan{Config: configuration.FanConfig{ID: "fan", Cmd: &configuration.CmdFanConfig{
		SetMode: shellCommand("touch " + marker + "; exit 1; : %mode%"),
	}}}

	assert.ErrorContains(t, fan.SetControlMode(5), "no control mode 5")
	assert.ErrorContains(t, fan.SetControlMode(ControlModeUnknown), "no control mode -1")
	assert.NoFileExists(t, marker, "the command must not run with an unknown mode")

	assert.Error(t, fan.SetControlMode(ControlModeAutomatic), "a failed command is an error")
	assert.FileExists(t, marker)
}

func TestCmdFan_GetControlMode_Output(t *testing.T) {
	tests := map[string]struct {
		output  string
		want    ControlMode
		wantErr bool
	}{
		"auto":        {output: "auto", want: ControlModeAutomatic},
		"automatic":   {output: "Automatic", want: ControlModeAutomatic},
		"pwm":         {output: "pwm", want: ControlModePWM},
		"manual":      {output: "manual", want: ControlModePWM},
		"disabled":    {output: "disabled", want: ControlModeDisabled},
		"number":      {output: "2", want: ControlModeAutomatic},
		"spaces":      {output: " auto ", want: ControlModeAutomatic},
		"driver mode": {output: "5", wantErr: true},
		"negative":    {output: "-1", wantErr: true},
		"other word":  {output: "turbo", wantErr: true},
		"empty":       {output: "", wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fan := &CmdFan{Config: configuration.FanConfig{ID: "fan", Cmd: &configuration.CmdFanConfig{
				SetMode: shellCommand(": %mode%"),
				GetMode: shellCommand("echo '" + tt.output + "'"),
			}}}

			mode, err := fan.GetControlMode()

			if tt.wantErr {
				assert.ErrorContains(t, err, "is not a control mode")
				assert.Equal(t, ControlModeUnknown, mode)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.want, mode)
		})
	}
}

func TestCmdFan_ControlModeFeatures(t *testing.T) {
	newFan := func(cmd configuration.CmdFanConfig) *CmdFan {
		return &CmdFan{Config: configuration.FanConfig{ID: "fan", Cmd: &cmd}}
	}

	// without setMode: always in manual mode
	fan := newFan(configuration.CmdFanConfig{})
	assert.False(t, fan.Supports(FeatureControlModeWrite))
	assert.False(t, fan.Supports(FeatureControlModeRead))

	// only setMode: the mode is unknown, not manual. A failed setMode would be ignored otherwise.
	fan = newFan(configuration.CmdFanConfig{SetMode: shellCommand(": %mode%")})
	assert.True(t, fan.Supports(FeatureControlModeWrite))
	assert.False(t, fan.Supports(FeatureControlModeRead))
	mode, err := fan.GetControlMode()
	assert.ErrorContains(t, err, "no getMode command configured")
	assert.Equal(t, ControlModeUnknown, mode)

	fan = newFan(configuration.CmdFanConfig{SetMode: shellCommand(": %mode%"), GetMode: shellCommand("echo auto")})
	assert.True(t, fan.Supports(FeatureControlModeWrite))
	assert.True(t, fan.Supports(FeatureControlModeRead))
}
