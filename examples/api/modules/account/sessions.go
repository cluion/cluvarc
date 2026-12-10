package account

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/web"
)

// device is a signed-in session in the user's list of devices; Current marks the one making the request.
type device struct {
	auth.Session
	Current bool `json:"current"`
}

func (m *Module) devices(ctx context.Context, _ struct{}) ([]device, error) {
	u, _ := auth.UserFrom(ctx)
	list, err := m.sessions.List(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	current, _ := auth.SessionID(ctx)
	devices := make([]device, len(list))
	for i, s := range list {
		devices[i] = device{Session: s, Current: s.ID == current}
	}
	return devices, nil
}

type deviceRequest struct {
	ID string `path:"id"`
}

// signOut signs one device out; the device making the request signs out as with DELETE /session, which also removes its cookie.
func (m *Module) signOut(ctx context.Context, in deviceRequest) (struct{}, error) {
	if current, _ := auth.SessionID(ctx); in.ID == current {
		return struct{}{}, m.sessions.Logout(ctx)
	}
	u, _ := auth.UserFrom(ctx)
	err := m.sessions.Revoke(ctx, u.ID, in.ID)
	if errors.Is(err, sql.ErrNoRows) {
		// Another user's session looks the same as a missing one.
		return struct{}{}, web.NewError(http.StatusNotFound, "session not found")
	}
	return struct{}{}, err
}

// signOutOthers signs out every device but the one making the request.
func (m *Module) signOutOthers(ctx context.Context, _ struct{}) (struct{}, error) {
	return struct{}{}, m.sessions.RevokeOthers(ctx)
}
