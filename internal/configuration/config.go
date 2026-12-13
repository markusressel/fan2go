package configuration

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/creasty/defaults"
	"github.com/go-viper/mapstructure/v2"

	"github.com/markusressel/fan2go/internal/ui"
	"github.com/mitchellh/go-homedir"
	"github.com/spf13/viper"
)

type Configuration struct {
	DbPath string `json:"dbPath"`

	RunFanInitializationInParallel bool    `json:"runFanInitializationInParallel"`
	MaxRpmDiffForSettledFan        float64 `json:"maxRpmDiffForSettledFan"`
	// FanResponseDelay is a duration string (e.g. "2s" or "500ms"); plain numbers other than 0 are rejected (before
	// 1.0.0 they meant seconds, see SecondsOrDuration)
	FanResponseDelay SecondsOrDuration `json:"fanResponseDelay"`

	TempSensorPollingRate time.Duration `json:"tempSensorPollingRate"`
	TempRollingWindowSize int           `json:"tempRollingWindowSize"`
	// SensorStaleTimeout is the time after the last successful reading of a sensor after which its value
	// is considered stale, and the curves using it can't be evaluated anymore.
	// nil means unset, see GetSensorStaleTimeout for the effective value.
	SensorStaleTimeout *UnitDuration `json:"sensorStaleTimeout,omitempty"`

	RpmPollingRate       time.Duration `json:"rpmPollingRate"`
	RpmRollingWindowSize int           `json:"rpmRollingWindowSize"`

	// RemovedControllerAdjustmentTickRate holds the value of the removed controllerAdjustmentTickRate key (replaced
	// by FanController.AdjustmentTickRate in 1.0.0), so that the config validation can reject it with the replacement.
	// Its JSON name is kept, so the REST API output doesn't change; the value is always 0 in a valid config.
	RemovedControllerAdjustmentTickRate RemovedMillisecondsDuration `mapstructure:"controllerAdjustmentTickRate" json:"controllerAdjustmentTickRate"`

	Analysis      AnalysisConfig      `json:"analysis"`
	FanController FanControllerConfig `json:"fanController"`

	Fans    []FanConfig    `json:"fans"`
	Sensors []SensorConfig `json:"sensors"`
	Curves  []CurveConfig  `json:"curves"`

	// CmdUser is the user that the commands of cmd fans and sensors run as, unless a command sets RunAsRoot.
	// Empty means DefaultCmdUser, see CmdRunAs.
	CmdUser string `json:"cmdUser"`

	Api        ApiConfig        `json:"api"`
	Statistics StatisticsConfig `json:"statistics"`
	Profiling  ProfilingConfig  `json:"profiling"`
}

var CurrentConfig Configuration

const (
	// minDefaultSensorStaleTimeout is the lower bound of the default sensorStaleTimeout
	minDefaultSensorStaleTimeout = 10 * time.Second
	// defaultSensorStaleTimeoutPollingPeriods is the number of tempSensorPollingRate periods
	// of the default sensorStaleTimeout
	defaultSensorStaleTimeoutPollingPeriods = 10
)

// GetSensorStaleTimeout returns the effective sensorStaleTimeout: the configured value, or
// max(10s, 10 * tempSensorPollingRate) if it is not set.
func (c *Configuration) GetSensorStaleTimeout() time.Duration {
	if c.SensorStaleTimeout != nil {
		return c.SensorStaleTimeout.Duration()
	}
	return max(minDefaultSensorStaleTimeout, defaultSensorStaleTimeoutPollingPeriods*c.TempSensorPollingRate)
}

// ConfigSearchPaths are the directories that are searched for the config file if none is given with --config, in
// this order. The first fan2go.yaml found is used (or fan2go with another extension viper reads, e.g. .yml or
// .json). "$HOME" stands for the home directory of the user.
var ConfigSearchPaths = []string{".", "$HOME", "/etc/fan2go"}

// ConfigSearchPathsDescription describes ConfigSearchPaths for help texts, e.g. "./, $HOME/ and /etc/fan2go/"
func ConfigSearchPathsDescription() string {
	dirs := make([]string, len(ConfigSearchPaths))
	for i, dir := range ConfigSearchPaths {
		dirs[i] = dir + "/"
	}
	return strings.Join(dirs[:len(dirs)-1], ", ") + " and " + dirs[len(dirs)-1]
}

