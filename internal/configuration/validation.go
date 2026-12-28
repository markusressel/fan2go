package configuration

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"slices"

	"github.com/looplab/tarjan"
	"github.com/markusressel/fan2go/internal/control_loop"
	"github.com/markusressel/fan2go/internal/nvidia_base"
	"github.com/markusressel/fan2go/internal/ui"
	"github.com/markusressel/fan2go/internal/util"
)

// ValidateConfig checks the given config, read from the file at path. The returned error is a ConfigError.
func ValidateConfig(config *Configuration, path string) error {
	return NewConfigError(validateConfig(config, path))
}

func validateConfig(config *Configuration, path string) error {
	// first, so that the other checks don't report a consequence of a removed key
	err := validateRemovedGlobalKeys(config)
	if err != nil {
		return err
	}
	err = validateSensors(config)
	if err != nil {
		return err
	}
	err = validateCurves(config)
	if err != nil {
		return err
	}
	err = validateFans(config)
	if err != nil {
		return err
	}
	err = validateGlobals(config)
	if err != nil {
		return err
	}
	// needs a valid adjustmentTickRate
	err = validatePidControlAlgorithms(config)
	if err != nil {
		return err
	}
	// needs a valid sensorStaleTimeout
	warnAboutCmdSensorTimeouts(config)

	if containsCmdSensors(config) || containsCmdFan(config) {
		if _, err := util.CheckFilePermissionsForExecution(path); err != nil {
			return fmt.Errorf("config file '%s' has invalid permissions: %s", path, err)
		}
	}
	err = validateCmdUser(config)
	if err != nil {
		return err
	}

	return nil
}

// validateRemovedGlobalKeys returns an error for a top-level key that was removed, with its replacement.
func validateRemovedGlobalKeys(config *Configuration) error {
	if config.RemovedControllerAdjustmentTickRate != 0 {
		return fmt.Errorf("controllerAdjustmentTickRate was removed in 1.0.0, replace it with:\n"+
			"    fanController:\n"+
			"      adjustmentTickRate: %s\n"+
			"(it took precedence over fanController.adjustmentTickRate, so remove an existing adjustmentTickRate)",
			config.RemovedControllerAdjustmentTickRate)
	}
	return nil
}

// validateGlobals checks top-level timing and sampling settings. Zero or negative
// rates make time.NewTicker panic, a window size of 0 turns the moving averages into NaN/Inf.
func validateGlobals(config *Configuration) error {
	positiveDurations := []struct {
		key   string
		value time.Duration
	}{
		{"tempSensorPollingRate", config.TempSensorPollingRate},
		{"rpmPollingRate", config.RpmPollingRate},
		{"fanController.adjustmentTickRate", config.FanController.AdjustmentTickRate},
	}
	for _, d := range positiveDurations {
		if d.value <= 0 {
			return fmt.Errorf("%s must be > 0, got %s", d.key, d.value)
		}
	}

	nonNegativeDurations := []struct {
		key   string
		value time.Duration
	}{
		{"fanController.pwmSetDelay", config.FanController.PwmSetDelay},
		{"fanController.sensorWaitTimeout", config.FanController.SensorWaitTimeout.Duration()},
		{"analysis.sampleDelay", config.Analysis.SampleDelay},
		{"analysis.settleTimeout", config.Analysis.SettleTimeout},
	}
	for _, d := range nonNegativeDurations {
		if d.value < 0 {
			return fmt.Errorf("%s must be >= 0, got %s", d.key, d.value)
		}
	}

	if err := validateSensorStaleTimeout(config); err != nil {
		return err
	}

	if config.FanResponseDelay < 0 {
		return fmt.Errorf("fanResponseDelay must be >= 0, got %v", config.FanResponseDelay)
	}

	minOne := []struct {
		key   string
		value int
	}{
		{"tempRollingWindowSize", config.TempRollingWindowSize},
		{"rpmRollingWindowSize", config.RpmRollingWindowSize},
		{"analysis.sampleCount", config.Analysis.SampleCount},
		{"api.maxStreamClients", config.Api.MaxStreamClients},
	}
	for _, v := range minOne {
		if v.value < 1 {
			return fmt.Errorf("%s must be >= 1, got %d", v.key, v.value)
		}
	}

	// written as !(x >= 0) so NaN is rejected too
	if !(config.MaxRpmDiffForSettledFan >= 0) {
		return fmt.Errorf("maxRpmDiffForSettledFan must be >= 0, got %v", config.MaxRpmDiffForSettledFan)
	}

	return nil
}

// validateSensorStaleTimeout checks a configured sensorStaleTimeout against tempSensorPollingRate. The sensor
// monitors read every tempSensorPollingRate, so a value that is not longer than that makes every sensor stale
// between two readings, and the fans would run at their onSensorFailure setting most of the time.
// Must run after tempSensorPollingRate has been checked to be > 0.
func validateSensorStaleTimeout(config *Configuration) error {
	if config.SensorStaleTimeout == nil {
		return nil
	}
	staleTimeout := config.SensorStaleTimeout.Duration()
	if staleTimeout <= 0 {
		return fmt.Errorf("sensorStaleTimeout must be > 0, got %s", staleTimeout)
	}
	pollingRate := config.TempSensorPollingRate
	if staleTimeout <= pollingRate {
		return fmt.Errorf("sensorStaleTimeout (%s) must be longer than tempSensorPollingRate (%s), "+
			"otherwise sensor values are stale between two readings", staleTimeout, pollingRate)
	}
	if staleTimeout < minSensorStaleTimeoutPollingPeriods*pollingRate {
		ui.Warning("sensorStaleTimeout (%s) is shorter than %d x tempSensorPollingRate (%s): a single late or "+
			"failed reading makes the sensor values stale", staleTimeout, minSensorStaleTimeoutPollingPeriods, pollingRate)
	}
	return nil
}

// minSensorStaleTimeoutPollingPeriods is the number of tempSensorPollingRate periods below which a configured
// sensorStaleTimeout is warned about
const minSensorStaleTimeoutPollingPeriods = 2

// validateLinearCurveRange checks how a linear curve is defined: by steps, or by a min/max temperature.
func validateLinearCurveRange(curveID string, linear *LinearCurveConfig) error {
	if len(linear.Steps) > 0 {
		if linear.Min != 0 || linear.Max != 0 {
			ui.Warning("curve %s: both steps and min/max are set, min/max are ignored", curveID)
		}
		return nil
	}
	if linear.Min == 0 && linear.Max == 0 {
		return fmt.Errorf("curve %s: linear curve needs either steps or min and max", curveID)
	}
	if linear.Min >= linear.Max {
		return fmt.Errorf("curve %s: min (%d) must be < max (%d)", curveID, linear.Min, linear.Max)
	}
	return nil
}

// validatePidControlAlgorithmGains checks the gains of the pid control algorithm. The loop uses its own
// previous output as the measured value, so without an I term its output collapses to p/(1+p) of the
// curve value (e.g. about 5 % with p: 0.05).
func validatePidControlAlgorithmGains(fanID, key string, p, i, d float64) error {
	for _, gain := range []struct {
		name  string
		value float64
	}{{"p", p}, {"i", i}, {"d", d}} {
		if math.IsNaN(gain.value) || math.IsInf(gain.value, 0) {
			return fmt.Errorf("fan %s: %s.%s must be a finite number, got %v", fanID, key, gain.name, gain.value)
		}
	}
	if i <= 0 {
		return fmt.Errorf("fan %s: %s.i must be > 0, got %v (the defaults are p: %v, i: %v, d: %v)",
			fanID, key, i, control_loop.DefaultPidConfig.P, control_loop.DefaultPidConfig.I, control_loop.DefaultPidConfig.D)
	}
	return nil
}

// removedControlLoopError returns the error for a fan that still uses the controlLoop key, which was removed in
// 1.0.0. It shows the controlAlgorithm that replaces it:
//   - for the object form, a controlAlgorithm.pid block with all three gains, 0 for omitted ones: an omitted
//     controlLoop gain was 0, while an omitted controlAlgorithm.pid gain takes its default. If i is not > 0 (a P or
//     PD only loop, which controlAlgorithm.pid rejects), the block uses the default i instead, so it validates.
//   - for a string (e.g. "pid"), controlAlgorithm with that string.
//
// If the fan also has a controlAlgorithm, controlLoop took precedence before 1.0.0, so the hint says to replace it.
func removedControlLoopError(fanConfig FanConfig) error {
	action := "replace it with"
	if fanConfig.ControlAlgorithm != nil {
		action = "remove it and replace your controlAlgorithm with"
	}
	if name, ok := fanConfig.RemovedControlLoop.(string); ok {
		replacement := "controlAlgorithm: pid"
		switch strings.ToLower(strings.TrimSpace(name)) {
		case string(Direct):
			replacement = "controlAlgorithm: direct"
		}
		return fmt.Errorf("fan %s: controlLoop was removed in 1.0.0, %s:\n    %s\n"+
			"or remove it to use the default control algorithm (direct with timeConstant: 2s and deadband: 1%%)",
			fanConfig.ID, action, replacement)
	}

	gains := map[string]interface{}{"p": 0, "i": 0, "d": 0}
	if values, ok := fanConfig.RemovedControlLoop.(map[string]interface{}); ok {
		for key, value := range values {
			if _, isGain := gains[strings.ToLower(key)]; isGain {
				gains[strings.ToLower(key)] = value
			}
		}
	}
	note := ""
	if i, ok := toFloat(gains["i"]); ok && i <= 0 {
		note = fmt.Sprintf("controlAlgorithm.pid needs i > 0 (a loop with only P or PD is no longer supported: its output "+
			"settled at a fraction of the curve value), so the example uses the default i: %v. ", control_loop.DefaultPidConfig.I)
		gains["i"] = control_loop.DefaultPidConfig.I
	}
	return fmt.Errorf("fan %s: controlLoop was removed in 1.0.0, %s controlAlgorithm.pid. %se.g.:\n"+
		"    controlAlgorithm:\n"+
		"      pid:\n"+
		"        p: %v\n"+
		"        i: %v\n"+
		"        d: %v\n"+
		"or remove it to use the default control algorithm (direct with timeConstant: 2s and deadband: 1%%)",
		fanConfig.ID, action, note, gains["p"], gains["i"], gains["d"])
}

