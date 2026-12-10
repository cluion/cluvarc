// Command nethttp answers the scenario with the standard library only.
// It does by hand what a Cluvarc typed handler does: content type check, size limit, strict decoding and validation.
package main

import (
	json "encoding/json/v2"
	"net/http"
	"net/mail"
	"strconv"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

type createUser struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func handler() (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, scenario.User{ID: id, Name: "Ada", Email: "ada@example.com"})
	})
	mux.HandleFunc("POST /api/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var in createUser
		body := http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.UnmarshalRead(body, &in, json.RejectUnknownMembers(true)); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if in.Name == "" || in.Email == "" {
			http.Error(w, "invalid", http.StatusUnprocessableEntity)
			return
		}
		if addr, err := mail.ParseAddress(in.Email); err != nil || addr.Address != in.Email {
			http.Error(w, "invalid", http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, http.StatusCreated, scenario.User{ID: 1, Name: in.Name, Email: in.Email})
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
