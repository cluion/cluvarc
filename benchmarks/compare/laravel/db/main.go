// Command db answers the database scenario with Laravel Go API routes, validation and its query builder on its PostgreSQL driver.
package main

import (
	"log/slog"
	"net/http"
	"os"
	"strconv"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/postgres"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

type createUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (f *createUser) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required),
		rule.Field(&f.Email, rule.Required, rule.Email),
	)
}

func show(r *web.Request) *web.Response {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return web.JSON(map[string]string{"error": "invalid id"}).WithStatus(http.StatusBadRequest)
	}
	u, err := db.Table(scenario.Table).Find[scenario.User](r, id)
	if db.IsNotFound(err) {
		return web.JSON(map[string]string{"error": "not found"}).WithStatus(http.StatusNotFound)
	}
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(u)
}

func create(r *web.Request) *web.Response {
	in, err := r.Validate[createUser]()
	if err != nil {
		return web.Fail(err)
	}
	id, err := db.Table(scenario.Table).InsertGetID(r, db.Values{"name": in.Name, "email": in.Email})
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(scenario.User{ID: id, Name: in.Name, Email: in.Email}).WithStatus(http.StatusCreated)
}

func main() { scenario.Serve(handler) }

// handler runs in production mode with the default API middleware and the same pool size as the other apps.
func handler() (http.Handler, error) {
	return laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_ENV":            "production",
			"APP_DEBUG":          "false",
			"APP_URL":            "http://127.0.0.1:8080",
			"OTEL_SDK_DISABLED":  "true",
			"DATABASE_URL":       os.Getenv("DATABASE_URL"),
			"DB_MAX_CONNECTIONS": "10",
		}),
		Drivers: []db.Driver{postgres.Driver},
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Get("/db/users/{id}", show)
				route.Post("/db/users", create)
			},
		},
		Logger: slog.New(slog.DiscardHandler),
	})
}