// toFloat converts a number decoded from the config (or a string containing one) to a float64.
func toFloat(value interface{}) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

// pidControlAlgorithmGains returns the gains of the pid control algorithm the fan uses, and the config key
// they come from. ok is false if the fan uses another control algorithm. Mirrors the selection in
// createControlLoop (internal/factory.go).
func pidControlAlgorithmGains(fanConfig FanConfig) (p, i, d float64, key string, ok bool) {
	// without controlAlgorithm, the fan uses the default (direct), see GetControlAlgorithm
	if algorithm := fanConfig.GetControlAlgorithm(); algorithm.Pid != nil {
		return algorithm.Pid.P, algorithm.Pid.I, algorithm.Pid.D, "controlAlgorithm.pid", true
	}
	return 0, 0, 0, "", false
}

// defaultedGainsHint returns a hint for the stability messages of a pid control algorithm whose omitted gains
// were filled with their defaults (empty if none was), e.g.
// " (d was omitted and defaults to 0.01, before 1.0.0 an omitted gain was 0; set d: 0 to keep the old behaviour)".
func defaultedGainsHint(fanConfig FanConfig) string {
	algorithm := fanConfig.GetControlAlgorithm()
	if algorithm.Pid == nil || len(algorithm.Pid.DefaultedGains) == 0 {
		return ""
	}
	defaults := DefaultPidControlAlgorithmConfig()
	values := map[string]float64{"p": defaults.P, "i": defaults.I, "d": defaults.D}
	var omitted, filled, zeros []string
	for _, gain := range algorithm.Pid.DefaultedGains {
		omitted = append(omitted, gain)
		filled = append(filled, fmt.Sprintf("%v", values[gain]))
		if gain != "i" { // i: 0 is rejected
			zeros = append(zeros, gain+": 0")
		}
	}
	keepOld := ""
	if len(zeros) > 0 {
		keepOld = fmt.Sprintf("; set %s to keep the old behaviour", strings.Join(zeros, " and "))
	}
	verb, defaultsTo := "was", "defaults to"
	if len(omitted) > 1 {
		verb, defaultsTo = "were", "default to"
	}
	return fmt.Sprintf(" (%s %s omitted and %s %s, before 1.0.0 an omitted gain was 0%s)",
		strings.Join(omitted, " and "), verb, defaultsTo, strings.Join(filled, " and "), keepOld)
}

// validatePidControlAlgorithms checks that the pid control algorithm of each fan is stable with the
// configured fanController.adjustmentTickRate (error), and warns if it overshoots. It also warns if the
// algorithm is unstable at the time step a gap between two cycles counts as (control_loop.GapDt): a fan whose
// every update takes longer than the gap threshold (e.g. a slow cmd fan) runs the loop at that step.
// Each warning is logged once per distinct algorithm (e.g. once for all fans with the same gains), with the
// ids of its fans.
func validatePidControlAlgorithms(config *Configuration) error {
	type algorithm struct {
		key     string
		p, i, d float64
		// hint explains gains that were filled with their defaults, see defaultedGainsHint
		hint string
	}
	tickRate := config.FanController.AdjustmentTickRate
	gapDt := control_loop.GapDt(tickRate)
	// the algorithms in the order of their first fan, and the ids of their fans
	var algorithms []algorithm
	fanIds := map[algorithm][]string{}
	for _, fanConfig := range config.Fans {
		p, i, d, key, ok := pidControlAlgorithmGains(fanConfig)
		if !ok {
			continue
		}
		a := algorithm{key: key, p: p, i: i, d: d, hint: defaultedGainsHint(fanConfig)}
		if _, seen := fanIds[a]; !seen {
			if !control_loop.AnalyzePidStability(p, i, d, tickRate).Stable {
				return fmt.Errorf("fan %s: %s (p: %v, i: %v, d: %v) is unstable with fanController.adjustmentTickRate %s, "+
					"its output would oscillate between 0 and 255. Lower i (for a slow adjustmentTickRate) or d (for a fast one), "+
					"change the adjustmentTickRate, or use controlAlgorithm: direct%s",
					fanConfig.ID, key, p, i, d, tickRate, a.hint)
			}
			algorithms = append(algorithms, a)
		}
		fanIds[a] = append(fanIds[a], fanConfig.ID)
	}

	for _, a := range algorithms {
		label := "fan"
		if len(fanIds[a]) > 1 {
			label = "fans"
		}
		fans := strings.Join(fanIds[a], ", ")
		if result := control_loop.AnalyzePidStability(a.p, a.i, a.d, tickRate); result.Overshoots() {
			ui.Warning("%s %s: %s (p: %v, i: %v, d: %v) overshoots a change of the curve value by about %.0f%% with fanController.adjustmentTickRate %s. "+
				"Lower i or d, or the adjustmentTickRate, to avoid this%s",
				label, fans, a.key, a.p, a.i, a.d, result.Overshoot*100, tickRate, a.hint)
		}
		if gapDt != tickRate && !control_loop.AnalyzePidStability(a.p, a.i, a.d, gapDt).Stable {
			ui.Warning("%s %s: %s (p: %v, i: %v, d: %v) is unstable at a time step of %s. A fan whose updates take longer than "+
				"the gap threshold (e.g. a slow cmd fan) runs the loop at this step, so its output would oscillate between 0 and 255. "+
				"Lower i if this applies to your fan%s",
				label, fans, a.key, a.p, a.i, a.d, gapDt, a.hint)
		}
	}
	return nil
}

// warnAboutCmdSensorTimeouts warns about cmd sensors whose command may run longer than the sensorStaleTimeout:
// their value would become stale while the command is still running, so the fans using it would toggle
// between their onSensorFailure action and the curve.
func warnAboutCmdSensorTimeouts(config *Configuration) {
	staleTimeout := config.GetSensorStaleTimeout()
	for _, sensorConfig := range config.Sensors {
		if sensorConfig.Cmd == nil {
			continue
		}
		timeout := sensorConfig.Cmd.GetTimeout()
		if timeout >= staleTimeout {
			ui.Warning("sensor %s: cmd.timeout (%s) is not shorter than sensorStaleTimeout (%s), "+
				"the sensor value may become stale before the command times out", sensorConfig.ID, timeout, staleTimeout)
		}
	}
}

// geteuid is os.Geteuid, replaced in tests.
var geteuid = os.Geteuid

// lookupCmdUser is util.LookupCmdUser, replaced in tests.
var lookupCmdUser = util.LookupCmdUser

// validateCmdUser checks that the cmdUser (empty means DefaultCmdUser) exists and isn't root, if a command runs as it:
// only if fan2go runs as root, otherwise commands run as the user fan2go runs as.
func validateCmdUser(config *Configuration) error {
	cmdUser := config.CmdUser
	if cmdUser == "" {
		// like CmdRunAs
		cmdUser = DefaultCmdUser
	}
	if !containsCmdRunningAsCmdUser(config) || geteuid() != 0 {
		return nil
	}
	if _, err := lookupCmdUser(cmdUser); err != nil {
		return fmt.Errorf("cmdUser: %w. The commands of cmd fans and sensors run as this user, unless they set "+
			"runAsRoot: true. Create the user (the fan2go packages do, for other installs: "+
			"'sudo useradd --system --no-create-home --shell /usr/sbin/nologin %s'), set cmdUser to another user "+
			"without root rights, or set runAsRoot: true on the commands that need root", err, DefaultCmdUser)
	}
	return nil
}

// containsCmdRunningAsCmdUser returns true if a command of a cmd fan or sensor doesn't set runAsRoot.
func containsCmdRunningAsCmdUser(config *Configuration) bool {
	for _, fanConfig := range config.Fans {
		if fanConfig.Cmd == nil {
			continue
		}
		for _, command := range fanConfig.Cmd.Commands() {
			if !command.Exec.RunAsRoot {
				return true
			}
		}
	}
	for _, sensorConfig := range config.Sensors {
		if sensorConfig.Cmd != nil && !sensorConfig.Cmd.RunAsRoot {
			return true
		}
	}
	return false
}

