// Command db answers the database scenario with Cluvarc typed handlers and a typed table.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
	"github.com/cluion/cluvarc/benchmarks/compare/scenario/sqldb"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

type user struct {
	ID    int64  `db:"id,pk" json:"id"`
	Name  string `db:"name" json:"name"`
	Email string `db:"email" json:"email"`
}

var users = database.MustTable[user](scenario.Table)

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

func main() { scenario.Serve(handler) }

func handler() (http.Handler, error) {
	sqlDB, err := sqldb.Open()
	if err != nil {
		return nil, err
	}
	db := database.New(sqlDB, database.Postgres)
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	r.Group("/api/db", func(r *web.Router) {
		web.Get(r, "/users/{id}", func(ctx context.Context, in showUser) (user, error) {
			u, err := users.Find(ctx, db, in.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return u, web.NewError(http.StatusNotFound, "user not found")
			}
			return u, err
		})
		web.Post(r, "/users", func(ctx context.Context, in createUser) (user, error) {
			u := user{Name: in.Name, Email: in.Email}
			err := users.Insert(ctx, db, &u)
			return u, err
		}, web.Status(http.StatusCreated))
	})
	return r.Handler()
}
