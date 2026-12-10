// Package app is the initial application module: it serves the health check, keeps the operation log and watches the queue.
package app

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/examples/api/modules/user/usercontract"
	"github.com/cluion/cluvarc/queue"
	"github.com/cluion/cluvarc/web"
)

// Module is the initial application module.
type Module struct {
	db  *database.DB
	log *slog.Logger
}

// New creates the initial application module.
func New(db *database.DB, log *slog.Logger) *Module { return &Module{db: db, log: log} }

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

// UserCreated records new users in the operation log.
func (m *Module) UserCreated(ctx context.Context, e usercontract.Created) error {
	m.log.InfoContext(ctx, "user created", "user_id", e.UserID)
	return nil
}

// ReportFailedJobs warns about the latest job that failed for good, so that someone looks into it and retries it.
func (m *Module) ReportFailedJobs(ctx context.Context) error {
	failed, err := queue.Failed(ctx, m.db, 1)
	if err != nil || len(failed) == 0 {
		return err
	}
	f := failed[0]
	m.log.WarnContext(ctx, "queue has failed jobs", "latest_id", f.ID, "job", f.Job, "error", f.Error)
	return nil
}