func containsCmdFan(config *Configuration) bool {
	for _, fanConfig := range config.Fans {
		if fanConfig.Cmd != nil {
			return true
		}
	}

	return false
}

func containsCmdSensors(config *Configuration) bool {
	for _, sensorConfig := range config.Sensors {
		if sensorConfig.Cmd != nil {
			return true
		}
	}

	return false
}

// validateNvidiaDevice checks the nvidia.device of a fan or sensor config. It is a (case-insensitive) regex
// that is matched against the device identifiers shown by `fan2go detect`, so an empty value would match
// the first GPU.
func validateNvidiaDevice(device string) error {
	if len(strings.TrimSpace(device)) <= 0 {
		return fmt.Errorf("nvidia.device must not be empty, use the identifier shown by 'fan2go detect', e.g. nvidia-10DE2489-0800")
	}
	if _, err := regexp.Compile("(?i)" + device); err != nil {
		return fmt.Errorf("nvidia.device is not a valid regex: %v", err)
	}
	return nil
}

func validateSensors(config *Configuration) error {
	graph := make(map[interface{}][]interface{})
	sensorIds := []string{}

	for i, sensorConfig := range config.Sensors {
		if sensorConfig.ID == "" {
			return fmt.Errorf("sensor number %d in the list has no id", i+1)
		}
		if slices.Contains(sensorIds, sensorConfig.ID) {
			return fmt.Errorf("duplicate sensor id detected: %s", sensorConfig.ID)
		}
		sensorIds = append(sensorIds, sensorConfig.ID)

		if err := runtimeOnlyKeysError("sensor", sensorConfig.ID, runtimeOnlySensorKeys(sensorConfig.HwMon)); err != nil {
			return err
		}

		subConfigs := 0
		if sensorConfig.HwMon != nil {
			subConfigs++
		}
		if sensorConfig.File != nil {
			subConfigs++
		}
		if sensorConfig.Cmd != nil {
			subConfigs++
		}
		if sensorConfig.Nvidia != nil {
			if nvidia_base.IsNvmlSupported {
				subConfigs++
				if err := validateNvidiaDevice(sensorConfig.Nvidia.Device); err != nil {
					return fmt.Errorf("sensor %s: %v", sensorConfig.ID, err)
				}
			} else {
				return fmt.Errorf("sensor %s: This version of fan2go was built without NVIDIA (nvml) support", sensorConfig.ID)
			}
		}
		if sensorConfig.Disk != nil {
			subConfigs++
		}
		if sensorConfig.Function != nil {
			subConfigs++
		}
		if subConfigs > 1 {
			return fmt.Errorf("sensor %s: only one sensor type can be used per sensor definition block", sensorConfig.ID)
		}
		if subConfigs <= 0 {
			return fmt.Errorf("sensor %s: sub-configuration for sensor is missing, use one of: hwmon | nvidia | file | cmd | disk | function", sensorConfig.ID)
		}
		if sensorConfig.Cmd != nil && sensorConfig.Cmd.Timeout < 0 {
			return fmt.Errorf("sensor %s: cmd.timeout must be >= 0, got %s", sensorConfig.ID, sensorConfig.Cmd.Timeout)
		}

		if !isSensorConfigInUse(sensorConfig, config.Sensors, config.Curves) {
			ui.Warning("Unused sensor configuration: %s", sensorConfig.ID)
		}

		if sensorConfig.HwMon != nil {
			if sensorConfig.HwMon.Index != 0 {
				return removedHwmonSensorIndexError(sensorConfig)
			}
			if sensorConfig.HwMon.Channel <= 0 {
				return fmt.Errorf("sensor %s: hwMon.channel must be >= 1, got %d (the N of tempN_input, shown by "+
					"`fan2go detect`)", sensorConfig.ID, sensorConfig.HwMon.Channel)
			}
		}

		if sensorConfig.Disk != nil {
			if len(sensorConfig.Disk.Device) == 0 {
				return fmt.Errorf("sensor %s: disk sensor requires a device path", sensorConfig.ID)
			}
		}

		if sensorConfig.Function != nil {
			if !slices.Contains(supportedFunctionTypes, sensorConfig.Function.Type) {
				return fmt.Errorf("sensor %s: unsupported function type '%s', use one of: %s", sensorConfig.ID, sensorConfig.Function.Type, strings.Join(supportedFunctionTypes, " | "))
			}

			if len(sensorConfig.Function.Sensors) < 2 {
				return fmt.Errorf("sensor %s: function sensors must reference at least 2 other sensors", sensorConfig.ID)
			}

			var connections []interface{}
			for _, sensor := range sensorConfig.Function.Sensors {
				if sensor == sensorConfig.ID {
					return fmt.Errorf("sensor %s: a sensor cannot reference itself", sensorConfig.ID)
				}
				if !sensorIdExists(sensor, config) {
					return fmt.Errorf("sensor %s: no sensor definition with id '%s' found", sensorConfig.ID, sensor)
				}
				connections = append(connections, sensor)
			}
			graph[sensorConfig.ID] = connections
		}
	}

	return validateNoLoops("sensor", graph)
}

// removedHwmonSensorIndexError returns the error for an hwmon sensor that still uses index, which was removed in
// 1.0.0. The index counted the temperature inputs of the chip (in libsensors order, without the ignored ones), so the
// channel it resolves to depends on the hardware and /etc/sensors3.conf, which the validation doesn't read: the error
// points to fan2go detect instead.
func removedHwmonSensorIndexError(sensorConfig SensorConfig) error {
	action := "replace it with hwMon.channel"
	if sensorConfig.HwMon.Channel > 0 {
		action = "remove it (hwMon.channel replaces it)"
	}
	return fmt.Errorf("sensor %s: hwMon.index was removed in 1.0.0, %s. The channel is the N of tempN_input "+
		"and can differ from the index: run `fan2go detect` and use the number in the Channel column of the sensor "+
		"in the table of platform %s (the index counted the rows of that table, from 1)",
		sensorConfig.ID, action, sensorConfig.HwMon.Platform)
}

// removedHwmonFanIndexError returns the error for an hwmon fan that still uses index, which was removed in 1.0.0. The
// index counted the fans of the chip, so like for sensors (see removedHwmonSensorIndexError), only fan2go detect can
// tell the channel.
func removedHwmonFanIndexError(fanConfig FanConfig) error {
	if fanConfig.HwMon.RpmChannel > 0 {
		return fmt.Errorf("fan %s: hwMon.index was removed in 1.0.0, remove it (hwMon.rpmChannel replaces it)", fanConfig.ID)
	}
	withoutRpmSensor := "set only hwMon.pwmChannel, from the PWM Channel column"
	if fanConfig.HwMon.PwmChannel > 0 {
		withoutRpmSensor = "remove hwMon.index and keep hwMon.pwmChannel"
	}
	return fmt.Errorf("fan %s: hwMon.index was removed in 1.0.0, replace it with hwMon.rpmChannel. The channel can "+
		"differ from the index: run `fan2go detect` and use the number in the RPM Channel column of the fan in the table "+
		"of platform %s (the index counted the rows of that table, from 1). If it is N/A, use the row with the same PWM "+
		"Channel that has an RPM Channel. Without such a row, the fan has no RPM sensor: %s",
		fanConfig.ID, fanConfig.HwMon.Platform, withoutRpmSensor)
}

func isSensorConfigInUse(config SensorConfig, sensors []SensorConfig, curves []CurveConfig) bool {
	for _, sensorConfig := range sensors {
		if sensorConfig.Function != nil && slices.Contains(sensorConfig.Function.Sensors, config.ID) {
			return true
		}
	}
	for _, curveConfig := range curves {
		if curveConfig.Function != nil {
			// function curves cannot reference sensors
			continue
		}
		if curveConfig.Linear != nil && curveConfig.Linear.Sensor == config.ID {
			return true
		}
		if curveConfig.Staircase != nil && curveConfig.Staircase.Sensor == config.ID {
			return true
		}
		if curveConfig.PID != nil && curveConfig.PID.Sensor == config.ID {
			return true
		}
	}

	return false
}