// InitConfig sets up viper to find the config file. The returned error is a ConfigError.
func InitConfig(cfgFile string) error {
	viper.SetConfigName("fan2go")

	if cfgFile != "" {
		// Use config file from the flag.
		viper.SetConfigFile(cfgFile)
	} else {
		// Find home directory.
		home, err := homedir.Dir()
		if err != nil {
			return NewConfigError(fmt.Errorf("couldn't detect home directory: %w", err))
		}

		for _, dir := range ConfigSearchPaths {
			viper.AddConfigPath(strings.ReplaceAll(dir, "$HOME", home))
		}
	}

	bindEnvironmentVariables()
	for _, name := range unprefixedEnvironmentVariables(os.LookupEnv) {
		ui.Warning("Environment variable %s is ignored, use %s_%s to override the config key", name, EnvPrefix, name)
	}
	setDefaultValues()
	return nil
}

// unprefixedEnvironmentVariables returns the names of the set environment variables that are named like a top-level
// config key without the FAN2GO_ prefix (e.g. DBPATH). Up to 0.16 they overrode the key, now they are ignored.
// Nested keys are left out: 0.16 didn't read them.
func unprefixedEnvironmentVariables(lookupEnv func(string) (string, bool)) []string {
	var names []string
	for _, key := range envKeys(reflect.TypeFor[Configuration](), "") {
		if strings.Contains(key, ".") {
			continue
		}
		name := strings.ToUpper(key)
		if _, ok := lookupEnv(name); ok {
			names = append(names, name)
		}
	}
	return names
}

// EnvPrefix is the prefix of the environment variables that override config keys, see bindEnvironmentVariables
const EnvPrefix = "FAN2GO"

// bindEnvironmentVariables makes every config key with a single value (not a list or map) overridable by an
// environment variable: FAN2GO_ followed by the key path in upper case, with "_" between the levels, e.g.
// FAN2GO_DBPATH for dbPath and FAN2GO_API_PORT for api.port. The value is decoded and validated like a value
// from the config file. The lists (fans, sensors, curves) can't be set this way. Environment variables without
// the prefix are ignored.
func bindEnvironmentVariables() {
	viper.SetEnvPrefix(EnvPrefix)
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	for _, key := range envKeys(reflect.TypeFor[Configuration](), "") {
		// BindEnv only fails without a key
		_ = viper.BindEnv(key)
	}
}

// envLeafStructTypes are struct types that a decode hook reads from a single value, so they are one key, not a
// nested section
var envLeafStructTypes = map[reflect.Type]bool{
	reflect.TypeFor[DefaultTrueBool](): true,
}

var textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()

// isEnvLeafType reports whether a field of type t is read from a single value although t is a struct
func isEnvLeafType(t reflect.Type) bool {
	return envLeafStructTypes[t] || t.Implements(textUnmarshalerType) || reflect.PointerTo(t).Implements(textUnmarshalerType)
}

// envKeys returns the viper keys (the mapstructure name, or else the field name) of the fields of t that have a single
// value, recursing into nested structs.
// Lists and maps are skipped.
func envKeys(t reflect.Type, prefix string) []string {
	var keys []string
	for field := range t.Fields() {
		if !field.IsExported() {
			continue
		}
		name := field.Name
		if tag := strings.Split(field.Tag.Get("mapstructure"), ",")[0]; tag != "" {
			name = tag
		}
		key := prefix + strings.ToLower(name)
		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if isEnvLeafType(fieldType) {
			keys = append(keys, key)
			continue
		}
		switch fieldType.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map, reflect.Interface, reflect.Func, reflect.Chan:
			continue
		case reflect.Struct:
			keys = append(keys, envKeys(fieldType, key+".")...)
		default:
			keys = append(keys, key)
		}
	}
	return keys
}

// defaultDbPath is the default of dbPath
const defaultDbPath = "/var/lib/fan2go/fan2go.db"

