package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/fans"
	"github.com/markusressel/fan2go/internal/live"
	"github.com/markusressel/fan2go/internal/registry"
	"github.com/markusressel/fan2go/internal/warnings"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// fanJson is a fan in the REST API: the same fields for every fan type, the fields of the push API (apiv1.Fan, so
// both always agree) plus the known hardware quirks entry applied to the fan.
type fanJson struct {
	apiv1.Fan
	// Quirks is the entry of the known hardware quirks registry that applies to the fan, null if none
	Quirks *quirksJson `json:"quirks"`
}

// quirksJson identifies a known hardware quirks entry.
type quirksJson struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

func newFanJson(fan fans.Fan, reg *registry.Registry) (fanJson, error) {
	fanController, _ := reg.GetFanController(fan.GetId())
	data, err := live.FanData(fan, fanController)
	if err != nil {
		return fanJson{}, err
	}
	result := fanJson{Fan: data}
	if entry := fans.KnownQuirksOf(fan); entry != nil {
		result.Quirks = &quirksJson{ID: entry.ID, Version: entry.Version}
	}
	return result, nil
}

func registerFanEndpoints(rest *echo.Echo, reg *registry.Registry) {
	group := rest.Group("/fan")

	group.GET("/", func(c *echo.Context) error {
		return getFans(c, reg)
	})
	group.GET("/:"+urlParamId+"/", func(c *echo.Context) error {
		return getFan(c, reg)
	})
}

// returns a list of all currently configured fans
func getFans(c *echo.Context, reg *registry.Registry) error {
	allFans := reg.Fans()
	items := make(map[string]fanJson, len(allFans))
	for id, fan := range allFans {
		item, err := newFanJson(fan, reg)
		if err != nil {
			return err
		}
		items[id] = item
	}
	data, err := allItemsJson(items, reg.Warnings(), warnings.KindFan)
	if err != nil {
		return err
	}
	return c.JSONBlob(http.StatusOK, data)
}

func getFan(c *echo.Context, reg *registry.Registry) error {
	id := c.Param(urlParamId)
	fan, exists := reg.GetFan(id)
	if !exists {
		return returnNotFound(c, id)
	}
	item, err := newFanJson(fan, reg)
	if err != nil {
		return err
	}
	data, err := itemJson(item, reg.Warnings(), warnings.KindFan, id)
	if err != nil {
		return err
	}
	return c.JSONBlob(http.StatusOK, data)
}