func validateCurves(config *Configuration) error {
	graph := make(map[interface{}][]interface{})
	curveIds := []string{}

	for i, curveConfig := range config.Curves {
		if curveConfig.ID == "" {
			return fmt.Errorf("curve number %d in the list has no id", i+1)
		}
		if slices.Contains(curveIds, curveConfig.ID) {
			return fmt.Errorf("duplicate curve id detected: %s", curveConfig.ID)
		}
		curveIds = append(curveIds, curveConfig.ID)

		subConfigs := 0
		if curveConfig.Linear != nil {
			subConfigs++
		}
		if curveConfig.Staircase != nil {
			subConfigs++
		}
		if curveConfig.PID != nil {
			subConfigs++
		}
		if curveConfig.Function != nil {
			subConfigs++
		}
		if subConfigs > 1 {
			return fmt.Errorf("curve %s: only one curve type can be used per curve definition block", curveConfig.ID)
		}
		if subConfigs <= 0 {
			return fmt.Errorf("curve %s: sub-configuration for curve is missing, use one of: linear | staircase | pid | function", curveConfig.ID)
		}

		if !isCurveConfigInUse(curveConfig, config.Curves, config.Fans) {
			ui.Warning("Unused curve configuration: %s", curveConfig.ID)
		}

		if curveConfig.Function != nil {
			if !slices.Contains(supportedFunctionTypes, curveConfig.Function.Type) {
				return fmt.Errorf("curve %s: unsupported function type '%s', use one of: %s", curveConfig.ID, curveConfig.Function.Type, strings.Join(supportedFunctionTypes, " | "))
			}

			if len(curveConfig.Function.Curves) < 2 {
				return fmt.Errorf("curve %s: function curves must reference at least 2 other curves", curveConfig.ID)
			}

			var connections []interface{}
			for _, curve := range curveConfig.Function.Curves {
				if curve == curveConfig.ID {
					return fmt.Errorf("curve %s: a curve cannot reference itself", curveConfig.ID)
				}
				if !curveIdExists(curve, config) {
					return fmt.Errorf("curve %s: no curve definition with id '%s' found", curveConfig.ID, curve)
				}
				connections = append(connections, curve)
			}
			graph[curveConfig.ID] = connections
		}

		if curveConfig.Linear != nil {
			if len(curveConfig.Linear.Sensor) <= 0 {
				return fmt.Errorf("curve %s: missing sensorId", curveConfig.ID)
			}

			if !sensorIdExists(curveConfig.Linear.Sensor, config) {
				return fmt.Errorf("curve %s: no sensor definition with id '%s' found", curveConfig.ID, curveConfig.Linear.Sensor)
			}

			if err := validateLinearCurveRange(curveConfig.ID, curveConfig.Linear); err != nil {
				return err
			}
			if down := curveConfig.Linear.GetHysteresisDown(); math.IsNaN(down) || math.IsInf(down, 0) || down < 0 {
				return fmt.Errorf("curve %s: hysteresis.down must be a finite number >= 0, got %v", curveConfig.ID, down)
			}
		}

		if curveConfig.Staircase != nil {
			if len(curveConfig.Staircase.Sensor) <= 0 {
				return fmt.Errorf("curve %s: missing sensorId", curveConfig.ID)
			}

			if !sensorIdExists(curveConfig.Staircase.Sensor, config) {
				return fmt.Errorf("curve %s: no sensor definition with id '%s' found", curveConfig.ID, curveConfig.Staircase.Sensor)
			}

			if len(curveConfig.Staircase.InSteps) <= 0 {
				return fmt.Errorf("curve %s: missing steps", curveConfig.ID)
			}
			if down := curveConfig.Staircase.Hysteresis.Down; math.IsNaN(down) || math.IsInf(down, 0) || down < 0 {
				return fmt.Errorf("curve %s: hysteresis.down must be a finite number >= 0, got %v", curveConfig.ID, down)
			}
		}

		if curveConfig.PID != nil {
			if len(curveConfig.PID.Sensor) <= 0 {
				return fmt.Errorf("curve %s: missing sensorId", curveConfig.ID)
			}

			if !sensorIdExists(curveConfig.PID.Sensor, config) {
				return fmt.Errorf("curve %s: no sensor definition with id '%s' found", curveConfig.ID, curveConfig.PID.Sensor)
			}

			pidConfig := curveConfig.PID
			if math.IsNaN(pidConfig.SetPoint) || math.IsInf(pidConfig.SetPoint, 0) {
				return fmt.Errorf("curve %s: setPoint must be a finite number, got %v", curveConfig.ID, pidConfig.SetPoint)
			}
			for _, gain := range []struct {
				name  string
				value float64
			}{{"p", pidConfig.P}, {"i", pidConfig.I}, {"d", pidConfig.D}} {
				if math.IsNaN(gain.value) || math.IsInf(gain.value, 0) {
					return fmt.Errorf("curve %s: pid.%s must be a finite number, got %v", curveConfig.ID, gain.name, gain.value)
				}
			}
			if pidConfig.P == 0 && pidConfig.I == 0 && pidConfig.D == 0 {
				return fmt.Errorf("curve %s: all PID constants are zero", curveConfig.ID)
			}
			// error = setPoint - temperature, so a curve that cools needs negative gains
			if pidConfig.P >= 0 && pidConfig.I >= 0 && pidConfig.D >= 0 {
				ui.Warning("curve %s: all PID constants are positive, so the curve value decreases when the temperature rises above the setPoint. "+
					"Use negative values to cool (e.g. p: -0.05, i: -0.005, d: -0.005)", curveConfig.ID)
			}
		}

	}

	return validateNoLoops("curve", graph)
}

func sensorIdExists(sensorId string, config *Configuration) bool {
	for _, sensor := range config.Sensors {
		if sensor.ID == sensorId {
			return true
		}
	}

	return false
}

func validateNoLoops(kind string, graph map[interface{}][]interface{}) error {
	output := tarjan.Connections(graph)
	for _, items := range output {
		if len(items) > 1 {
			return fmt.Errorf("you have created a %s dependency cycle: %v", kind, items)
		}
	}
	return nil
}

func isCurveConfigInUse(config CurveConfig, curves []CurveConfig, fans []FanConfig) bool {
	for _, curveConfig := range curves {
		if curveConfig.Function != nil {
			if util.ContainsString(curveConfig.Function.Curves, config.ID) {
				return true
			}
		}
	}

	for _, fanConfig := range fans {
		if fanConfig.Curve == config.ID {
			return true
		}
	}

	return false
}

// runtimeOnlyFanKeys returns the keys of the given hwmon fan config that fan2go sets when it resolves the fan
// (see hwmon.UpdateFanConfigFromHwMonControllers) and that are set. A loaded config has them only if the config file
// sets them.
func runtimeOnlyFanKeys(c *HwMonFanConfig) []string {
	if c == nil {
		return nil
	}
	var keys []string
	for _, field := range []struct{ key, value string }{
		{"sysfsPath", c.SysfsPath},
		{"rpmInputPath", c.RpmInputPath},
		{"pwmPath", c.PwmPath},
		{"pwmEnablePath", c.PwmEnablePath},
		{"hwmonName", c.HwmonName},
		{"modalias", c.Modalias},
	} {
		if field.value != "" {
			keys = append(keys, "hwMon."+field.key)
		}
	}
	return keys
}

// runtimeOnlySensorKeys is runtimeOnlyFanKeys for hwmon sensors (see hwmon.UpdateSensorConfigFromHwMonControllers).
func runtimeOnlySensorKeys(c *HwMonSensorConfig) []string {
	if c == nil || c.TempInput == "" {
		return nil
	}
	return []string{"hwMon.tempInput"}
}

// runtimeOnlyKeysError returns an error if keys (of the fan or sensor with the given id) is not empty. These keys
// are part of the config structs because fan2go fills them in at runtime (the REST API shows them), but they can't be
// configured: fan2go overwrote them, so a value in the config file had no effect.
func runtimeOnlyKeysError(kind, id string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return fmt.Errorf("%s %s: %s %s set by fan2go and can't be configured, remove %s from the config file",
		kind, id, strings.Join(keys, ", "), pluralize(len(keys), "is", "are"), pluralize(len(keys), "it", "them"))
}

