package fans

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/markusressel/fan2go/internal/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportedFields returns "Name type `tag`" of all exported fields of the given struct type, in order.
func exportedFields(t reflect.Type) []string {
	var result []string
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.IsExported() {
			result = append(result, field.Name+" "+field.Type.String()+" `"+string(field.Tag)+"`")
		}
	}
	return result
}

// The MarshalJSON methods serialize a snapshot type, which must have the same exported fields
// (names, types, json tags, order) as the fan type, so the REST API output doesn't change.
func TestFans_JsonSnapshotTypesMatchFanTypes(t *testing.T) {
	// the snapshot of a hwmon fan also has the (unexported) known hardware quirks entry of the fan
	hwMonFanFields := append(exportedFields(reflect.TypeOf(HwMonFan{})), "Quirks *fans.knownQuirksJson `json:\"quirks,omitempty\"`")
	assert.Equal(t, hwMonFanFields, exportedFields(reflect.TypeOf(hwMonFanJson{})))
	assert.Equal(t, exportedFields(reflect.TypeOf(FileFan{})), exportedFields(reflect.TypeOf(fileFanJson{})))
	assert.Equal(t, exportedFields(reflect.TypeOf(CmdFan{})), exportedFields(reflect.TypeOf(cmdFanJson{})))
}

// LastReadings returns the values that the REST API shows as pwm, rpm and rpmMovingAvg, nil (null) if unknown.
func TestFans_LastReadingsMatchJson(t *testing.T) {
	for name, fan := range map[string]Fan{
		"hwmon": &HwMonFan{Config: configuration.FanConfig{ID: "a", HwMon: &configuration.HwMonFanConfig{}}, Pwm: intPtr(10), Rpm: intPtr(20), RpmMovingAvg: floatPtr(30.5)},
		"file":  &FileFan{Config: configuration.FanConfig{ID: "b", File: &configuration.FileFanConfig{}}, Pwm: intPtr(11), Rpm: intPtr(21), RpmMovingAvg: floatPtr(31.5)},
		"cmd":   &CmdFan{Config: configuration.FanConfig{ID: "c", Cmd: &configuration.CmdFanConfig{}}, Pwm: intPtr(12), Rpm: intPtr(22)},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(fan)
			require.NoError(t, err)
			var fromJson struct {
				Pwm          *int     `json:"pwm"`
				Rpm          *int     `json:"rpm"`
				RpmMovingAvg *float64 `json:"rpmMovingAvg"`
			}
			require.NoError(t, json.Unmarshal(data, &fromJson))
			assert.Equal(t, LastReadings{Pwm: fromJson.Pwm, Rpm: fromJson.Rpm, RpmMovingAvg: fromJson.RpmMovingAvg}, LastReadingsOf(fan))
		})
	}
}
