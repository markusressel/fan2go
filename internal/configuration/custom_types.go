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

// durationMillisecondsHookFunc rejects plain numbers (other than 0) for time.Duration fields. Before 1.0.0, these
// keys read a plain number as milliseconds (e.g. 200 => 200ms); since 1.0.0 every duration needs a unit, and the error
// says what the number meant and what to write instead. A string that is a plain number (e.g. "200" from an
// environment variable) is rejected the same way. Duration strings (e.g. "200ms") are left to
// StringToTimeDurationHookFunc.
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
		case time.Duration:
			// e.g. a default, already a duration
			return v, nil
		case string:
			number, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				// e.g. "200ms", left to StringToTimeDurationHookFunc
				return data, nil
			}
			return rejectPlainNumber(number, time.Millisecond, "milliseconds")
		}

		value := reflect.ValueOf(data)
		switch value.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return rejectPlainNumber(float64(value.Int()), time.Millisecond, "milliseconds")
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return rejectPlainNumber(float64(value.Uint()), time.Millisecond, "milliseconds")
		case reflect.Float32, reflect.Float64:
			return rejectPlainNumber(value.Float(), time.Millisecond, "milliseconds")
		default:
			return data, nil
		}
	}
}

// rejectPlainNumber accepts 0 (which needs no unit) and rejects every other plain number of a duration key that
// accepted plain numbers before 1.0.0, read in oldUnit. The error says what the number meant and what to write.
func rejectPlainNumber(number float64, oldUnit time.Duration, oldUnitName string) (time.Duration, error) {
	if number == 0 {
		return 0, nil
	}
	hint := "use a unit, e.g. 10s or 500ms"
	// no concrete replacement for numbers that don't fit, or that would round to 0 (which would turn off the wait)
	if !math.IsNaN(number) && !math.IsInf(number, 0) && math.Abs(number*float64(oldUnit)) < float64(math.MaxInt64) {
		if replacement := time.Duration(number * float64(oldUnit)); replacement != 0 {
			hint = fmt.Sprintf("write %s (before fan2go 1.0.0, a plain number meant %s)", replacement, oldUnitName)
		}
	}
	return 0, fmt.Errorf("plain number %v has no unit: %s", number, hint)
}

// RemovedMillisecondsDuration is the type of removed duration keys that read a plain number as milliseconds
// (controllerAdjustmentTickRate). It still accepts plain numbers, so that the config validation can reject the key
// with its replacement in the right unit instead of failing on the missing unit first.
type RemovedMillisecondsDuration time.Duration

// Duration returns the value as a time.Duration.
func (d RemovedMillisecondsDuration) Duration() time.Duration {
	return time.Duration(d)
}

func (d RemovedMillisecondsDuration) String() string {
	return time.Duration(d).String()
}

// removedMillisecondsDurationHookFunc decodes plain numbers (milliseconds) and Go duration strings into a
// RemovedMillisecondsDuration.
func removedMillisecondsDurationHookFunc() mapstructure.DecodeHookFuncType {
	targetType := reflect.TypeOf(RemovedMillisecondsDuration(0))

	return func(
		f reflect.Type,
		t reflect.Type,
		data interface{},
	) (interface{}, error) {
		if t != targetType {
			return data, nil
		}

		if v, ok := data.(RemovedMillisecondsDuration); ok {
			return v, nil
		}
		var number float64
		value := reflect.ValueOf(data)
		switch value.Kind() {
		case reflect.String:
			text := strings.TrimSpace(value.String())
			parsed, err := strconv.ParseFloat(text, 64)
			if err != nil {
				duration, err := time.ParseDuration(text)
				if err != nil {
					return nil, fmt.Errorf("cannot parse %q as a duration: %w", text, err)
				}
				return RemovedMillisecondsDuration(duration), nil
			}
			number = parsed
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			if value.Type() == reflect.TypeOf(time.Duration(0)) {
				return RemovedMillisecondsDuration(value.Int()), nil
			}
			number = float64(value.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			number = float64(value.Uint())
		case reflect.Float32, reflect.Float64:
			number = value.Float()
		default:
			return data, nil
		}
		nanoseconds := number * float64(time.Millisecond)
		if math.IsNaN(nanoseconds) || math.Abs(nanoseconds) >= float64(math.MaxInt64) {
			return nil, fmt.Errorf("%v milliseconds is out of range for a duration", number)
		}
		return RemovedMillisecondsDuration(time.Duration(nanoseconds)), nil
	}
}

// SecondsOrDuration is the type of fanResponseDelay, which read a plain number as seconds before 1.0.0 (it used to
// be an integer number of seconds). Since 1.0.0 it needs a unit like every duration (e.g. `2s`, `500ms`); a plain
// number other than 0 is rejected with an error that says what it meant.
type SecondsOrDuration time.Duration

// Duration returns the value as a time.Duration.
func (d SecondsOrDuration) Duration() time.Duration {
	return time.Duration(d)
}

func (d SecondsOrDuration) String() string {
	return time.Duration(d).String()
}

// secondsOrDurationHookFunc decodes Go duration strings into a SecondsOrDuration and rejects plain numbers (except
// 0), see SecondsOrDuration.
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
			if number, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				d, err := rejectPlainNumber(number, time.Second, "seconds")
				return SecondsOrDuration(d), err
			}
			parsed, err := time.ParseDuration(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("cannot parse %q as a duration, use a unit, e.g. 2s or 500ms: %w", v, err)
			}
			return SecondsOrDuration(parsed), nil
		}

		var number float64
		value := reflect.ValueOf(data)
		switch value.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			number = float64(value.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			number = float64(value.Uint())
		case reflect.Float32, reflect.Float64:
			number = value.Float()
		default:
			return data, nil
		}
		d, err := rejectPlainNumber(number, time.Second, "seconds")
		return SecondsOrDuration(d), err
	}
}

// UnitDuration is a duration that must be configured with a unit (e.g. `"10s"`, `"500ms"`). A plain number
// other than 0 is rejected. It is the type of the keys that never accepted plain numbers; the older keys
// (time.Duration, SecondsOrDuration) reject them too since 1.0.0, but their errors say what the number meant before.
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

// maxCurveUnits is the curve value range that a percentage refers to: 100% is 255 curve units
const maxCurveUnits = 255.0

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
		// multiply first: 100% is exactly 255 (100 * 2.55 would be 254.99999999999997, which passes a check
		// against 255)
		value = value * maxCurveUnits / 100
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
