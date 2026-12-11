package configuration

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/markusressel/fan2go/internal/ui"
)

// Optional is a generic container for optional configuration values.
type Optional[T any] struct {
	// Value holds the actual as unmarshalled.
	Value T
	// Present indicates if the value was present in the configuration.
	Present bool
	// RuntimeOverride indicates if the value was overridden at runtime.
	RuntimeOverride bool
}

// Get returns the value if present or overridden, otherwise it returns the provided defaultValue.
func (o *Optional[T]) Get() T {
	return o.Value
}

// SetOverride sets the value and marks it as overridden at runtime.
func (o *Optional[T]) SetOverride(value T) {
	o.RuntimeOverride = true
	o.Value = value
}

// DefaultTrueBool is a boolean type that defaults to true if not present and not overridden.
type DefaultTrueBool struct {
	Optional[bool]
}

// Get returns the boolean value, defaulting to true if not present and not overridden.
func (b *DefaultTrueBool) Get() bool {
	if !b.Present && !b.RuntimeOverride {
		return true
	}
	return b.Value
}

// MarshalJSON writes the effective value (see Get) as a plain bool, so the REST API shows
// e.g. `"enabled": true` for an unset option instead of the internal Value/Present/RuntimeOverride fields.
func (b DefaultTrueBool) MarshalJSON() ([]byte, error) {
	return json.Marshal(b.Get())
}

// pwmMapPointsHookFunc returns a mapstructure decode hook that handles:
//  1. Key-type conversion for PwmMapLinearConfig and PwmMapValuesConfig
//     (interface{} keys from YAML → int).
//  2. The removed bare-map format for PwmMapConfig: a numeric-keyed map with no
//     "linear"/"values"/"autodetect"/"identity" string keys is rejected with the
//     "values" block that replaces it (see removedBarePwmMapError).
func pwmMapPointsHookFunc() mapstructure.DecodeHookFuncType {
	linearType := reflect.TypeOf(PwmMapLinearConfig{})
	valuesType := reflect.TypeOf(PwmMapValuesConfig{})
	pwmMapType := reflect.TypeOf(PwmMapConfig{})
	setPwmLinearType := reflect.TypeOf(SetPwmToGetPwmMapLinearConfig{})
	setPwmValuesType := reflect.TypeOf(SetPwmToGetPwmMapValuesConfig{})
	controlModeValueType := reflect.TypeOf(ControlModeValue(""))

	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{},
	) (interface{}, error) {
		// ControlModeValue: allow integer YAML values (e.g. active: 1) to decode as string
		if t == controlModeValueType {
			switch v := data.(type) {
			case int:
				return ControlModeValue(strconv.Itoa(v)), nil
			case string:
				return ControlModeValue(v), nil
			}
		}

		// 3a — key-type conversion for the named map types
		if t == linearType || t == valuesType {
			pts, err := parsePwmIntMap(data)
			if err != nil {
				return nil, err
			}
			if t == linearType {
				cfg := PwmMapLinearConfig(pts)
				return cfg, nil
			}
			cfg := PwmMapValuesConfig(pts)
			return cfg, nil
		}

		if t == setPwmLinearType || t == setPwmValuesType {
			pts, err := parsePwmIntMap(data)
			if err != nil {
				return nil, err
			}
			if t == setPwmLinearType {
				cfg := SetPwmToGetPwmMapLinearConfig(pts)
				return cfg, nil
			}
			cfg := SetPwmToGetPwmMapValuesConfig(pts)
			return cfg, nil
		}

		// 3b — the removed bare-map format of PwmMapConfig
		if t == pwmMapType && isBarePwmMap(data) {
			return nil, removedBarePwmMapError(data)
		}

		return data, nil
	}
}

// removedBarePwmMapError returns the error for a pwmMap in the bare-map form (e.g. pwmMap: {0: 0, 255: 255}),
// which was removed in 1.0.0. It was read like the values form, so the error shows its points under values.
func removedBarePwmMapError(data interface{}) error {
	const message = "pwmMap without linear or values (e.g. pwmMap: {0: 0, 255: 255}) was removed in 1.0.0, " +
		"put the points under values (step interpolation, like before)"
	points, err := parsePwmIntMap(data)
	if err != nil {
		return fmt.Errorf("%s: %w", message, err)
	}
	keys := slices.Sorted(maps.Keys(points))
	var block strings.Builder
	block.WriteString("    pwmMap:\n      values:")
	for _, key := range keys {
		fmt.Fprintf(&block, "\n        %d: %d", key, points[key])
	}
	return fmt.Errorf("%s:\n%s", message, block.String())
}

