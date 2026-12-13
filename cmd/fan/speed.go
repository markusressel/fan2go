package fan

import (
	"fmt"
	"strconv"

	"github.com/markusressel/fan2go/cmd/global"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/pterm/pterm"
	"github.com/spf13/cobra"
)

var speedCmd = &cobra.Command{
	Use:   "speed [0..255]",
	Short: "Get or set the raw PWM value of a fan (0..255)",
	Long: `Without a value, prints the current PWM value of the fan, e.g. "128 (50 %)". A fan that can't read its PWM value
prints an error to stderr and exits with code 69. With a value, writes it to the fan; this is
refused while the fan2go daemon runs, because it controls the fan and would overwrite the value.

The value is a raw PWM value (0..255): it is written without the minPwm..maxPwm scaling and without the
pwmMap of the fan.`,
	Args: cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		pterm.DisableOutput()

		fan, err := getFan(fanId)
		if err != nil {
			return err
		}

		if len(args) > 0 {
			var pwmValue int
			pwmValue, err = parsePwmValue(args[0])
			if err != nil {
				return err
			}
			release, err := lockFanForWriting(configuration.CurrentConfig.DbPath, fan.GetId(), "speed")
			if err != nil {
				return err
			}
			defer release()
			err = fan.SetPwm(pwmValue)
			return err
		} else {
			if !fan.Supports(fans.FeaturePwmSensor) {
				return fmt.Errorf("fan %s can't read its PWM value: %w", fan.GetId(), global.ErrNotSupported)
			}

			pwm, err := fan.GetPwm()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d (%.0f %%)\n", pwm, float64(pwm)*100/float64(fans.MaxPwmValue))
			return err
		}
	},
}

// parsePwmValue parses a PWM value given on the command line, which must be an integer in [0..255]
func parsePwmValue(arg string) (int, error) {
	pwmValue, err := strconv.Atoi(arg)
	if err != nil {
		return 0, fmt.Errorf("invalid PWM value '%s', must be an integer in [%d..%d]", arg, fans.MinPwmValue, fans.MaxPwmValue)
	}
	if pwmValue < fans.MinPwmValue || pwmValue > fans.MaxPwmValue {
		return 0, fmt.Errorf("invalid PWM value %d, must be in [%d..%d]", pwmValue, fans.MinPwmValue, fans.MaxPwmValue)
	}
	return pwmValue, nil
}

func init() {
	Command.AddCommand(speedCmd)
}
