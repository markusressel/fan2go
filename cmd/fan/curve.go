package fan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/guptarohit/asciigraph"
	"github.com/markusressel/fan2go/cmd/global"
	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/persistence"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/mgutz/ansi"
	"github.com/spf13/cobra"
	"github.com/tomlazar/table"
)

var curveCmd = &cobra.Command{
	Use:   "curve",
	Short: "Print the PWM limits and the measured RPM curve of a fan",
	Long: `Prints the minPwm, startPwm and maxPwm of the fan (target values, before the pwmMap), the maxPwmRule that gives
its maxPwm, the values measured by the fan analysis, and a graph of the RPM curve saved in the database. With
--verbose, it also prints the saved RPM curve as JSON (target PWM value: RPM). Works while the daemon runs.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		_, err := configuration.LoadAndValidateConfigFile()
		if err != nil {
			return err
		}

		persistence := persistence.NewPersistence(configuration.CurrentConfig.DbPath)

		var fanList []fans.Fan
		for _, config := range configuration.CurrentConfig.Fans {
			fan, err := fans.NewFan(config)
			if err != nil {
				return fmt.Errorf("unable to process fan configuration: %s: %w", config.ID, err)
			}
			fanList = append(fanList, fan)
		}

		for idx, fan := range fanList {
			if fan.GetId() != fanId {
				continue
			}

			pwmData, fanCurveErr := persistence.LoadFanRpmData(fan)
			var savedCurveData *map[int]float64
			if fanCurveErr == nil {
				savedCurveData = &pwmData
			}
			rows := pwmSettingsRows(fan, savedCurveData, savedSaturationRule(persistence, fan))

			if idx > 0 {
				ui.Printfln("")
				ui.Printfln("")
			}

			// print table
			ui.Println(fan.GetId())
			tab := table.Table{
				Headers: []string{"", ""},
				Rows:    rows,
			}
			var buf bytes.Buffer
			tableErr := tab.WriteTable(&buf, &table.Config{
				ShowIndex:       false,
				Color:           !global.NoColor,
				AlternateColors: true,
				TitleColorCode:  ansi.ColorCode("white+buf"),
				AltColorCodes: []string{
					ansi.ColorCode("white"),
					ansi.ColorCode("white:236"),
				},
			})
			if tableErr != nil {
				return fmt.Errorf("error printing table: %w", tableErr)
			}
			tableString := buf.String()
			ui.Println(tableString)

			// print graph
			if fanCurveErr != nil {
				ui.Println("No fan curve data yet...")
				return nil
			}

			for _, warning := range analyzeCurveDataQuality(pwmData) {
				ui.Warning("Fan %s: %s", fan.GetId(), warning)
			}

			keys := make([]int, 0, len(pwmData))
			for k := range pwmData {
				keys = append(keys, k)
			}
			sort.Ints(keys)

			values := make([]float64, 0, len(keys))
			for _, k := range keys {
				values = append(values, pwmData[k])
			}

			caption := fmt.Sprintf("RPM / PWM (%d points)", len(keys))
			graph := asciigraph.Plot(values, asciigraph.Height(15), asciigraph.Width(100), asciigraph.Caption(caption))
			ui.Println(graph)

			if global.Verbose {
				// Print raw persisted curve data for easy copy/paste.
				rawData, jsonErr := json.MarshalIndent(pwmData, "", "  ")
				if jsonErr != nil {
					ui.Error("Unable to serialize fan curve data to JSON: %v", jsonErr)
				} else {
					ui.Println(string(rawData))
				}
			}

			return nil
		}

		return fmt.Errorf("no fan with id found: %s", fanId)
	},
}

func analyzeCurveDataQuality(pwmData map[int]float64) []string {
	warnings := make([]string, 0, 4)
	if len(pwmData) == 0 {
		return []string{"curve data is empty"}
	}

	keys := make([]int, 0, len(pwmData))
	for k := range pwmData {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	if _, ok := pwmData[fans.MinPwmValue]; !ok {
		warnings = append(warnings, "missing PWM 0 anchor in persisted curve data")
	}
	if _, ok := pwmData[fans.MaxPwmValue]; !ok {
		warnings = append(warnings, "missing PWM 255 anchor in persisted curve data")
	}

	minKey := keys[0]
	maxKey := keys[len(keys)-1]
	if minKey > fans.MinPwmValue || maxKey < fans.MaxPwmValue {
		warnings = append(warnings, fmt.Sprintf("curve domain is truncated to [%d..%d]", minKey, maxKey))
	}

	expectedRangeSize := maxKey - minKey + 1
	if len(keys) < expectedRangeSize {
		warnings = append(warnings, fmt.Sprintf("curve has %d missing PWM keys in [%d..%d]", expectedRangeSize-len(keys), minKey, maxKey))
	}

	return warnings
}

// savedSaturationRule returns the saturation rule saved by the analysis of the fan (see fans.SaturationRule), like the daemon
// uses it: fans.SaturationRuleLegacy if none is saved (data of an older version), and fans.SaturationRuleFullRange if it
// can't be loaded. Fans that aren't analyzed (file, cmd) use fans.SaturationRulePeakRatio.
func savedSaturationRule(p persistence.Persistence, fan fans.Fan) fans.SaturationRule {
	if config := fan.GetConfig(); config.HwMon == nil && config.Nvidia == nil {
		return fans.SaturationRulePeakRatio
	}
	info, err := p.LoadFanAnalysisInfo(fan.GetId())
	if err != nil && !persistence.IsMissingOrCorrupt(err) {
		ui.Warning("Fan %s: unable to load the analysis info, using the full range as maxPwm: %v", fan.GetId(), err)
		return fans.SaturationRuleFullRange
	}
	return info.SaturationRule
}

// pwmSettingsRows attaches the given saved curve data (nil if there is none) to the fan, applies its maxPwm rule
// (see fans.EffectiveSaturationRule) for the given saturation rule saved by its analysis, and returns the rows of the
// PWM settings table of the fan. "Measured Max PWM" is the saturation point (the maxPwm of maxPwmRule: saturation),
// also if the fan doesn't use it, marked "(unverified)" if the analysis didn't verify it.
func pwmSettingsRows(fan fans.Fan, curveData *map[int]float64, savedRule fans.SaturationRule) [][]string {
	measuredStartPwm, measuredMaxPwm := "-", "-"
	if curveData != nil {
		_ = fan.AttachFanRpmCurveData(curveData)
		fans.ApplySaturationRule(fan, fans.EffectiveSaturationRule(fan.GetConfig(), savedRule))
		measuredStartPwm, measuredMaxPwm = measuredPwmBoundaries(fan, *curveData, savedRule)
	}
	return [][]string{
		{"Min PWM", strconv.Itoa(fan.GetMinPwm())},
		{"Start PWM", strconv.Itoa(fan.GetStartPwm())},
		{"Max PWM", strconv.Itoa(fan.GetMaxPwm())},
		{"Max PWM Rule", maxPwmRuleDescription(fan, curveData, savedRule)},
		{"Measured Start PWM", measuredStartPwm},
		{"Measured Max PWM", measuredMaxPwm},
	}
}

// maxPwmRuleDescription says which rule gives the "Max PWM" of the fan (see fans.EffectiveSaturationRule), for the
// given saved curve data (nil if there is none) and the saturation rule saved by its analysis. Like the daemon, it
// recommends a new analysis for data of an older version only if that would lower maxPwm by more than
// fans.LegacySaturationHintMinDifference.
func maxPwmRuleDescription(fan fans.Fan, curveData *map[int]float64, savedRule fans.SaturationRule) string {
	config := fan.GetConfig()
	if config.MaxPwm != nil {
		return "configured maxPwm"
	}
	if !config.UsesSaturationMaxPwm() {
		return fmt.Sprintf("%s: the full range", configuration.MaxPwmFullRange)
	}
	saturation := string(configuration.MaxPwmSaturation)
	initHint := fmt.Sprintf("run 'fan2go fan --id %s init' to use it", fan.GetId())
	if curveData == nil || len(*curveData) == 0 {
		return saturation + ": not analyzed yet, the full range"
	}
	switch savedRule {
	case fans.SaturationRulePeakRatio:
		return fmt.Sprintf("%s: the lowest PWM value with %.0f%% of the peak RPM", saturation, fans.MaxPwmRpmRatio*100)
	case fans.SaturationRuleLegacy:
		description := fmt.Sprintf("%s: RPM curve of an older version, the highest PWM value with %.0f%% of the peak RPM",
			saturation, fans.LegacyMaxPwmRpmRatio*100)
		if needed, _ := fans.LegacyDataNeedsNewAnalysis(fan, *curveData); needed {
			description += " (" + initHint + ")"
		}
		return description
	case fans.SaturationRuleUnverified:
		return fmt.Sprintf("%s: top of the RPM curve not verified, the full range (%s)", saturation, initHint)
	case fans.SaturationRuleFullRange:
		return saturation + ": no reliable saturation point found, the full range"
	default:
		return fmt.Sprintf("%s: unknown saved saturation rule %q, the full range", saturation, savedRule)
	}
}

// measuredPwmBoundaries returns the start PWM and the saturation point derived from the given curve data of the fan
// with the given saturation rule saved by its analysis, without config overrides ("-" if there is no data). An
// unverified saturation point is marked "(unverified)" (see fans.UnverifiedSaturationPoint). The max PWM of a flat
// curve is the full range (see fans.ComputeFanPwmBoundariesFromCurveData and fans.DeriveMaxPwm).
func measuredPwmBoundaries(fan fans.Fan, pwmData map[int]float64, rule fans.SaturationRule) (startPwm string, maxPwm string) {
	if len(pwmData) == 0 {
		return "-", "-"
	}
	start, _ := fans.ComputeFanPwmBoundariesFromCurveData(fan, pwmData, fans.MaxPwmValue)
	saturationPoint, unverified := fans.UnverifiedSaturationPoint(fan, pwmData, rule)
	maxPwm = strconv.Itoa(saturationPoint)
	if unverified {
		maxPwm += " (unverified)"
	}
	return strconv.Itoa(start), maxPwm
}

func init() {
	Command.AddCommand(curveCmd)
}