// pluralize returns singular if n is 1, else plural.
func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func validateFans(config *Configuration) error {
	fanIds := []string{}

	for i, fanConfig := range config.Fans {
		if fanConfig.ID == "" {
			return fmt.Errorf("fan number %d in the list has no id", i+1)
		}
		if slices.Contains(fanIds, fanConfig.ID) {
			return fmt.Errorf("duplicate fan id detected: %s", fanConfig.ID)
		}
		fanIds = append(fanIds, fanConfig.ID)

		if err := runtimeOnlyKeysError("fan", fanConfig.ID, runtimeOnlyFanKeys(fanConfig.HwMon)); err != nil {
			return err
		}

		subConfigs := 0
		if fanConfig.HwMon != nil {
			subConfigs++
		}
		if fanConfig.File != nil {
			subConfigs++
		}
		if fanConfig.Cmd != nil {
			subConfigs++
		}
		if fanConfig.Nvidia != nil {
			if nvidia_base.IsNvmlSupported {
				subConfigs++
				if err := validateNvidiaDevice(fanConfig.Nvidia.Device); err != nil {
					return fmt.Errorf("fan %s: %v", fanConfig.ID, err)
				}
				if fanConfig.Nvidia.Index < 1 {
					return fmt.Errorf("fan %s: nvidia.index must be >= 1, got %d (`fan2go detect` shows it)", fanConfig.ID, fanConfig.Nvidia.Index)
				}
				warnAboutNvidiaPercentMaxPwm(fanConfig)
				warnAboutNvidiaUnscaledCurveValues(fanConfig)
				warnAboutNvidiaPercentPwmMap(fanConfig)
			} else {
				return fmt.Errorf("fan %s: This version of fan2go was built without NVIDIA (nvml) support", fanConfig.ID)
			}
		}

		if subConfigs > 1 {
			return fmt.Errorf("fan %s: only one fan type can be used per fan definition block", fanConfig.ID)
		}
		if subConfigs <= 0 {
			return fmt.Errorf("fan %s: sub-configuration for fan is missing, use one of: hwmon | nvidia | file | cmd", fanConfig.ID)
		}

		if len(fanConfig.Curve) <= 0 {
			return fmt.Errorf("fan %s: missing curve definition in configuration entry", fanConfig.ID)
		}

		if !curveIdExists(fanConfig.Curve, config) {
			return fmt.Errorf("fan %s: no curve definition with id '%s' found", fanConfig.ID, fanConfig.Curve)
		}

		if err := validateFanPwmLimits(fanConfig); err != nil {
			return err
		}

		if fanConfig.Quirks != nil && fanConfig.HwMon == nil {
			return fmt.Errorf("fan %s: quirks can only be configured for hwmon fans", fanConfig.ID)
		}

		if fanConfig.PwmSetDelay != nil && *fanConfig.PwmSetDelay < 0 {
			return fmt.Errorf("fan %s: pwmSetDelay must be >= 0, got %s", fanConfig.ID, *fanConfig.PwmSetDelay)
		}

		switch fanConfig.OnSensorFailure {
		case "", OnSensorFailureMax, OnSensorFailureRestore:
		default:
			return fmt.Errorf("fan %s: invalid onSensorFailure %q, must be one of: %s | %s",
				fanConfig.ID, fanConfig.OnSensorFailure, OnSensorFailureMax, OnSensorFailureRestore)
		}

		if err := validateKickStart(fanConfig); err != nil {
			return err
		}

		if fanConfig.RemovedControlLoop != nil {
			return removedControlLoopError(fanConfig)
		}

		if fanConfig.ControlAlgorithm != nil {
			if fanConfig.ControlAlgorithm.Direct == nil && fanConfig.ControlAlgorithm.Pid == nil {
				// e.g. "direct:" without a value: it would silently get the default (smoothing), not the pass-through
				return fmt.Errorf("fan %s: controlAlgorithm is empty, use one of: direct | pid "+
					"(controlAlgorithm: direct applies the curve value without smoothing; omit controlAlgorithm for the default)", fanConfig.ID)
			}
			if fanConfig.ControlAlgorithm.Direct != nil && fanConfig.ControlAlgorithm.Pid != nil {
				return fmt.Errorf("fan %s: controlAlgorithm can only be one of: direct | pid", fanConfig.ID)
			}

			if fanConfig.ControlAlgorithm.Direct != nil {
				err := validateDirectControlAlgorithm(fanConfig.ID, *fanConfig.ControlAlgorithm.Direct, config.FanController.AdjustmentTickRate)
				if err != nil {
					return err
				}
			}

			if fanConfig.ControlAlgorithm.Pid != nil {
				pidConfig := fanConfig.ControlAlgorithm.Pid
				if pidConfig.P == 0 && pidConfig.I == 0 && pidConfig.D == 0 {
					return fmt.Errorf("fan %s: all PID constants are zero", fanConfig.ID)
				}
				if err := validatePidControlAlgorithmGains(fanConfig.ID, "controlAlgorithm.pid", pidConfig.P, pidConfig.I, pidConfig.D); err != nil {
					return err
				}
			}
		}

		if fanConfig.HwMon != nil {
			if fanConfig.HwMon.Index != 0 {
				return removedHwmonFanIndexError(fanConfig)
			}
			if fanConfig.HwMon.RpmChannel == 0 && fanConfig.HwMon.PwmChannel == 0 {
				return fmt.Errorf("fan %s: hwMon.rpmChannel is missing (the RPM Channel column of `fan2go detect`). "+
					"For a fan without an RPM sensor, set only hwMon.pwmChannel", fanConfig.ID)
			}
			if fanConfig.HwMon.RpmChannel < 0 {
				return fmt.Errorf("fan %s: invalid rpmChannel, must be >= 1", fanConfig.ID)
			}
			if fanConfig.HwMon.PwmChannel < 0 {
				return fmt.Errorf("fan %s: invalid pwmChannel, must be >= 1", fanConfig.ID)
			}
		}

		validatePwmMapPoints := func(label string, pts map[int]int, strict bool) error {
			if len(pts) == 0 {
				return fmt.Errorf("fan '%s': %s requires at least one control point", fanConfig.ID, label)
			}
			for k, v := range pts {
				if k < 0 || k > 255 {
					return fmt.Errorf("fan '%s': %s key %d is out of range [0..255]", fanConfig.ID, label, k)
				}
				if v < 0 || v > 255 {
					return fmt.Errorf("fan '%s': %s value %d (key %d) is out of range [0..255]", fanConfig.ID, label, v, k)
				}
			}

			var err error
			if strict {
				err = util.IsStrictlyMonotonicallyIncreasing(pts)
			} else {
				err = util.IsMonotonicallyIncreasing(pts)
			}
			if err != nil {
				return fmt.Errorf("fan '%s': %s %w", fanConfig.ID, label, err)
			}

			return nil
		}

		if fanConfig.PwmMap != nil {
			pwmMapSubConfigs := 0
			if fanConfig.PwmMap.Autodetect != nil {
				pwmMapSubConfigs++
			}
			if fanConfig.PwmMap.Identity != nil {
				pwmMapSubConfigs++
			}
			if fanConfig.PwmMap.Linear != nil {
				pwmMapSubConfigs++
			}
			if fanConfig.PwmMap.Values != nil {
				pwmMapSubConfigs++
			}

			if pwmMapSubConfigs == 0 {
				return fmt.Errorf("fan '%s': pwmMap is set but no mode is specified", fanConfig.ID)
			}
			if pwmMapSubConfigs > 1 {
				return fmt.Errorf("fan '%s': only one pwmMap mode can be configured at a time", fanConfig.ID)
			}

			if fanConfig.PwmMap.Linear != nil {
				if err := validatePwmMapPoints("pwmMap linear", *fanConfig.PwmMap.Linear, true); err != nil {
					return err
				}
			}
			if fanConfig.PwmMap.Values != nil {
				if err := validatePwmMapPoints("pwmMap values", *fanConfig.PwmMap.Values, true); err != nil {
					return err
				}
			}
		}

		if fanConfig.SetPwmToGetPwmMap != nil {
			setPwmSubConfigs := 0
			if fanConfig.SetPwmToGetPwmMap.Autodetect != nil {
				setPwmSubConfigs++
			}
			if fanConfig.SetPwmToGetPwmMap.Identity != nil {
				setPwmSubConfigs++
			}
			if fanConfig.SetPwmToGetPwmMap.Linear != nil {
				setPwmSubConfigs++
			}
			if fanConfig.SetPwmToGetPwmMap.Values != nil {
				setPwmSubConfigs++
			}

			if setPwmSubConfigs == 0 {
				return fmt.Errorf("fan '%s': setPwmToGetPwmMap is set but no mode is specified", fanConfig.ID)
			}
			if setPwmSubConfigs > 1 {
				return fmt.Errorf("fan '%s': only one setPwmToGetPwmMap mode can be configured at a time", fanConfig.ID)
			}

			if fanConfig.SetPwmToGetPwmMap.Linear != nil {
				if err := validatePwmMapPoints("setPwmToGetPwmMap linear", *fanConfig.SetPwmToGetPwmMap.Linear, false); err != nil {
					return err
				}
			}
			if fanConfig.SetPwmToGetPwmMap.Values != nil {
				if err := validatePwmMapPoints("setPwmToGetPwmMap values", *fanConfig.SetPwmToGetPwmMap.Values, false); err != nil {
					return err
				}
			}
		}

		if fanConfig.ControlMode != nil {
			cm := fanConfig.ControlMode

			if cm.Active != nil {
				if err := validateControlModeValue(fanConfig, "controlMode.active", string(*cm.Active)); err != nil {
					return err
				}
			}

			if cm.OnExit != nil {
				hasRestore := cm.OnExit.Restore != nil
				hasNone := cm.OnExit.None != nil
				hasMode := cm.OnExit.ControlMode != nil
				hasSpeed := cm.OnExit.Speed != nil

				if !hasRestore && !hasNone && !hasMode && !hasSpeed {
					return fmt.Errorf("fan '%s': controlMode.onExit is set but no option is specified", fanConfig.ID)
				}
				if (hasRestore || hasNone) && (hasMode || hasSpeed) {
					return fmt.Errorf("fan '%s': controlMode.onExit restore/none cannot be combined with mode/speed", fanConfig.ID)
				}
				if hasRestore && hasNone {
					return fmt.Errorf("fan '%s': controlMode.onExit restore and none cannot be combined", fanConfig.ID)
				}

				if hasMode {
					if err := validateControlModeValue(fanConfig, "controlMode.onExit.mode", string(*cm.OnExit.ControlMode)); err != nil {
						return err
					}
				}
				if hasSpeed {
					speed := *cm.OnExit.Speed
					if speed < 0 || speed > 255 {
						return fmt.Errorf("fan '%s': controlMode.onExit.speed must be in [0..255], got %d", fanConfig.ID, speed)
					}
					warnAboutOnExitSpeed(fanConfig, cm.OnExit, speed)
				}
			}
		}

		// after the pwmMap checks: the floor is checked with the configured pwmMap
		if err := validateNeverStopFloor(fanConfig); err != nil {
			return err
		}

		if fanConfig.File != nil {
			if len(fanConfig.File.Path) <= 0 {
				return fmt.Errorf("fan %s: no file path provided", fanConfig.ID)
			}
		}

		if fanConfig.Cmd != nil {
			cmdConfig := fanConfig.Cmd
			if cmdConfig.SetPwm == nil {
				return fmt.Errorf("fan %s: missing setPwm configuration", fanConfig.ID)
			}
			if len(cmdConfig.SetPwm.Exec) <= 0 {
				return fmt.Errorf("fan %s: setPwm executable is missing", fanConfig.ID)
			}
			for _, command := range cmdConfig.Commands() {
				if command.Exec.Timeout < 0 {
					return fmt.Errorf("fan %s: cmd.%s.timeout must be >= 0, got %s", fanConfig.ID, command.Key, command.Exec.Timeout)
				}
			}
			if err := validateCmdFanMode(fanConfig.ID, cmdConfig); err != nil {
				return err
			}
		}
		warnAboutControlModeWithoutEffect(fanConfig)
	}

	return nil
}

