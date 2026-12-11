package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/warnings"
)

func registerWarningEndpoints(rest *echo.Echo, reg *registry.Registry) {
	group := rest.Group("/warnings")

	group.GET("/", func(c *echo.Context) error {
		return getWarnings(c, reg)
	})
}

// returns all current warnings of fans, sensors and curves, each with the kind and id of its item
func getWarnings(c *echo.Context, reg *registry.Registry) error {
	return c.JSONPretty(http.StatusOK, reg.Warnings().All(), indentationChar)
}

// withWarnings returns the JSON object of the given item with an additional "warnings" field that holds the
// current warnings of the item (an empty list if there are none).
func withWarnings(item any, store *warnings.Store, kind warnings.Kind, id string) (json.RawMessage, error) {
	var result bytes.Buffer
	if err := appendWithWarnings(&result, item, store, kind, id); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}

// appendWithWarnings writes the compact JSON object of withWarnings to buf.
func appendWithWarnings(buf *bytes.Buffer, item any, store *warnings.Store, kind warnings.Kind, id string) error {
	itemJson, err := json.Marshal(item)
	if err != nil {
		return err
	}
	warningsJson, err := json.Marshal(store.For(kind, id))
	if err != nil {
		return err
	}
	if len(itemJson) < 2 || itemJson[0] != '{' || itemJson[len(itemJson)-1] != '}' {
		return fmt.Errorf("%s %s: JSON is not an object", kind, id)
	}

	buf.Write(itemJson[:len(itemJson)-1])
	if len(bytes.TrimSpace(itemJson[1:len(itemJson)-1])) > 0 {
		buf.WriteByte(',')
	}
	buf.WriteString(`"warnings":`)
	buf.Write(warningsJson)
	buf.WriteByte('}')
	return nil
}

// itemJson returns the response body of GET /<kind>/<id>/: the JSON object of the item with its warnings (see
// withWarnings), indented like echo's JSONPretty, with a trailing newline.
func itemJson(item any, store *warnings.Store, kind warnings.Kind, id string) ([]byte, error) {
	var compact bytes.Buffer
	if err := appendWithWarnings(&compact, item, store, kind, id); err != nil {
		return nil, err
	}
	var result bytes.Buffer
	result.Grow(compact.Len() * 2)
	if err := json.Indent(&result, compact.Bytes(), "", indentationChar); err != nil {
		return nil, err
	}
	result.WriteByte('\n')
	return result.Bytes(), nil
}

// allItemsJson returns the response body of the list endpoints (GET /<kind>/): a JSON object of the items by id,
// each with its warnings (see withWarnings), indented like echo's JSONPretty, with a trailing newline.
//
// It produces the same bytes as JSONPretty of map[id]withWarnings(item), but encodes each item only once: the
// items are indented right into the response, instead of being parsed and encoded again by JSONPretty.
func allItemsJson[T any](items map[string]T, store *warnings.Store, kind warnings.Kind) ([]byte, error) {
	if len(items) == 0 {
		return []byte("{}\n"), nil
	}
	ids := make([]string, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	// encoding/json sorts map keys by their (UTF-8) bytes, like slices.Sort on strings
	slices.Sort(ids)

	var result, compact bytes.Buffer
	result.Grow(2048 * len(items))
	result.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			result.WriteByte(',')
		}
		result.WriteString("\n" + indentationChar)
		key, err := json.Marshal(id)
		if err != nil {
			return nil, err
		}
		result.Write(key)
		result.WriteString(": ")

		compact.Reset()
		if err := appendWithWarnings(&compact, items[id], store, kind, id); err != nil {
			return nil, err
		}
		if err := json.Indent(&result, compact.Bytes(), indentationChar, indentationChar); err != nil {
			return nil, err
		}
	}
	result.WriteString("\n}\n")
	return result.Bytes(), nil
}