func setDefaultValues() {
	viper.SetDefault("dbpath", defaultDbPath)
	viper.SetDefault("RunFanInitializationInParallel", true)
	viper.SetDefault("MaxRpmDiffForSettledFan", 20.0)
	viper.SetDefault("FanResponseDelay", 2*time.Second)
	viper.SetDefault("TempSensorPollingRate", 200*time.Millisecond)
	viper.SetDefault("TempRollingWindowSize", 10)
	viper.SetDefault("RpmPollingRate", 1*time.Second)
	viper.SetDefault("RpmRollingWindowSize", 10)

	viper.SetDefault("Analysis", AnalysisConfig{
		CoarseStep:    16,
		SampleCount:   3,
		SampleDelay:   200 * time.Millisecond,
		SettleTimeout: 30 * time.Second,
	})
	viper.SetDefault("Analysis.CoarseStep", 16)
	viper.SetDefault("Analysis.SampleCount", 3)
	viper.SetDefault("Analysis.SampleDelay", 200*time.Millisecond)
	viper.SetDefault("Analysis.SettleTimeout", 30*time.Second)

	viper.SetDefault("Statistics", StatisticsConfig{
		Enabled: false,
		Host:    "127.0.0.1",
		Port:    9000,
	})
	viper.SetDefault("Statistics.Host", "127.0.0.1")
	viper.SetDefault("Statistics.Port", 9000)

	viper.SetDefault("Api", ApiConfig{
		Enabled:          false,
		Host:             "127.0.0.1",
		Port:             9001,
		MaxStreamClients: 10,
	})
	viper.SetDefault("Api.Host", "127.0.0.1")
	viper.SetDefault("Api.Port", 9001)
	viper.SetDefault("Api.MaxStreamClients", 10)

	viper.SetDefault("Profiling", ProfilingConfig{
		Enabled: false,
		Host:    "127.0.0.1",
		Port:    6060,
	})
	viper.SetDefault("Profiling.Host", "127.0.0.1")
	viper.SetDefault("Profiling.Port", 6060)

	// set default of the removed value to 0 to detect unset value
	viper.SetDefault("ControllerAdjustmentTickRate", 0*time.Millisecond)
	viper.SetDefault("FanController.AdjustmentTickRate", 200*time.Millisecond)
	viper.SetDefault("FanController.PwmSetDelay", 5*time.Millisecond)
	viper.SetDefault("FanController.SensorWaitTimeout", 60*time.Second)

	viper.SetDefault("CmdUser", DefaultCmdUser)

	viper.SetDefault("sensors", []SensorConfig{})
	viper.SetDefault("fans", []FanConfig{})
}

// DetectAndReadConfigFile detects the path of the first existing config file and reads it.
// The returned error is a ConfigError.
func DetectAndReadConfigFile() (string, error) {
	err := ReadInConfig()
	if err != nil {
		if isConfigFileMissing(err) {
			return "", fmt.Errorf("error reading config file: %w. %s", err, missingConfigFileHint(err))
		}
		return "", fmt.Errorf("error reading config file: %w", err)
	}
	return GetFilePath(), nil
}

// missingConfigFileHint tells the user how to create the missing config file: the one given with --config, or
// /etc/fan2go/fan2go.yaml if none was found in the search paths
func missingConfigFileHint(err error) string {
	path := "/etc/fan2go/fan2go.yaml"
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		path = pathErr.Path
	}
	return "Create the config file " + path + " for your hardware (`fan2go detect` lists fans and sensors). " +
		"The packages contain an example at /usr/share/doc/fan2go/fan2go.yaml.example (.deb, .rpm) or " +
		"/usr/share/fan2go/fan2go.yaml (AUR), " +
		"see also https://markusressel.github.io/fan2go/getting-started/first-steps/"
}

// isConfigFileMissing reports whether err means that no config file was found (searched paths) or that the given
// config file doesn't exist
func isConfigFileMissing(err error) bool {
	var notFound viper.ConfigFileNotFoundError
	return errors.As(err, &notFound) || errors.Is(err, fs.ErrNotExist)
}