// isBarePwmMap returns true when data is a map whose keys are all numeric
// (no "linear", "values", "autodetect", or "identity" string keys).
func isBarePwmMap(data interface{}) bool {
	modeKeys := map[string]bool{"linear": true, "values": true, "autodetect": true, "identity": true}
	switch v := data.(type) {
	case map[string]interface{}:
		for k := range v {
			if modeKeys[k] {
				return false
			}
		}
		return len(v) > 0
	case map[interface{}]interface{}:
		for k := range v {
			if ks, ok := k.(string); ok && modeKeys[ks] {
				return false
			}
		}
		return len(v) > 0
	}
	return false
}

// parsePwmIntMap converts various map types (from YAML decoding) into map[int]int.
func parsePwmIntMap(data interface{}) (map[int]int, error) {
	result := make(map[int]int)
	switch v := data.(type) {
	case map[interface{}]interface{}:
		for k, val := range v {
			key, err := anyToInt(k)
			if err != nil {
				return nil, fmt.Errorf("invalid key %v: %w", k, err)
			}
			value, err := anyToInt(val)
			if err != nil {
				return nil, fmt.Errorf("invalid value %v: %w", val, err)
			}
			result[key] = value
		}
	case map[string]interface{}:
		for k, val := range v {
			key, err := anyToInt(k)
			if err != nil {
				return nil, fmt.Errorf("invalid key %q: %w", k, err)
			}
			value, err := anyToInt(val)
			if err != nil {
				return nil, fmt.Errorf("invalid value %v: %w", val, err)
			}
			result[key] = value
		}
	case map[int]int:
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported point map type %T", data)
	}
	return result, nil
}

// anyToInt converts numeric and string values to int.
func anyToInt(v interface{}) (int, error) {
	switch val := v.(type) {
	case int:
		return val, nil
	case int64:
		return int(val), nil
	case float64:
		return int(val), nil
	case string:
		n, err := strconv.Atoi(val)
		if err != nil {
			return 0, fmt.Errorf("cannot parse %q as int: %w", val, err)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("cannot convert %T to int", v)
	}
}

// durationMillisecondsHookFunc allows numeric duration values in configuration.
// Integer and float values are interpreted as milliseconds for backwards compatibility
// with configs that use plain numbers (e.g. 200 => 200ms). A string that is a plain number
// (e.g. "200" from an environment variable) is read the same way, so an environment variable
// means the same as the number in the config file.
func durationMillisecondsHookFunc() mapstructure.DecodeHookFuncType {
	durationType := reflect.TypeOf(time.Duration(0))

	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{},
	) (interface{}, error) {
		if t != durationType {
			return data, nil
		}

		switch v := data.(type) {
		case string:
			number, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				// e.g. "200ms", left to StringToTimeDurationHookFunc
				return data, nil
			}
			return millisecondsToDuration(number)
		}

		// only the plain types: a time.Duration (e.g. a default) is already a duration
		switch v := data.(type) {
		case int:
			return intMillisecondsToDuration(int64(v))
		case int8:
			return intMillisecondsToDuration(int64(v))
		case int16:
			return intMillisecondsToDuration(int64(v))
		case int32:
			return intMillisecondsToDuration(int64(v))
		case int64:
			return intMillisecondsToDuration(v)
		case uint:
			return uintMillisecondsToDuration(uint64(v))
		case uint8:
			return uintMillisecondsToDuration(uint64(v))
		case uint16:
			return uintMillisecondsToDuration(uint64(v))
		case uint32:
			return uintMillisecondsToDuration(uint64(v))
		case uint64:
			return uintMillisecondsToDuration(v)
		case float32:
			return millisecondsToDuration(float64(v))
		case float64:
			return millisecondsToDuration(v)
		default:
			return data, nil
		}
	}
}

