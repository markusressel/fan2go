package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/pterm/pterm/putils"

	"github.com/markusressel/fan2go/cmd/config"
	"github.com/markusressel/fan2go/cmd/curve"
	"github.com/markusressel/fan2go/cmd/fan"
	"github.com/markusressel/fan2go/cmd/global"
	"github.com/markusressel/fan2go/cmd/sensor"
	"github.com/markusressel/fan2go/internal"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
	"github.com/pterm/pterm"
	"github.com/spf13/cobra"
)

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "fan2go",
	Short: "A daemon to control the fans of a computer.",
	Long: `fan2go is a simple daemon that controls the fans
on your computer based on temperature sensors.`,
	// errors are printed by Execute (or logged before they are returned, see loggedError), not by cobra
	SilenceErrors: true,
	// runs after the flags and arguments have been parsed, for every command
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// cobra checks these only after this hook; check them first, so they still print the usage
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return err
		}
		if err := cmd.ValidateFlagGroups(); err != nil {
			return err
		}
		// errors from here on are no usage errors
		cmd.SilenceUsage = true
		if isHelpOrCompletion(cmd) {
			// these don't use the config
			return nil
		}
		return initConfigErr
	},
	// this is the default command to run when no subcommand is specified
	RunE: func(cmd *cobra.Command, args []string) error {
		// errors returned from here on are logged here already, so Execute doesn't print them again.
		// They still set the exit code (see exitCode).
		printHeader()

		// on a config error, the daemon doesn't run (and systemd doesn't restart it): hand back the fans an
		// earlier run didn't (e.g. it was killed) now, see handBackDbPath
		configPath, err := configuration.DetectAndReadConfigFile()
		if err != nil {
			errorAndNotify("Config Loading Error", "%v", err)
			handBackFans(configuration.DefaultDbPath(), nil)
			return loggedError{err}
		}
		ui.Info("Using configuration file at: %s", configPath)
		configuration.CurrentConfig, err = configuration.LoadConfig()
		if err != nil {
			errorAndNotify("Config Loading Error", "%v", err)
			handBackFans(handBackDbPath(configPath), nil)
			return loggedError{err}
		}
		err = configuration.ValidateConfig(&configuration.CurrentConfig, configPath)
		if err != nil {
			errorAndNotify("Config Validation Error", "%v", err)
			handBackFans(handBackDbPath(configPath), nil)
			return loggedError{err}
		}

		err = runDaemon()
		if err != nil {
			title := "Fatal Error"
			if configuration.IsConfigError(err) {
				title = "Config Error"
			}
			errorAndNotify(title, "%v", err)
			return loggedError{err}
		}
		return nil
	},
}

// isHelpOrCompletion returns whether cmd is the help command or one of the shell completion commands
func isHelpOrCompletion(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			return true
		}
	}
	return false
}

// initConfigErr is the error of configuration.InitConfig, which runs before every command
var initConfigErr error

// runDaemon runs the daemon until it is stopped, replaceable in tests
var runDaemon = internal.RunDaemon

// handBackDbPath returns the database for the hand back after a config error of the config file at configPath: the
// dbPath of the config if the config file passes the permission check of a config with cmd fans (owned by root, not
// writable by group or others: the error is a mistake of the admin), else the default dbPath. A rejected config
// that others can change must not decide which database fan2go reads the saved fan configs from. The saved configs
// of cmd and file fans are only used if the database passes its own check (see persistence.CheckDatabaseTrust).
func handBackDbPath(configPath string) string {
	if configPath != "" {
		if _, err := checkConfigPermissions(configPath); err == nil {
			return configuration.UnvalidatedDbPath()
		}
	}
	return configuration.DefaultDbPath()
}

// checkConfigPermissions checks the permissions of the config file, replaceable in tests
var checkConfigPermissions = util.CheckFilePermissionsForExecution

// handBackFans hands back the fans that an earlier run didn't hand back, replaceable in tests
var handBackFans = internal.HandBackFansOfEarlierRun

// errorAndNotify logs an error and sends a desktop notification about it, replaceable in tests
var errorAndNotify = ui.ErrorAndNotify

// loggedError marks an error that has already been logged, so Execute only sets the exit code for it
type loggedError struct {
	error
}

func (e loggedError) Unwrap() error {
	return e.error
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&global.CfgFile, "config", "c", "", "config file (default: the first fan2go.yaml found in "+configuration.ConfigSearchPathsDescription()+")")
	rootCmd.PersistentFlags().BoolVarP(&global.NoColor, "no-color", "", false, "Disable all terminal output coloration")
	rootCmd.PersistentFlags().BoolVarP(&global.NoStyle, "no-style", "", false, "Disable all terminal output styling")
	rootCmd.PersistentFlags().BoolVarP(&global.Verbose, "verbose", "v", false, "More verbose output")

	rootCmd.AddCommand(config.Command)

	rootCmd.AddCommand(fan.Command)
	rootCmd.AddCommand(curve.Command)
	rootCmd.AddCommand(sensor.Command)
}

func setupUi() {
	ui.SetDebugEnabled(global.Verbose)
	if global.Verbose {
		pterm.Info.Println("Verbose output enabled")
	}

	if global.NoColor {
		pterm.DisableColor()
		pterm.Info.Println("Color output disabled")
	}
	if global.NoStyle {
		pterm.DisableStyling()
		pterm.Info.Println("Styled output disabled")
	}
}

// Print a large text with the LetterStyle from the standard theme.
func printHeader() {
	err := pterm.DefaultBigText.WithLetters(
		putils.LettersFromStringWithStyle("fan", pterm.NewStyle(pterm.FgLightBlue)),
		putils.LettersFromStringWithStyle("2", pterm.NewStyle(pterm.FgWhite)),
		putils.LettersFromStringWithStyle("go", pterm.NewStyle(pterm.FgLightBlue)),
	).Render()
	if err != nil {
		fmt.Println("fan2go")
	}
	ui.Info("Version: %s", global.Version)
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
// It returns the exit code for the process (see exitcodes.go).
func Execute() int {
	cobra.OnInitialize(func() {
		initConfigErr = configuration.InitConfig(global.CfgFile)
		setupUi()
	})

	err := rootCmd.Execute()
	if err != nil {
		printUnloggedError(os.Stderr, err)
	}
	return exitCode(err)
}

// printUnloggedError prints the given error, unless it has been logged already (see loggedError)
func printUnloggedError(w io.Writer, err error) {
	var logged loggedError
	if !errors.As(err, &logged) {
		// not through pterm: some commands disable its output
		_, _ = fmt.Fprintln(w, "Error:", err)
	}
}