// LoadAndValidateConfigFile detects, reads, decodes and validates the config file, and sets CurrentConfig to it.
// It returns the path of the config file. The returned error is a ConfigError.
func LoadAndValidateConfigFile() (string, error) {
	configPath, err := DetectAndReadConfigFile()
	if err != nil {
		return "", err
	}
	ui.Info("Using configuration file at: %s", configPath)
	CurrentConfig, err = LoadConfig()
	if err != nil {
		return configPath, fmt.Errorf("configuration parsing failed: %w", err)
	}
	err = ValidateConfig(&CurrentConfig, configPath)
	if err != nil {
		return configPath, fmt.Errorf("configuration validation failed: %w", err)
	}
	return configPath, nil
}

// ReadInConfig reads and parses the config file. The returned error is a ConfigError.
func ReadInConfig() error {
	return NewConfigError(viper.ReadInConfig())
}

// UnvalidatedDbPath returns the dbPath of the config file read by ReadInConfig, or the default if the file couldn't
// be read or parsed or doesn't set a valid one. Unlike CurrentConfig.DbPath, it is available if the config can't
// be loaded or is invalid.
func UnvalidatedDbPath() string {
	if path, ok := viper.Get("dbpath").(string); ok && path != "" {
		return path
	}
	return defaultDbPath
}

// DefaultDbPath returns the default of dbPath.
func DefaultDbPath() string {
	return defaultDbPath
}

// GetFilePath this is only populated _after_ ReadInConfig()
func GetFilePath() string {
	return viper.ConfigFileUsed()
}

// LoadConfig decodes the config file read by ReadInConfig, with the default values applied.
// The returned error is a ConfigError.
func LoadConfig() (Configuration, error) {
	cfg, err := loadConfig()
	return cfg, NewConfigError(err)
}

func loadConfig() (Configuration, error) {
	// load default configuration values
	cfg := Configuration{}
	if err := defaults.Set(&cfg); err != nil {
		return cfg, err
	}

	var md mapstructure.Metadata
	err := viper.Unmarshal(
		&cfg,
		viper.DecodeHook(
			mapstructure.ComposeDecodeHookFunc(
				pwmMapPointsHookFunc(),
				pidControlAlgorithmDefaultsHookFunc(),
				DefaultTrueBoolHookFunc(),
				unitDurationHookFunc(),
				removedMillisecondsDurationHookFunc(),
				secondsOrDurationHookFunc(),
				durationMillisecondsHookFunc(),
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
				mapstructure.TextUnmarshallerHookFunc(),
			),
		),
		func(dc *mapstructure.DecoderConfig) {
			dc.Metadata = &md
		},
	)
	if err != nil {
		return cfg, translateDecodeError(err, reflect.TypeOf(cfg))
	}

	WarnUnknownKeys(&cfg, md.Unused, viper.Get)

	// apply default values again to set any nested struct defaults that were
	// created after the initial parsing pass
	if err = defaults.Set(&cfg); err != nil {
		return cfg, err
	}

	if err = applyTransformations(&cfg); err != nil {
		return cfg, err
	}

	return cfg, nil
}

// apply transformations between different formats available to configure fan curves
func applyTransformations(cfg *Configuration) error {
	// convert steps in linear curves from strings (with plain numbers or percent values) to floats between 0 and 255
	for i, curve := range cfg.Curves {
		if curve.Linear != nil && len(curve.Linear.InSteps) > 0 {
			if err := transformCurveSteps(&curve.ID, &curve.Linear.Steps, &curve.Linear.InSteps); err != nil {
				return err
			}
			cfg.Curves[i] = curve
		}
		if curve.Staircase != nil {
			if len(curve.Staircase.InSteps) > 0 {
				if err := transformCurveSteps(&curve.ID, &curve.Staircase.Steps, &curve.Staircase.InSteps); err != nil {
					return err
				}
				cfg.Curves[i] = curve
			} else {
				return fmt.Errorf("missing steps in curve %s", curve.ID)
			}
		}
	}
	return nil
}