// intMillisecondsToDuration converts a plain number of milliseconds to a duration, see millisecondsToDuration
func intMillisecondsToDuration(ms int64) (time.Duration, error) {
	if ms > maxDurationMilliseconds || ms < -maxDurationMilliseconds {
		return 0, fmt.Errorf("%d milliseconds is out of range for a duration", ms)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// uintMillisecondsToDuration converts a plain number of milliseconds to a duration, see millisecondsToDuration
func uintMillisecondsToDuration(ms uint64) (time.Duration, error) {
	if ms > uint64(maxDurationMilliseconds) {
		return 0, fmt.Errorf("%d milliseconds is out of range for a duration", ms)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// maxDurationMilliseconds is the largest number of milliseconds a time.Duration can hold
const maxDurationMilliseconds = math.MaxInt64 / int64(time.Millisecond)

// millisecondsToDuration converts a plain number of milliseconds to a duration. It rejects NaN, infinity and numbers
// that don't fit into a time.Duration: converting those to an integer isn't defined in Go and gives different
// results on different CPUs (e.g. the largest duration on arm64, which would pass validation).
func millisecondsToDuration(ms float64) (time.Duration, error) {
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		return 0, fmt.Errorf("%v is not a duration", ms)
	}
	// float64(math.MaxInt64) is 2^63, which doesn't fit either
	if nanoseconds := ms * float64(time.Millisecond); math.Abs(nanoseconds) >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("%v milliseconds is out of range for a duration", ms)
	}
	return time.Duration(ms * float64(time.Millisecond)), nil
}

// SecondsOrDuration is a duration that is configured either as a plain number of seconds
// (e.g. `2`, `0.5`, or `"2"` from the command line) or as a Go duration string (e.g. `"500ms"`, `"2s"`).
// Unlike plain time.Duration fields, where durationMillisecondsHookFunc reads a plain number as
// milliseconds, a plain number means seconds here. This keeps fields that used to be an integer
// number of seconds (fanResponseDelay) backwards compatible. New keys use UnitDuration instead.
type SecondsOrDuration time.Duration

// Duration returns the value as a time.Duration.
func (d SecondsOrDuration) Duration() time.Duration {
	return time.Duration(d)
}

func (d SecondsOrDuration) String() string {
	return time.Duration(d).String()
}

// secondsOrDurationHookFunc decodes numbers (seconds) and strings (a plain number of seconds
// or a Go duration) into a SecondsOrDuration.
func secondsOrDurationHookFunc() mapstructure.DecodeHookFuncType {
	targetType := reflect.TypeOf(SecondsOrDuration(0))

	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{},
	) (interface{}, error) {
		if t != targetType {
			return data, nil
		}

		switch v := data.(type) {
		case SecondsOrDuration:
			return v, nil
		case time.Duration:
			return SecondsOrDuration(v), nil
		case string:
			if seconds, err := strconv.ParseFloat(v, 64); err == nil {
				return secondsToDuration(seconds)
			}
			parsed, err := time.ParseDuration(v)
			if err != nil {
				return nil, fmt.Errorf("cannot parse %q as a number of seconds or a duration (e.g. \"500ms\"): %w", v, err)
			}
			return SecondsOrDuration(parsed), nil
		}

		value := reflect.ValueOf(data)
		switch value.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return secondsToDuration(float64(value.Int()))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return secondsToDuration(float64(value.Uint()))
		case reflect.Float32, reflect.Float64:
			return secondsToDuration(value.Float())
		default:
			return data, nil
		}
	}
}

// UnitDuration is a duration that must be configured with a unit (e.g. `"10s"`, `"500ms"`). A plain number
// other than 0 is rejected, because older keys read it differently: as milliseconds (time.Duration) or as
// seconds (SecondsOrDuration). Use it for all new duration keys. Accepting plain numbers later is possible
// without breaking configs, the other way around it isn't.
type UnitDuration time.Duration

// Duration returns the value as a time.Duration.
func (d UnitDuration) Duration() time.Duration {
	return time.Duration(d)
}

func (d UnitDuration) String() string {
	return time.Duration(d).String()
}

// unitDurationHookFunc decodes Go duration strings into a UnitDuration and rejects plain numbers
// (except 0, which needs no unit) and all other values, e.g. bools.
func unitDurationHookFunc() mapstructure.DecodeHookFuncType {
	targetType := reflect.TypeOf(UnitDuration(0))

	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{},
	) (interface{}, error) {
		if t != targetType {
			return data, nil
		}

		switch v := data.(type) {
		case UnitDuration:
			return v, nil
		case time.Duration:
			return UnitDuration(v), nil
		case string:
			if number, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return plainNumberToUnitDuration(number)
			}
			parsed, err := time.ParseDuration(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("cannot parse %q as a duration, use a unit, e.g. 10s or 500ms: %w", v, err)
			}
			return UnitDuration(parsed), nil
		}

		value := reflect.ValueOf(data)
		switch value.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return plainNumberToUnitDuration(float64(value.Int()))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return plainNumberToUnitDuration(float64(value.Uint()))
		case reflect.Float32, reflect.Float64:
			return plainNumberToUnitDuration(value.Float())
		case reflect.Invalid:
			// no value, left to the decoder
			return data, nil
		default:
			// e.g. a bool, which the weakly typed decoder would turn into 1ns
			return nil, fmt.Errorf("%v (%T) is not a duration, use a unit, e.g. 10s or 500ms", data, data)
		}
	}
}

// plainNumberToUnitDuration accepts 0 and rejects every other plain number.
func plainNumberToUnitDuration(number float64) (UnitDuration, error) {
	if number == 0 {
		return 0, nil
	}
	return 0, fmt.Errorf("plain number %v has no unit, use a unit, e.g. 10s or 500ms", number)
}

// maxSeconds is the first number of seconds that doesn't fit into a time.Duration (2^63 ns).
var maxSeconds = float64(math.MaxInt64) / float64(time.Second)