// validateCmdFanMode checks the setMode and getMode commands of a cmd fan.
func validateCmdFanMode(fanID string, cmdConfig *CmdFanConfig) error {
	if cmdConfig.SetMode == nil {
		if cmdConfig.GetMode != nil {
			return fmt.Errorf("fan %s: cmd.getMode needs cmd.setMode: fan2go can't restore a control mode it can't set", fanID)
		}
		return nil
	}
	if len(cmdConfig.SetMode.Exec) <= 0 {
		return fmt.Errorf("fan %s: setMode executable is missing", fanID)
	}
	if !slices.ContainsFunc(cmdConfig.SetMode.Args, func(arg string) bool { return strings.Contains(arg, CmdFanModePlaceholder) }) {
		return fmt.Errorf("fan %s: cmd.setMode.args must contain %s, which is replaced with the control mode (pwm, auto or disabled)",
			fanID, CmdFanModePlaceholder)
	}
	if cmdConfig.GetMode != nil && len(cmdConfig.GetMode.Exec) <= 0 {
		return fmt.Errorf("fan %s: getMode executable is missing", fanID)
	}
	return nil
}

// warnAboutControlModeWithoutEffect warns about a configured control mode other than manual on a fan that has no
// control mode: file fans, and cmd fans without a setMode command.
func warnAboutControlModeWithoutEffect(fanConfig FanConfig) {
	cm := fanConfig.ControlMode
	if cm == nil {
		return
	}
	var hint string
	switch {
	case fanConfig.File != nil:
		hint = "a file fan has no control mode"
	case fanConfig.Cmd != nil && fanConfig.Cmd.SetMode == nil:
		hint = "a cmd fan needs cmd.setMode for it"
	default:
		return
	}
	if cm.Active != nil && !isManualControlModeValue(*cm.Active) {
		ui.Warning("fan %s: controlMode.active: %s has no effect, %s", fanConfig.ID, *cm.Active, hint)
	}
	if cm.OnExit != nil && cm.OnExit.ControlMode != nil && !isManualControlModeValue(*cm.OnExit.ControlMode) {
		ui.Warning("fan %s: controlMode.onExit.mode: %s has no effect, %s", fanConfig.ID, *cm.OnExit.ControlMode, hint)
	}
}

// validateFanPwmLimits checks the configured minPwm, startPwm, maxPwm and maxPwmRule of a fan.
// Unset values are detected during fan initialization and can't be checked here.
func validateFanPwmLimits(fanConfig FanConfig) error {
	limits := []struct {
		key   string
		value *int
	}{
		{"minPwm", fanConfig.MinPwm},
		{"startPwm", fanConfig.StartPwm},
		{"maxPwm", fanConfig.MaxPwm},
	}
	for _, l := range limits {
		if l.value != nil && (*l.value < 0 || *l.value > 255) {
			return fmt.Errorf("fan %s: %s must be in [0..255], got %d", fanConfig.ID, l.key, *l.value)
		}
	}

	if fanConfig.MaxPwm != nil {
		maxPwm := *fanConfig.MaxPwm
		if fanConfig.MinPwm != nil && *fanConfig.MinPwm > maxPwm {
			return fmt.Errorf("fan %s: minPwm (%d) must be <= maxPwm (%d)", fanConfig.ID, *fanConfig.MinPwm, maxPwm)
		}
		if fanConfig.StartPwm != nil && *fanConfig.StartPwm > maxPwm {
			return fmt.Errorf("fan %s: startPwm (%d) must be <= maxPwm (%d)", fanConfig.ID, *fanConfig.StartPwm, maxPwm)
		}
		warnAboutMaxPwmWithPwmMap(fanConfig, maxPwm)
	}

	switch fanConfig.MaxPwmRule {
	case "", MaxPwmFullRange:
	case MaxPwmSaturation:
		if fanConfig.MaxPwm != nil {
			ui.Warning("fan %s: maxPwmRule: %s is ignored, the configured maxPwm (%d) is used", fanConfig.ID,
				MaxPwmSaturation, *fanConfig.MaxPwm)
		} else if fanConfig.HwMon == nil && fanConfig.Nvidia == nil {
			ui.Warning("fan %s: maxPwmRule: %s is ignored, only hwmon and nvidia fans are analyzed", fanConfig.ID,
				MaxPwmSaturation)
		}
	default:
		return fmt.Errorf("fan %s: invalid maxPwmRule %q, must be one of: %s | %s",
			fanConfig.ID, fanConfig.MaxPwmRule, MaxPwmFullRange, MaxPwmSaturation)
	}

	if fanConfig.MinPwm != nil && fanConfig.StartPwm != nil && *fanConfig.MinPwm > *fanConfig.StartPwm {
		ui.Warning("fan %s: suspicious pwm config: minPwm (%d) > startPwm (%d)", fanConfig.ID, *fanConfig.MinPwm, *fanConfig.StartPwm)
	}
	if fanConfig.MinPwm != nil && fanConfig.StartPwm != nil && *fanConfig.MinPwm < *fanConfig.StartPwm && !fanConfig.NeverStop &&
		fanConfig.GetKickStart().Mode == KickStartOff {
		// without a kick, a fan that stopped doesn't get a higher PWM value to start again
		ui.Warning("fan %s: minPwm (%d) < startPwm (%d) without neverStop and with kickStart.mode: %s: once the fan "+
			"stopped, a PWM value between minPwm and startPwm may not start it again, so it stays stopped. Set minPwm "+
			"to at least startPwm, enable kickStart or set neverStop: true",
			fanConfig.ID, *fanConfig.MinPwm, *fanConfig.StartPwm, KickStartOff)
	}

	return nil
}

// validateNeverStopFloor rejects a file or cmd fan with neverStop whose PWM floor is written as raw PWM 0. These fans
// aren't analyzed, so their floor is the configured minPwm, else the configured startPwm, else 0 (see
// fans.unanalyzedMinPwm). It is a target value, before the pwmMap: with a configured pwmMap, the raw value it maps
// the floor to is checked (a pwmMap that maps 0 to a spinning value keeps the fan spinning); without one (or with
// the autodetected pwmMap, which is only known at runtime), the floor itself. If it is 0, a curve value of 0 stops the
// fan despite neverStop. Most of these fans have no RPM sensor that would notice, and with one, the neverStop stall
// detection only reacts after the fan stopped.
// hwmon and nvidia fans aren't checked here: whether they get a minPwm from an analysis depends on their RPM sensor,
// which is only known at runtime.
func validateNeverStopFloor(fanConfig FanConfig) error {
	if !fanConfig.NeverStop || (fanConfig.File == nil && fanConfig.Cmd == nil) {
		return nil
	}
	floor := 0
	if fanConfig.MinPwm != nil {
		floor = *fanConfig.MinPwm
	} else if fanConfig.StartPwm != nil {
		floor = *fanConfig.StartPwm
	}
	raw := floor
	if pwmMap := configuredPwmMapValues(fanConfig.PwmMap); pwmMap != nil {
		raw = pwmMap[floor]
	}
	if raw > 0 {
		return nil
	}
	return fmt.Errorf("fan %s: neverStop on a file or cmd fan needs a floor (minPwm, else startPwm) that the pwmMap "+
		"doesn't map to 0, otherwise a curve value of 0 writes raw PWM 0 and stops the fan: set minPwm (a value "+
		"before the pwmMap) to the lowest value that keeps the fan spinning", fanConfig.ID)
}

// warnAboutNvidiaPercentMaxPwm warns if an nvidia fan has a configured maxPwm of 100 or less. Before fan2go 1.0.0,
// nvidia fans took PWM values in percent, so `maxPwm: 100` meant full speed. Now they use 0..255 like every other fan
// type, and such a value limits the fan to 40 % or less.
func warnAboutNvidiaPercentMaxPwm(fanConfig FanConfig) {
	if fanConfig.Nvidia == nil || fanConfig.MaxPwm == nil || *fanConfig.MaxPwm > 100 {
		return
	}
	maxPwm := *fanConfig.MaxPwm
	ui.Warning("fan %s: maxPwm (%d) limits this nvidia fan to %d%%: since fan2go 1.0.0, nvidia fans take PWM values "+
		"in 0..255 like every other fan type, not in percent. If %d was meant as percent, use %d (or remove maxPwm "+
		"for full speed); convert minPwm, startPwm, kickStart.pwm, controlMode.onExit.speed and the pwmMap the "+
		"same way (percent x 2.55)",
		fanConfig.ID, maxPwm, (maxPwm*100+254)/255, maxPwm, maxPwm*255/100)
}

