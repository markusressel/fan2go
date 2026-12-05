package fan

import (
	"errors"

	"github.com/markusressel/fan2go/internal"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/spf13/cobra"
)

var resetCmd = &cobra.Command{
	Use:   "reset",
	Short: "Reset all data associated with a given fan",
	Long: `Deletes the saved analysis data of the fan, so it is analyzed again on the next start of the daemon.

If fan2go didn't hand the fan back completely the last time it ran (it was killed, crashed or its restore
failed), the database also contains the original state of the fan. Then the fan is handed back to that state first
(like on exit, with the controlMode.onExit saved with it), and the saved state is deleted, also if that didn't work.
This also works for a fan that is not configured anymore: use the id from the warning the daemon logs on start.

Stop the fan2go daemon first: the command refuses to run while it uses the same database.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		fan, err := getFan(fanId)
		if err != nil && !errors.Is(err, errFanNotConfigured) {
			return err
		}
		notConfigured := err

		dbPath := configuration.CurrentConfig.DbPath
		ui.Info("Using persistence at: %s", dbPath)

		p, release, err := openPersistenceExclusively(dbPath)
		if err != nil {
			return err
		}
		defer release()

		// before the analysis data is deleted: the hand back maps onExit.speed through the saved pwmMap
		found, err := internal.ResetSavedFanState(p, fanId)
		if err != nil {
			return err
		}
		if fan == nil {
			if !found {
				return notConfigured
			}
			ui.Success("Done!")
			return nil
		}

		err = p.DeleteFanRpmData(fan)
		if err != nil {
			return err
		}
		err = p.DeleteFanSetPwmToGetPwmMap(fan.GetId())
		if err != nil {
			return err
		}
		err = p.DeleteFanPwmMap(fan.GetId())
		if err != nil {
			return err
		}
		err = p.DeleteFanAnalysisInfo(fan.GetId())

		if err == nil {
			ui.Success("Done!")
		}

		return err
	},
}

func init() {
	Command.AddCommand(resetCmd)
}
