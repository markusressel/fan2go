package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/markusressel/fan2go/internal/ui"
)

func CreateWebserver() *echo.Echo {
	webserver := echo.New()
	webserver.HTTPErrorHandler = errorHandler(echo.ProblemDetailsHTTPErrorHandler(false))

	// Root level middleware
	webserver.Pre(middleware.AddTrailingSlash())

	//webserver.Use(middleware.Logger())
	webserver.Use(middleware.Secure())

	//webserver.Use(middleware.Logger())
	webserver.Use(middleware.Recover())

	return webserver
}

// errorHandler answers every error, the API's own (e.g. an unknown id) and echo's (unknown path, method not
// allowed), as an RFC 9457 problem detail (application/problem+json: type, title, status, detail). The detail of an
// internal error isn't sent to the client, but logged.
func errorHandler(problemDetails echo.HTTPErrorHandler) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		if echo.StatusCode(err) == 0 {
			ui.Error("REST API: %s %s: %v", c.Request().Method, c.Request().URL.Path, err)
		}
		problemDetails(c, err)
	}
}

// newProblem returns an error that the error handler answers with the given status and detail.
func newProblem(status int, detail string) error {
	return &echo.ProblemError{Status: status, Title: http.StatusText(status), Detail: detail}
}