// warnAboutNvidiaUnscaledCurveValues warns if an nvidia fan uses unscaled curve values. Before fan2go 1.0.0, they
// were written to nvidia fans as percent, so a curve with plain numbers written as percent (e.g. 50 for 50 %) runs
// the fan slower now (50 is 20 %). Percent values in the curve (e.g. "50%") are not affected.
func warnAboutNvidiaUnscaledCurveValues(fanConfig FanConfig) {
	if fanConfig.Nvidia == nil || !fanConfig.UseUnscaledCurveValues {
		return
	}
	ui.Warning("fan %s: useUnscaledCurveValues: since fan2go 1.0.0, the curve values of nvidia fans are PWM values "+
		"in 0..255 like for every other fan type, not percent (e.g. 50 is 20%%). If the curve has plain numbers that "+
		"are meant as percent, multiply them by 2.55 or write them as percent values (e.g. \"50%%\"). Percent values "+
		"run the fan slower than before too: they used to be clamped (from \"40%%\" on, the fan ran at full speed), "+
		"now \"50%%\" is 51%%", fanConfig.ID)
}

// warnAboutNvidiaPercentPwmMap warns if an nvidia fan has a configured pwmMap whose highest value is 100 or less.
// Before fan2go 1.0.0, the values of the pwmMap were written to nvidia fans as percent, so a pwmMap to 0..100 reached
// full speed. Now they are PWM values in 0..255, and such a pwmMap limits the fan to 40 % or less.
func warnAboutNvidiaPercentPwmMap(fanConfig FanConfig) {
	if fanConfig.Nvidia == nil || fanConfig.PwmMap == nil {
		return
	}
	pwmMap := configuredPwmMapValues(fanConfig.PwmMap)
	if pwmMap == nil {
		return
	}
	highest := 0
	for _, value := range pwmMap {
		highest = max(highest, value)
	}
	if highest > 100 {
		return
	}
	ui.Warning("fan %s: the highest value of the pwmMap (%d) limits this nvidia fan to %d%%: since fan2go 1.0.0, "+
		"nvidia fans take PWM values in 0..255 like every other fan type, not in percent. If the values of the pwmMap "+
		"are meant as percent, multiply them by 2.55 (100 becomes 255)",
		fanConfig.ID, highest, (highest*100+254)/255)
}

// warnAboutMaxPwmWithPwmMap warns about a configured maxPwm that doesn't do what the user likely meant. maxPwm is a
// target value (before the pwmMap), for every fan type:
//   - maxPwm 0, or a configured pwmMap that maps maxPwm to 0: the fan never spins while fan2go controls it.
//   - file and cmd fans with a configured pwmMap that changes maxPwm: up to 0.16 their maxPwm didn't limit the curve
//     scaling, so a maxPwm written in device units (after the pwmMap) limits them more than meant.
//   - other fans: maxPwm looks like a raw value of the pwmMap. It is at least the highest value the pwmMap writes,
//     but the pwmMap maps it to a lower one. E.g. with a pwmMap from 0..255 to 0..100 (a device that takes
//     percent), maxPwm: 100 limits the fan to the value the pwmMap writes for 100 (39), not to 100 %.
func warnAboutMaxPwmWithPwmMap(fanConfig FanConfig, maxPwm int) {
	if maxPwm == 0 {
		ui.Warning("fan %s: maxPwm is 0, so the fan never spins while fan2go controls it", fanConfig.ID)
		return
	}
	pwmMap := configuredPwmMapValues(fanConfig.PwmMap)
	if pwmMap == nil {
		return
	}
	mapped := pwmMap[maxPwm]
	if mapped == 0 {
		ui.Warning("fan %s: maxPwm (%d) is a value before the pwmMap, which maps it to 0, so the fan never spins "+
			"while fan2go controls it", fanConfig.ID, maxPwm)
		return
	}
	if fanConfig.File != nil || fanConfig.Cmd != nil {
		if mapped != maxPwm {
			ui.Warning("fan %s: maxPwm (%d) is a value before the pwmMap, which maps it to %d, so the fan never gets "+
				"faster than %d. If maxPwm is meant in the units of the device (after the pwmMap), convert it to a value "+
				"before the pwmMap, or remove it", fanConfig.ID, maxPwm, mapped, mapped)
		}
		return
	}
	highestRaw := 0
	for _, value := range pwmMap {
		highestRaw = max(highestRaw, value)
	}
	if maxPwm >= highestRaw && mapped < highestRaw {
		ui.Warning("fan %s: maxPwm (%d) is a value before the pwmMap, which maps it to %d, below the highest value "+
			"the pwmMap writes (%d), so the fan never gets faster than %d. If maxPwm is meant as the highest value "+
			"of the device, remove it: the pwmMap already limits the values written to the fan",
			fanConfig.ID, maxPwm, mapped, highestRaw, mapped)
	}
}

// warnAboutOnExitSpeed warns if controlMode.onExit.speed (a valid target value) may leave the fan stopped
// after fan2go exits: if it is mapped to 0 (by the configured pwmMap; with the autodetected pwmMap, if it is 0),
// or if it is below minPwm or startPwm. On exit, the speed is only mapped through the pwmMap: minPwm, startPwm
// and neverStop are not applied to it.
func warnAboutOnExitSpeed(fanConfig FanConfig, onExit *OnExitConfig, speed int) {
	// in another control mode than manual PWM (e.g. auto), the fan may not use the speed
	stops := "stops"
	if onExit.ControlMode != nil && !isManualControlModeValue(*onExit.ControlMode) {
		stops = fmt.Sprintf("may stop (unless it ignores the speed in controlMode.onExit.mode %s)", *onExit.ControlMode)
	}
	if pwmMap := configuredPwmMapValues(fanConfig.PwmMap); pwmMap != nil {
		if pwmMap[speed] == 0 {
			if speed == 0 {
				ui.Warning("fan %s: controlMode.onExit.speed is 0, so the fan %s when fan2go exits", fanConfig.ID, stops)
			} else {
				ui.Warning("fan %s: controlMode.onExit.speed (%d) is mapped to 0 by the pwmMap, so the fan %s when "+
					"fan2go exits. Set onExit.speed to a value that the pwmMap maps to a higher value", fanConfig.ID, speed, stops)
			}
			return
		}
	} else if speed == 0 {
		// the autodetected pwmMap maps 0 to the lowest value the driver accepts, usually 0
		ui.Warning("fan %s: controlMode.onExit.speed is 0, so the fan may stop when fan2go exits", fanConfig.ID)
		return
	}
	if fanConfig.MinPwm != nil && speed < *fanConfig.MinPwm {
		ui.Warning("fan %s: controlMode.onExit.speed (%d) is below minPwm (%d), so the fan may stop when fan2go "+
			"exits: on exit, minPwm and neverStop are not applied to it", fanConfig.ID, speed, *fanConfig.MinPwm)
	} else if fanConfig.StartPwm != nil && speed < *fanConfig.StartPwm {
		ui.Warning("fan %s: controlMode.onExit.speed (%d) is below startPwm (%d), so a fan that is stopped when "+
			"fan2go exits may not start again: on exit, startPwm and neverStop are not applied to it",
			fanConfig.ID, speed, *fanConfig.StartPwm)
	}
}

// isManualControlModeValue returns true if value is the manual PWM control mode ("pwm", "manual" or 1).
func isManualControlModeValue(value ControlModeValue) bool {
	s := strings.ToLower(strings.TrimSpace(string(value)))
	return s == "pwm" || s == "manual" || s == "1"
}

// configuredPwmMapValues returns the configured pwmMap (identity, values or linear) expanded to the keys
// [0..255], or nil if it is autodetected (it is only known once the fan has been analyzed).
func configuredPwmMapValues(pwmMap *PwmMapConfig) map[int]int {
	if pwmMap == nil {
		return nil
	}
	var expanded map[int]int
	var err error
	switch {
	case pwmMap.Identity != nil:
		expanded, err = util.InterpolateLinearlyInt(&map[int]int{0: 0, 255: 255}, 0, 255)
	case pwmMap.Values != nil:
		pts := map[int]int(*pwmMap.Values)
		expanded, err = util.InterpolateStepInt(&pts, 0, 255)
	case pwmMap.Linear != nil:
		pts := map[int]int(*pwmMap.Linear)
		expanded, err = util.InterpolateLinearlyInt(&pts, 0, 255)
	}
	if err != nil {
		return nil
	}
	return expanded
}

