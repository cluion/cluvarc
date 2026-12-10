// Command laravel answers the scenario with Laravel Go API routes and its validation rules.
package main

import (
	"log/slog"
	"net/http"
	"strconv"

	laravel "go.laravel.com"
	"go.laravel.com/config"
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
	return web.JSON(scenario.User{ID: id, Name: "Ada", Email: "ada@example.com"})
}

func create(r *web.Request) *web.Response {
	in, err := r.Validate[createUser]()
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(scenario.User{ID: 1, Name: in.Name, Email: in.Email}).WithStatus(http.StatusCreated)
}

// handler runs in production mode with the default API middleware, and discards request logs as the others do.
func handler() (http.Handler, error) {
	return laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_ENV":           "production",
			"APP_DEBUG":         "false",
			"APP_URL":           "http://127.0.0.1:8080",
			"OTEL_SDK_DISABLED": "true",
		}),
		Routes: laravel.Routes{
			API: func(route *routing.Router, _ *config.Config) {
				route.Get("/users/{id}", show)
				route.Post("/users", create)
			},
		},
		Logger: slog.New(slog.DiscardHandler),
	})
}
