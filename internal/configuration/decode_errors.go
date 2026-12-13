package configuration

import (
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-viper/mapstructure/v2"
)

// configDecodeError is an error of decoding the config, with one line per problem that names the config key (e.g.
// "fans[0].kickStart.duration") instead of the Go field (e.g. "Fans[0].KickStart.Duration") like mapstructure does.
type configDecodeError struct {
	lines []string
	err   error
}

func (e *configDecodeError) Error() string {
	if len(e.lines) == 1 {
		return e.lines[0]
	}
	return strings.Join(e.lines, "\n")
}

func (e *configDecodeError) Unwrap() error {
	return e.err
}

// translateDecodeError rewrites the field paths of the mapstructure errors in err to config keys, see
// configDecodeError. Errors without a field path are kept as they are.
func translateDecodeError(err error, root reflect.Type) error {
	if err == nil {
		return nil
	}
	var lines []string
	collectDecodeErrorLines(err, root, &lines)
	if len(lines) == 0 {
		return err
	}
	return &configDecodeError{lines: lines, err: err}
}

func collectDecodeErrorLines(err error, root reflect.Type, lines *[]string) {
	if decodeError, ok := err.(*mapstructure.DecodeError); ok {
		inner := decodeError.Unwrap()
		if _, nested := inner.(*mapstructure.DecodeError); nested || isJoined(inner) {
			collectDecodeErrorLines(inner, root, lines)
			return
		}
		*lines = append(*lines, configKeyOf(decodeError.Name(), root)+": "+inner.Error())
		return
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			collectDecodeErrorLines(child, root, lines)
		}
		return
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		// e.g. "decoding failed due to the following error(s): ..."
		collectDecodeErrorLines(wrapped, root, lines)
		return
	}
	*lines = append(*lines, err.Error())
}

func isJoined(err error) bool {
	_, ok := err.(interface{ Unwrap() []error })
	return ok
}

// pathSegment is one part of a mapstructure field path: a name with optional index suffixes ("Fans[0]").
var pathSegment = regexp.MustCompile(`^([^\[]*)((?:\[[^\]]*\])*)$`)

// configKeyOf turns a mapstructure field path (e.g. "Fans[0].KickStart.Duration") into the config key
// ("fans[0].kickStart.duration"), following the struct fields of root. A part that can't be resolved is kept as it
// is, and so is the rest of the path.
func configKeyOf(path string, root reflect.Type) string {
	if path == "" {
		return path
	}
	parts := strings.Split(path, ".")
	t := root
	for i, part := range parts {
		match := pathSegment.FindStringSubmatch(part)
		if match == nil || t == nil {
			break
		}
		t = derefType(t)
		if t.Kind() != reflect.Struct {
			break
		}
		field, ok := findDecodedField(t, match[1])
		if !ok {
			break
		}
		parts[i] = configKeyName(field) + match[2]
		t = field.Type
		for range strings.Count(match[2], "[") {
			t = derefType(t)
			if t.Kind() != reflect.Slice && t.Kind() != reflect.Array && t.Kind() != reflect.Map {
				t = nil
				break
			}
			t = t.Elem()
		}
	}
	return strings.Join(parts, ".")
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// findDecodedField finds the field of t that mapstructure calls name: its mapstructure tag, else its Go name (case
// insensitive, like mapstructure), also in squashed embedded structs.
func findDecodedField(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := strings.Split(field.Tag.Get("mapstructure"), ",")
		if field.Anonymous && slices.Contains(tag[1:], "squash") {
			if found, ok := findDecodedField(derefType(field.Type), name); ok {
				return found, true
			}
			continue
		}
		decodedName := tag[0]
		if decodedName == "" {
			decodedName = field.Name
		}
		if strings.EqualFold(decodedName, name) {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

// configKeyName is the name of a field in the config file: its yaml or json tag, else its mapstructure tag, else
// its Go name with a lower case first letter.
func configKeyName(field reflect.StructField) string {
	for _, tagName := range []string{"yaml", "json", "mapstructure"} {
		if name := strings.Split(field.Tag.Get(tagName), ",")[0]; name != "" && name != "-" {
			return name
		}
	}
	first, size := utf8.DecodeRuneInString(field.Name)
	return string(unicode.ToLower(first)) + field.Name[size:]
}