// validateKickStart checks the kickStart config of a fan.
func validateKickStart(fanConfig FanConfig) error {
	kick := fanConfig.KickStart
	if kick == nil {
		return nil
	}
	switch kick.Mode {
	case "", KickStartAuto, KickStartFixed, KickStartOff:
	default:
		return fmt.Errorf("fan %s: invalid kickStart.mode %q, must be one of: %s | %s | %s",
			fanConfig.ID, kick.Mode, KickStartAuto, KickStartFixed, KickStartOff)
	}
	if kick.Pwm != nil {
		pwm := *kick.Pwm
		if pwm < 1 || pwm > 255 {
			return fmt.Errorf("fan %s: kickStart.pwm must be in [1..255], got %d", fanConfig.ID, pwm)
		}
		if fanConfig.MaxPwm != nil && pwm > *fanConfig.MaxPwm {
			return fmt.Errorf("fan %s: kickStart.pwm (%d) must be <= maxPwm (%d)", fanConfig.ID, pwm, *fanConfig.MaxPwm)
		}
		if kick.Mode == KickStartOff {
			ui.Warning("fan %s: kickStart.pwm has no effect with kickStart.mode: %s", fanConfig.ID, KickStartOff)
		}
		// the scaled target is at least minPwm (without a configured one: startPwm, for all fan types), and only a
		// kick above the target is sent
		if floor := fanConfig.MinPwm; floor != nil && pwm <= *floor {
			ui.Warning("fan %s: kickStart.pwm (%d) is not above minPwm (%d): with kickStart.mode: %s or without a working "+
				"RPM sensor, the fan is never kicked", fanConfig.ID, pwm, *floor, KickStartFixed)
		} else if floor := fanConfig.StartPwm; fanConfig.MinPwm == nil && floor != nil && pwm <= *floor {
			ui.Warning("fan %s: kickStart.pwm (%d) is not above startPwm (%d), which is also minPwm: with "+
				"kickStart.mode: %s or without a working RPM sensor, the fan is never kicked", fanConfig.ID, pwm, *floor,
				KickStartFixed)
		}
	} else if kick.Mode == KickStartFixed {
		return fmt.Errorf("fan %s: kickStart.mode: %s requires kickStart.pwm", fanConfig.ID, KickStartFixed)
	}
	if kick.Duration < 0 {
		return fmt.Errorf("fan %s: kickStart.duration must be >= 0, got %s", fanConfig.ID, kick.Duration)
	}
	if kick.Duration > MaxKickStartDuration {
		return fmt.Errorf("fan %s: kickStart.duration must be <= %s, got %s", fanConfig.ID, MaxKickStartDuration, kick.Duration)
	}
	if kick.Duration > 0 && kick.Duration < MinKickStartDuration {
		ui.Warning("fan %s: kickStart.duration (%s) is shorter than %s, a kick is held for %s", fanConfig.ID,
			kick.Duration, MinKickStartDuration, MinKickStartDuration)
	}
	return nil
}

func curveIdExists(curveId string, config *Configuration) bool {
	for _, curve := range config.Curves {
		if curve.ID == curveId {
			return true
		}
	}

	return false
}

// validateControlModeValue checks a control mode value of the fan fanConfig (in the field field). It rejects negative
// integers and, on nvidia fans, integers >= 3 (driver specific modes of hwmon fans). hwmon fans reject a negative mode
// and nvidia fans a mode >= 3 when it is set (on exit: a fallback to full speed and an incomplete restore that warns on
// every start). On nvidia fans, a negative mode meant automatic control. A cmd fan with setMode only has the modes with
// a name, on file fans and cmd fans without it the mode has no effect (see warnAboutControlModeWithoutEffect).
func validateControlModeValue(fanConfig FanConfig, field, s string) error {
	if i, err := strconv.Atoi(s); err == nil {
		if i < 0 {
			return fmt.Errorf("fan '%s': invalid %s %d: integer control modes must be >= 0 (or use auto, pwm or disabled)", fanConfig.ID, field, i)
		}
		if fanConfig.Nvidia != nil && i > 2 {
			return fmt.Errorf("fan '%s': invalid %s %d: nvidia fans support only auto (2), pwm (1) and disabled (0)", fanConfig.ID, field, i)
		}
		if fanConfig.Cmd != nil && fanConfig.Cmd.SetMode != nil && i > 2 {
			return fmt.Errorf("fan '%s': invalid %s %d: cmd fans support only auto (2), pwm (1) and disabled (0)", fanConfig.ID, field, i)
		}
		return nil
	}
	switch strings.ToLower(s) {
	case "auto", "automatic", "pwm", "manual", "disabled":
		return nil
	default:
		return fmt.Errorf("fan '%s': invalid %s %q (valid: auto, pwm, disabled, or integer)", fanConfig.ID, field, s)
	}
}

const (
	// minReasonableTimeConstant is the timeConstant of the direct control algorithm below which validation warns
	// (e.g. "2ms" instead of "2s")
	minReasonableTimeConstant = 100 * time.Millisecond
	// maxReasonableTimeConstant is the timeConstant of the direct control algorithm above which validation warns
	maxReasonableTimeConstant = time.Minute
	// maxReasonableFullRampUp is the time a full increase (0 to 255) may take with rampUp before validation warns
	maxReasonableFullRampUp = time.Minute
	// maxReasonableDeadband is the deadband (10%) above which validation warns
	maxReasonableDeadband = 25.5
)

// validateDirectControlAlgorithm checks the options of the direct control algorithm of a fan.
// tickRate is fanController.adjustmentTickRate (validated later, it may be <= 0 here).
func validateDirectControlAlgorithm(fanID string, direct DirectControlAlgorithmConfig, tickRate time.Duration) error {
	const key = "controlAlgorithm.direct"

	timeConstant := direct.TimeConstant.Duration()
	if timeConstant < 0 {
		return fmt.Errorf("fan %s: %s.timeConstant must be >= 0, got %s", fanID, key, timeConstant)
	}
	if timeConstant > 0 && timeConstant < minReasonableTimeConstant {
		ui.Warning("fan %s: %s.timeConstant is %s, which smooths almost nothing (did you mean e.g. "+
			"\"2s\"?)", fanID, key, timeConstant)
	}
	if timeConstant > maxReasonableTimeConstant {
		ui.Warning("fan %s: %s.timeConstant is %s, the fan will react very slowly to temperature changes",
			fanID, key, timeConstant)
	}

	for _, rate := range []struct {
		name  string
		value CurveUnits
	}{{"rampUp", direct.RampUp}, {"rampDown", direct.RampDown}} {
		if err := validateCurveUnits(fanID, key+"."+rate.name, rate.value); err != nil {
			return err
		}
	}
	if direct.RampUp > 0 {
		if fullRamp := time.Duration(255 / direct.RampUp.Value() * float64(time.Second)); fullRamp > maxReasonableFullRampUp {
			ui.Warning("fan %s: %s.rampUp is %v per second, so a full increase of the fan speed takes %s, "+
				"which delays cooling", fanID, key, direct.RampUp.Value(), fullRamp.Round(time.Second))
		}
	}

	if err := validateCurveUnits(fanID, key+".deadband", direct.Deadband); err != nil {
		return err
	}
	if direct.Deadband >= 255 {
		return fmt.Errorf("fan %s: %s.deadband must be < 255 (100%%), got %v", fanID, key, direct.Deadband.Value())
	}
	if direct.Deadband > maxReasonableDeadband {
		ui.Warning("fan %s: %s.deadband is %v (more than 10%%), the fan speed may stay noticeably off the curve",
			fanID, key, direct.Deadband.Value())
	}

	if direct.RemovedMaxPwmChangePerCycle != nil {
		if direct.RampUp > 0 || direct.RampDown > 0 {
			// it couldn't be combined with them before either
			return fmt.Errorf("fan %s: %s.maxPwmChangePerCycle was removed in 1.0.0, remove it (rampUp and rampDown "+
				"replace it)", fanID, key)
		}
		return removedMaxPwmChangePerCycleError(fanID, key, *direct.RemovedMaxPwmChangePerCycle, tickRate)
	}
	return nil
}

// removedMaxPwmChangePerCycleError returns the error for a direct control algorithm that still uses
// maxPwmChangePerCycle, which was removed in 1.0.0. It limited the change per cycle, so it depended on
// fanController.adjustmentTickRate: the error shows rampUp and rampDown with the same limit per second at the
// configured tickRate.
func removedMaxPwmChangePerCycleError(fanID, key string, maxPwmChangePerCycle int, tickRate time.Duration) error {
	if maxPwmChangePerCycle <= 0 || tickRate <= 0 {
		return fmt.Errorf("fan %s: %s.maxPwmChangePerCycle was removed in 1.0.0, replace it with rampUp and rampDown "+
			"(the maximum change per second, in curve units)", fanID, key)
	}
	perSecond := float64(maxPwmChangePerCycle) / tickRate.Seconds()
	return fmt.Errorf("fan %s: %s.maxPwmChangePerCycle was removed in 1.0.0, because it depended on "+
		"fanController.adjustmentTickRate. With the current adjustmentTickRate of %s, %d per cycle is %v per second, "+
		"replace it with:\n"+
		"        rampUp: %v\n"+
		"        rampDown: %v",
		fanID, key, tickRate, maxPwmChangePerCycle, perSecond, perSecond, perSecond)
}

// validateCurveUnits checks that a CurveUnits value (a rate or a deadband) is >= 0 and finite.
func validateCurveUnits(fanID string, key string, value CurveUnits) error {
	v := value.Value()
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("fan %s: %s must be a finite number, got %v", fanID, key, v)
	}
	if v < 0 {
		return fmt.Errorf("fan %s: %s must be >= 0, got %v", fanID, key, v)
	}
	return nil
}
