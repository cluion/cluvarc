// Command goravel answers the scenario with Goravel on its Gin driver and a form request for validation.
// It registers only the providers the scenario needs, instead of the full list of the Goravel skeleton.
package main

import (
	"errors"
	nethttp "net/http"
	"os"
	"strconv"
	"sync"

	"github.com/goravel/framework/contracts/foundation"
	contractshttp "github.com/goravel/framework/contracts/http"
	contractsroute "github.com/goravel/framework/contracts/route"
	frameworkfoundation "github.com/goravel/framework/foundation"
	"github.com/goravel/framework/http"
	"github.com/goravel/framework/log"
	"github.com/goravel/framework/route"
	"github.com/goravel/framework/validation"
	"github.com/goravel/gin"
	ginfacades "github.com/goravel/gin/facades"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

type createUser struct {
	Name  string `form:"name" json:"name"`
	Email string `form:"email" json:"email"`
}

func (*createUser) Authorize(contractshttp.Context) error { return nil }

func (*createUser) Rules(contractshttp.Context) map[string]any {
	return map[string]any{"name": "required", "email": "required|email"}
}

func show(ctx contractshttp.Context) contractshttp.Response {
	id, err := strconv.ParseInt(ctx.Request().Route("id"), 10, 64)
	if err != nil {
		return ctx.Response().Json(nethttp.StatusBadRequest, contractshttp.Json{"error": "invalid id"})
	}
	return ctx.Response().Json(nethttp.StatusOK, scenario.User{ID: id, Name: "Ada", Email: "ada@example.com"})
}

func create(ctx contractshttp.Context) contractshttp.Response {
	var in createUser
	errs, err := ctx.Request().ValidateRequest(&in)
	if err != nil || errs != nil {
		return ctx.Response().Json(nethttp.StatusUnprocessableEntity, contractshttp.Json{"error": "invalid"})
	}
	return ctx.Response().Json(nethttp.StatusCreated, scenario.User{ID: 1, Name: in.Name, Email: in.Email})
}

// handler builds the application once, as Goravel keeps it in a package variable.
var handler = sync.OnceValues(func() (nethttp.Handler, error) {
	// Goravel exits outside tests without a 32-character APP_KEY; the scenario encrypts nothing, so a fixed value will do.
	if err := os.Setenv("APP_KEY", "benchmarkbenchmarkbenchmarkbench"); err != nil {
		return nil, err
	}
	app := frameworkfoundation.Setup().
		WithConfig(func() {
			cfg := frameworkfoundation.App.MakeConfig()
			cfg.Add("app", map[string]any{"name": "bench", "env": "production", "debug": false, "timezone": "UTC", "locale": "en", "fallback_locale": "en"})
			cfg.Add("http", map[string]any{
				"default": "gin",
				"drivers": map[string]any{"gin": map[string]any{
					"body_limit":   4096,
					"header_limit": 4096,
					"route":        func() (contractsroute.Route, error) { return ginfacades.Route("gin"), nil },
				}},
				"request_timeout": 3,
			})
		}).
		WithProviders(func() []foundation.ServiceProvider {
			return []foundation.ServiceProvider{&log.ServiceProvider{}, &http.ServiceProvider{}, &validation.ServiceProvider{}, &route.ServiceProvider{}, &gin.ServiceProvider{}}
		}).
		WithRouting(func() {
			r := frameworkfoundation.App.MakeRoute()
			r.Prefix("api").Get("/users/{id}", show)
			r.Prefix("api").Post("/users", create)
		}).
		Create()
	h, ok := app.MakeRoute().(nethttp.Handler)
	if !ok {
		return nil, errors.New("goravel route is not an http.Handler")
	}
	return h, nil
})
