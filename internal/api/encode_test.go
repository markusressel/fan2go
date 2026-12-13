package api

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/markusressel/fan2go/internal/warnings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jsonPretty encodes value like echo's Context.JSONPretty (the encoding of the REST API before allItemsJson).
func jsonPretty(t *testing.T, value any) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", indentationChar)
	require.NoError(t, encoder.Encode(value))
	return buf.Bytes()
}

type encodeTestItem struct {
	Name   string            `json:"name"`
	Values map[string]any    `json:"values"`
	List   []int             `json:"list"`
	Empty  map[string]string `json:"empty"`
}

// allItemsJson and itemJson write the same bytes as JSONPretty of the items with their warnings.
func TestAllItemsJson_SameBytesAsJsonPretty(t *testing.T) {
	store := warnings.NewStore()
	store.Set(warnings.KindFan, "b<&>", warnings.CodeFlatRpmCurve, "flat <script> & \"quoted\" ü")

	for name, items := range map[string]map[string]any{
		"empty": {},
		"items": {
			"b<&>": encodeTestItem{Name: "<b> & ü  ", Values: map[string]any{"z": 1.5, "a": []string{}}, List: []int{1, 2}},
			"a":    encodeTestItem{},
			"ä":    struct{}{},
			"A":    map[string]any{"nested": map[string]any{"deep": []any{map[string]any{}}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			expected := map[string]json.RawMessage{}
			for id, item := range items {
				data, err := withWarnings(item, store, warnings.KindFan, id)
				require.NoError(t, err)
				expected[id] = data

				single, err := itemJson(item, store, warnings.KindFan, id)
				require.NoError(t, err)
				assert.Equal(t, string(jsonPretty(t, data)), string(single))
			}

			actual, err := allItemsJson(items, store, warnings.KindFan)
			require.NoError(t, err)
			assert.Equal(t, string(jsonPretty(t, expected)), string(actual))
		})
	}
}
