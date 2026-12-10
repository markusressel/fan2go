package api

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/markusressel/fan2go/internal/live"
	"github.com/markusressel/fan2go/internal/registry"
)

const (
	urlParamId      = "id"
	indentationChar = "  "
)

type (
	Result struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
)

// CreateRestService returns the REST API server for the given registry. hub serves the event stream of the push API
// (apiv1.StreamPath); without it (nil), the server has no event stream.
func CreateRestService(reg *registry.Registry, hub *live.Hub) *echo.Echo {
	echoRest := CreateWebserver()

	echoRest.GET("/alive/", isAlive)

	// Authentication
	// Group level middleware
	registerFanEndpoints(echoRest, reg)
	registerSensorEndpoints(echoRest, reg)
	registerCurveEndpoints(echoRest, reg)
	registerControllerEndpoints(echoRest, reg)
	registerWarningEndpoints(echoRest, reg)
	if hub != nil {
		registerStreamEndpoint(echoRest, hub)
	}

	return echoRest
}

// returns an empty "ok" answer
func isAlive(c *echo.Context) error {
	return c.NoContent(http.StatusOK)
}

// return a "not found" message
func returnNotFound(c *echo.Context, id string) (err error) {
	return c.JSONPretty(http.StatusNotFound, &Result{
		Name:    "Not found",
		Message: "No item with id '" + id + "' found",
	}, indentationChar)
}
