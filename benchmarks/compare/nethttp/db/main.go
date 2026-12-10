// Command db answers the database scenario with the standard library and database/sql.
package main

import (
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"net/mail"
	"strconv"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
	"github.com/cluion/cluvarc/benchmarks/compare/scenario/sqldb"
)

type createUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func main() { scenario.Serve(handler) }

func handler() (http.Handler, error) {
	db, err := sqldb.Open()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/db/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		var u scenario.User
		err = db.QueryRowContext(r.Context(), "SELECT id, name, email FROM bench_users WHERE id = $1", id).Scan(&u.ID, &u.Name, &u.Email)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "not found", http.StatusNotFound)
		case err != nil:
			http.Error(w, "internal error", http.StatusInternalServerError)
		default:
			writeJSON(w, http.StatusOK, u)
		}
	})
	mux.HandleFunc("POST /api/db/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var in createUser
		if err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), &in, json.RejectUnknownMembers(true)); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if addr, err := mail.ParseAddress(in.Email); in.Name == "" || err != nil || addr.Address != in.Email {
			http.Error(w, "invalid", http.StatusUnprocessableEntity)
			return
		}
		u := scenario.User{Name: in.Name, Email: in.Email}
		if err := db.QueryRowContext(r.Context(), "INSERT INTO bench_users (name, email) VALUES ($1, $2) RETURNING id", u.Name, u.Email).Scan(&u.ID); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, u)
	})
	return mux, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	out, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}
