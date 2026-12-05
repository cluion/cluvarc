// Package app is the initial application module; here it serves the health check.
package app

import (
	"net/http"

	"go.cluion.com/cluvarc"
	"go.cluion.com/cluvarc/web"
)

// Module is the initial application module.
type Module struct{}

// New creates the initial application module.
func New() *Module { return &Module{} }

func (m *Module) ID() cluvarc.ModuleID { return "app" }

// Routes registers the health check.
func (m *Module) Routes(r *web.Router) {
	r.Get("/health", m.health)
}

type healthResponse struct {
	Status string `json:"status"`
}

// health is a native handler: it writes the response itself.
func (m *Module) health(w http.ResponseWriter, _ *http.Request) error {
	return web.JSON(w, http.StatusOK, healthResponse{Status: "ok"})
}
