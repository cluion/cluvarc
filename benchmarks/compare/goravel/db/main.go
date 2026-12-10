// Command db answers the database scenario with Goravel on its Gin driver, a form request for validation and its ORM on the PostgreSQL driver.
package main

import (
	"errors"
	nethttp "net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/goravel/framework/contracts/database/driver"
	"github.com/goravel/framework/contracts/foundation"
	contractshttp "github.com/goravel/framework/contracts/http"
	contractsroute "github.com/goravel/framework/contracts/route"
	"github.com/goravel/framework/database"
	goravelerrors "github.com/goravel/framework/errors"
	frameworkfoundation "github.com/goravel/framework/foundation"
	"github.com/goravel/framework/http"
	"github.com/goravel/framework/log"
	"github.com/goravel/framework/route"
	"github.com/goravel/framework/validation"
	"github.com/goravel/gin"
	ginfacades "github.com/goravel/gin/facades"
	"github.com/goravel/postgres"
	postgresfacades "github.com/goravel/postgres/facades"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

// User is the ORM model of the scenario's table.
type User struct {
	ID    int64  `gorm:"column:id;primaryKey" json:"id"`
	Name  string `gorm:"column:name" json:"name"`
	Email string `gorm:"column:email" json:"email"`
}

func (User) TableName() string { return scenario.Table }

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
	var u User
	err = frameworkfoundation.App.MakeOrm().WithContext(ctx).Query().FindOrFail(&u, id)
	if errors.Is(err, goravelerrors.OrmRecordNotFound) {
		return ctx.Response().Json(nethttp.StatusNotFound, contractshttp.Json{"error": "not found"})
	}
	if err != nil {
		return ctx.Response().Json(nethttp.StatusInternalServerError, contractshttp.Json{"error": "internal error"})
	}
	return ctx.Response().Json(nethttp.StatusOK, u)
}

func create(ctx contractshttp.Context) contractshttp.Response {
	var in createUser
	errs, err := ctx.Request().ValidateRequest(&in)
	if err != nil || errs != nil {
		return ctx.Response().Json(nethttp.StatusUnprocessableEntity, contractshttp.Json{"error": "invalid"})
	}
	u := User{Name: in.Name, Email: in.Email}
	if err := frameworkfoundation.App.MakeOrm().WithContext(ctx).Query().Create(&u); err != nil {
		return ctx.Response().Json(nethttp.StatusInternalServerError, contractshttp.Json{"error": "internal error"})
	}
	return ctx.Response().Json(nethttp.StatusCreated, u)
}

func main() { scenario.Serve(handler) }

// handler builds the application with the providers the scenario needs and the same pool size as the other apps.
func handler() (nethttp.Handler, error) {
	// Goravel exits outside tests without a 32-character APP_KEY; the scenario encrypts nothing, so a fixed value will do.
	if err := os.Setenv("APP_KEY", "benchmarkbenchmarkbenchmarkbench"); err != nil {
		return nil, err
	}
	dsn, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || dsn.Host == "" {
		return nil, errors.New("DATABASE_URL must be a postgres:// URL")
	}
	password, _ := dsn.User.Password()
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
			cfg.Add("database", map[string]any{
				"default": "postgres",
				"connections": map[string]any{"postgres": map[string]any{
					"host":     dsn.Hostname(),
					"port":     dsn.Port(),
					"database": dsn.Path[1:],
					"username": dsn.User.Username(),
					"password": password,
					"sslmode":  "disable",
					"singular": false,
					"prefix":   "",
					"schema":   "public",
					"via":      func() (driver.Driver, error) { return postgresfacades.Postgres("postgres") },
				}},
				"pool":           map[string]any{"max_idle_conns": 10, "max_open_conns": 10, "conn_max_idletime": 3600, "conn_max_lifetime": 3600},
				"slow_threshold": 200,
			})
		}).
		WithProviders(func() []foundation.ServiceProvider {
			return []foundation.ServiceProvider{&log.ServiceProvider{}, &database.ServiceProvider{}, &postgres.ServiceProvider{}, &http.ServiceProvider{}, &validation.ServiceProvider{}, &route.ServiceProvider{}, &gin.ServiceProvider{}}
		}).
		WithRouting(func() {
			r := frameworkfoundation.App.MakeRoute()
			r.Prefix("api/db").Get("/users/{id}", show)
			r.Prefix("api/db").Post("/users", create)
		}).
		Create()
	h, ok := app.MakeRoute().(nethttp.Handler)
	if !ok {
		return nil, errors.New("goravel route is not an http.Handler")
	}
	return h, nil
}
