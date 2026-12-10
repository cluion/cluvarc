// Command cluvarc answers the scenario with Cluvarc typed handlers.
package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

type showUser struct {
	ID int64 `path:"id"`
}

type createUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in createUser) Validate() error {
	return validation.Check(
		validation.Field("name", in.Name, validation.Required),
		validation.Field("email", in.Email, validation.Required, validation.Email),
	)
}

func handler() (http.Handler, error) {
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	r.Group("/api", func(r *web.Router) {
		web.Get(r, "/users/{id}", func(_ context.Context, in showUser) (scenario.User, error) {
			return scenario.User{ID: in.ID, Name: "Ada", Email: "ada@example.com"}, nil
		})
		web.Post(r, "/users", func(_ context.Context, in createUser) (scenario.User, error) {
			return scenario.User{ID: 1, Name: in.Name, Email: in.Email}, nil
		}, web.Status(http.StatusCreated))
	})
	return r.Handler()
}