func secondsToDuration(seconds float64) (SecondsOrDuration, error) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || math.Abs(seconds) >= maxSeconds {
		return 0, fmt.Errorf("%v is not a valid number of seconds", seconds)
	}
	return SecondsOrDuration(time.Duration(seconds * float64(time.Second))), nil
}

// DefaultTrueBoolHookFunc returns a mapstructure decode hook function for DefaultTrueBool.
func DefaultTrueBoolHookFunc() mapstructure.DecodeHookFuncType {
	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{}) (interface{}, error) {

		// Only target our specific named type
		if t != reflect.TypeOf(DefaultTrueBool{}) {
			return data, nil
		}

		var val bool
		switch v := data.(type) {
		case bool:
			val = v
		case string:
			parsed, err := strconv.ParseBool(v)
			if err != nil {
				return data, nil
			}
			val = parsed
		default:
			return data, nil
		}

		// Return the specific type with the inner Optional initialized
		return DefaultTrueBool{
			Optional: Optional[bool]{
				Value:   val,
				Present: true,
			},
		}, nil
	}
}

// CurveUnits is a difference of curve values (e.g. a deadband), or a rate of curve values per second.
// It is configured as a plain number of curve units (the curve value range is [0..255]),
// or as a percentage of that range (e.g. "10%"), which is converted linearly: 1% is 2.55.
// Unlike the absolute values of curve steps, where 1% is 1 (the minimum speed), a percentage
// of a difference or rate has no offset.
type CurveUnits float64

// curveUnitsPerPercent converts a percentage of the curve value range into curve units
const curveUnitsPerPercent = 255.0 / 100.0

// Value returns the value in curve units.
func (c CurveUnits) Value() float64 {
	return float64(c)
}

// UnmarshalText parses a plain number (curve units) or a percentage ("10%").
func (c *CurveUnits) UnmarshalText(text []byte) error {
	value, err := parseCurveUnits(string(text))
	if err != nil {
		return err
	}
	*c = value
	return nil
}

// UnmarshalJSON accepts a number (curve units) or a string (see UnmarshalText).
func (c *CurveUnits) UnmarshalJSON(data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	switch v := value.(type) {
	case float64:
		*c = CurveUnits(v)
		return nil
	case string:
		return c.UnmarshalText([]byte(v))
	default:
		return fmt.Errorf("cannot parse %s as a number or a percentage (e.g. \"10%%\")", string(data))
	}
}

func parseCurveUnits(text string) (CurveUnits, error) {
	str := strings.TrimSpace(text)
	percent := strings.HasSuffix(str, "%")
	number := strings.TrimSpace(strings.TrimSuffix(str, "%"))
	value, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("cannot parse %q as a number or a percentage (e.g. \"10%%\")", text)
	}
	if percent {
		value *= curveUnitsPerPercent
	}
	return CurveUnits(value), nil
}

// pidControlAlgorithmDefaultsHookFunc fills each gain that is omitted in the object form of
// controlAlgorithm.pid with its default (see DefaultPidControlAlgorithmConfig), instead of 0. The names of the
// filled gains end up in PidControlAlgorithmConfig.DefaultedGains (through the internal key
// defaultedGainsKey), so validation can tell users when a filled default makes their config fail.
func pidControlAlgorithmDefaultsHookFunc() mapstructure.DecodeHookFuncType {
	pidType := reflect.TypeOf(PidControlAlgorithmConfig{})
	return func(f reflect.Type, t reflect.Type, data interface{}) (interface{}, error) {
		// only for the struct itself: for a *PidControlAlgorithmConfig, mapstructure runs the hooks again for
		// the struct it points to, which would see the filled gains as present
		if t != pidType {
			return data, nil
		}
		gains, ok := data.(map[string]interface{})
		if !ok {
			return data, nil
		}
		defaults := DefaultPidControlAlgorithmConfig()
		result := map[string]interface{}{
			"p": defaults.P,
			"i": defaults.I,
			"d": defaults.D,
		}
		present := map[string]bool{}
		for key, value := range gains {
			lower := strings.ToLower(key)
			if lower == defaultedGainsKey {
				// internal, not a config key
				ui.Warning("Unknown configuration key in controlAlgorithm.pid: %s (ignored)", key)
				continue
			}
			if _, isGain := result[lower]; isGain {
				// mapstructure matches keys case-insensitively, keep a single key per gain
				key = lower
				present[lower] = true
			}
			result[key] = value
		}
		var defaulted []string
		for _, gain := range []string{"p", "i", "d"} {
			if !present[gain] {
				defaulted = append(defaulted, gain)
			}
		}
		result[defaultedGainsKey] = defaulted
		return result, nil
	}
}
