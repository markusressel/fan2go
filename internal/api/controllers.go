package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/markusressel/fan2go/internal/controller/status"
	"github.com/markusressel/fan2go/internal/live"
	"github.com/markusressel/fan2go/internal/registry"
	apiv1 "github.com/markusressel/fan2go/pkg/api/v1"
)

// controllerJson is the state of a fan controller in the REST API: the id of its fan and the fields of the push API.
type controllerJson struct {
	ID string `json:"id"`
	apiv1.ControllerState
}

func newControllerJson(s status.Status) controllerJson {
	return controllerJson{ID: s.FanId, ControllerState: live.ControllerState(s)}
}

func registerControllerEndpoints(rest *echo.Echo, reg *registry.Registry) {
	group := rest.Group("/controller")

	group.GET("/", func(c *echo.Context) error {
		return getControllers(c, reg)
	})
	group.GET("/:"+urlParamId+"/", func(c *echo.Context) error {
		return getController(c, reg)
	})
}

// returns the state of all fan controllers, by the id of the fan they control
func getControllers(c *echo.Context, reg *registry.Registry) error {
	data := map[string]controllerJson{}
	for fanId, fanController := range reg.SnapshotFanControllers() {
		data[fanId] = newControllerJson(fanController.GetStatus())
	}
	return c.JSONPretty(http.StatusOK, data, indentationChar)
}

// returns the state of the controller of the fan with the given id
func getController(c *echo.Context, reg *registry.Registry) error {
	id := c.Param(urlParamId)
	fanController, exists := reg.GetFanController(id)
	if !exists {
		return returnNotFound(c, id)
	}
	return c.JSONPretty(http.StatusOK, newControllerJson(fanController.GetStatus()), indentationChar)
}