func transformCurveSteps(ID *string, Steps *map[int]float64, InSteps *map[int]string) error {
	*Steps = make(map[int]float64)

	for temp, origstr := range *InSteps {
		str := strings.TrimSpace(origstr)
		l := len(str)
		isPercent := false
		if l > 1 && str[l-1] == '%' {
			isPercent = true
			str = str[:l-1] // cut off '%' because ParseFloat() wouldn't like it
		}
		speed, err := strconv.ParseFloat(str, 64)
		// ParseFloat accepts "NaN" and "Inf", which the range checks below don't catch (NaN compares false)
		if err == nil && (math.IsNaN(speed) || math.IsInf(speed, 0)) {
			err = fmt.Errorf("not a finite number")
		}
		if err != nil {
			return fmt.Errorf("invalid curve step value '%s' in %s - must be either just a number or a number followed by '%%'", origstr, *ID)
		}

		if isPercent {
			if speed < 0 || speed > 100 {
				return fmt.Errorf("invalid curve step value '%s' (=> %f) in %s - must be between 0%% and 100%%", origstr, speed, *ID)
			}
			// convert 0-100% into [0..255]
			if speed < 1 {
				// less than 1% always turns into 0
				speed = 0
			} else {
				// 1% turns into 1, 100% turns into 255
				// => convert 1..100% to 1..255
				// => 0..99 to 0..254 and then add 1
				speed = (speed-1)*(254.0/99.0) + 1
			}
		} else if speed < 0 || speed > 255 {
			return fmt.Errorf("invalid curve step value '%s' (=> %f) in %s - must be between 0 and 255", origstr, speed, *ID)
		}
		(*Steps)[temp] = speed
	}

	return nil
}

// UnmarshalText handles string shorthand forms for PwmMapConfig: "autodetect" and "identity".
func (c *PwmMapConfig) UnmarshalText(text []byte) error {
	switch string(text) {
	case "autodetect":
		*c = PwmMapConfig{Autodetect: &PwmMapAutodetectConfig{}}
	case "identity":
		*c = PwmMapConfig{Identity: &PwmMapIdentityConfig{}}
	default:
		return fmt.Errorf("unknown pwmMap value %q (expected: autodetect, identity, or a map with linear/values key)", string(text))
	}
	return nil
}

// UnmarshalText handles string shorthands for OnExitConfig: "restore" and "none".
func (c *OnExitConfig) UnmarshalText(text []byte) error {
	switch strings.ToLower(string(text)) {
	case "restore":
		*c = OnExitConfig{Restore: &OnExitRestoreConfig{}}
	case "none":
		*c = OnExitConfig{None: &OnExitNoneConfig{}}
	default:
		return fmt.Errorf("unknown onExit value %q (expected: restore, none, or a map with mode/speed keys)", string(text))
	}
	return nil
}

// UnmarshalText handles string shorthand forms for SetPwmToGetPwmMapConfig: "autodetect" and "identity".
func (c *SetPwmToGetPwmMapConfig) UnmarshalText(text []byte) error {
	switch string(text) {
	case "autodetect":
		*c = SetPwmToGetPwmMapConfig{Autodetect: &SetPwmToGetPwmMapAutodetectConfig{}}
	case "identity":
		*c = SetPwmToGetPwmMapConfig{Identity: &SetPwmToGetPwmMapIdentityConfig{}}
	default:
		return fmt.Errorf("unknown setPwmToGetPwmMap value %q (expected: autodetect, identity, or a map with linear/values key)", string(text))
	}
	return nil
}

// UnmarshalText is a custom unmarshaler for ControlAlgorithmConfig to handle string enum values
func (s *ControlAlgorithmConfig) UnmarshalText(text []byte) error {
	controlAlgorithm := string(text)

	// check if the value matches one of the enum values
	switch controlAlgorithm {
	case string(Pid):
		// default configuration for PID control algorithm
		pid := DefaultPidControlAlgorithmConfig()
		*s = ControlAlgorithmConfig{
			Pid: &pid,
		}
	case string(Direct):
		// default configuration for Direct control algorithm: a pass-through (all options off)
		*s = ControlAlgorithmConfig{
			Direct: &DirectControlAlgorithmConfig{},
		}
	default:
		// if the value is not one of the enum values, try to unmarshal into a ControlAlgorithmConfig struct
		config := ControlAlgorithmConfig{}
		err := json.Unmarshal(text, &config)
		if err != nil {
			return fmt.Errorf("invalid control algorithm config: %s", controlAlgorithm)
		} else {
			*s = config
		}
	}

	return nil
}
