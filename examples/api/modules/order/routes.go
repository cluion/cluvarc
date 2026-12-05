package order

import (
	"context"
	"errors"
	"net/http"

	"go.cluion.com/cluvarc/validation"
	"go.cluion.com/cluvarc/web"
)

// Routes registers the order endpoints; bootstrap decides the prefix.
func (m *Module) Routes(r *web.Router) {
	web.Post(r, "", m.place, web.Status(http.StatusCreated))
}

type placeRequest struct {
	UserID int64 `json:"user_id"`
}

func (in placeRequest) Validate() error {
	return validation.Check(validation.Field("user_id", in.UserID, validation.Required))
}

func (m *Module) place(ctx context.Context, in placeRequest) (Order, error) {
	o, err := m.Place(ctx, in.UserID)
	if errors.Is(err, ErrUnknownUser) {
		// A missing user is invalid input, so it gets the same 422 shape as other field errors.
		return Order{}, validation.Errors{{Field: "user_id", Message: "does not exist"}}
	}
	return o, err
}
