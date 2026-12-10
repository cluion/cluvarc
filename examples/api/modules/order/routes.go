package order

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/web"
)

// Routes registers the order endpoints; bootstrap decides the prefix. Orders are placed for the signed-in user.
func (m *Module) Routes(r *web.Router) {
	r.Use(auth.Required)
	web.Post(r, "", m.place, web.Status(http.StatusCreated))
}

func (m *Module) place(ctx context.Context, _ struct{}) (Order, error) {
	u, _ := auth.UserFrom(ctx)
	id, err := strconv.ParseInt(u.ID, 10, 64)
	if err != nil {
		return Order{}, fmt.Errorf("order: user ID %q is not a number: %w", u.ID, err)
	}
	o, err := m.Place(ctx, id)
	if errors.Is(err, ErrUnknownUser) {
		// The account was deleted after this request was authenticated.
		return Order{}, auth.ErrUnauthenticated
	}
	return o, err
}
