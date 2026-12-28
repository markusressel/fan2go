package fan

import (
	"fmt"
	"github.com/markusressel/fan2go/cmd/global"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/pterm/pterm"
	"github.com/spf13/cobra"
	"strconv"
	"strings"
)

var modeCmd = &cobra.Command{
	Use:   "mode [auto|pwm|disabled|0|1|2]",
	Short: "Get or set the control mode of a fan",
	Long: `Without a value, prints the current control mode of the fan. With a value (auto, pwm, disabled, or the
pwm_enable value 0 for disabled, 1 for pwm, 2 for auto), writes it to the fan; this is refused while the fan2go
daemon runs, because it controls the fan and would overwrite the value.`,
	Args: cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		pterm.DisableOutput()

		fan, err := getFan(fanId)
		if err != nil {
			return err
		}

		var controlMode fans.ControlMode
		if len(args) > 0 {
			firstArg := args[0]
			argAsInt, err := strconv.Atoi(firstArg)
			if err != nil {
				switch strings.ToLower(firstArg) {
				case "auto":
					controlMode = fans.ControlModeAutomatic
				case "pwm":
					controlMode = fans.ControlModePWM
				case "disabled":
					controlMode = fans.ControlModeDisabled
				default:
					return fmt.Errorf("unknown mode: %s, must be an integer in (0..2) or one of: 'auto', 'pwm', 'disabled'", firstArg)
				}
			} else {
				controlMode = fans.ControlMode(argAsInt)
				switch controlMode {
				case fans.ControlModeAutomatic, fans.ControlModePWM, fans.ControlModeDisabled:
					break
				default:
					return fmt.Errorf("unknown mode: %d, must be an integer in (0..2) or one of: 'auto', 'pwm', 'disabled'", argAsInt)
				}
			}
			release, err := lockFanForWriting(configuration.CurrentConfig.DbPath, fan.GetId(), "control mode")
			if err != nil {
				return err
			}
			defer release()
			if controlMode != fans.ControlModePWM && !fan.Supports(fans.FeatureControlModeWrite) {
				// without this, a file fan or a cmd fan without setMode would ignore the mode
				return fmt.Errorf("fan %s has no control mode that can be set (a cmd fan needs cmd.setMode): %w", fan.GetId(), global.ErrNotSupported)
			}
			err = fan.SetControlMode(controlMode)
			if err != nil {
				return err
			}
		}

		// a cmd fan with setMode, but without getMode: print the mode that was set
		canOnlyWrite := fan.Supports(fans.FeatureControlModeWrite) && !fan.Supports(fans.FeatureControlModeRead)
		if canOnlyWrite && len(args) == 0 {
			return fmt.Errorf("fan %s can't read its control mode: %w", fan.GetId(), global.ErrNotSupported)
		}
		if !canOnlyWrite {
			controlMode, err = fan.GetControlMode()
			if err != nil {
				return err
			}
		}

		out := cmd.OutOrStdout()
		switch controlMode {
		case fans.ControlModeDisabled:
			_, err = fmt.Fprintf(out, "No control, 100%% all the time (%d)\n", controlMode)
		case fans.ControlModePWM:
			_, err = fmt.Fprintf(out, "Manual PWM control, gives fan2go control (%d)\n", controlMode)
		case fans.ControlModeAutomatic:
			_, err = fmt.Fprintf(out, "Automatic control by integrated hardware (%d)\n", controlMode)
		default:
			_, err = fmt.Fprintf(out, "Unknown (%d)\n", controlMode)
		}
		return err
	},
}

func init() {
	Command.AddCommand(modeCmd)
}
