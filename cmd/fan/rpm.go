package fan

import (
	"fmt"

	"github.com/markusressel/fan2go/cmd/global"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/pterm/pterm"
	"github.com/spf13/cobra"
)

var rpmCmd = &cobra.Command{
	Use:   "rpm",
	Short: "Get the current RPM reading of a fan",
	Long: `Reads the RPM of the fan once and prints it, e.g. "1200 RPM". A fan without an RPM sensor prints an error to
stderr and exits with code 69.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		pterm.DisableOutput()

		fan, err := getFan(fanId)
		if err != nil {
			return err
		}

		if !fan.Supports(fans.FeatureRpmSensor) {
			return fmt.Errorf("fan %s has no RPM sensor: %w", fan.GetId(), global.ErrNotSupported)
		}

		rpm, err := fan.GetRpm()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d RPM\n", rpm)
		return err
	},
}

func init() {
	Command.AddCommand(rpmCmd)
}
