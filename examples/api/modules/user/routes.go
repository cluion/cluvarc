package user

import (
	"context"
	"errors"
	"net/http"

	"go.cluion.com/cluvarc/validation"
	"go.cluion.com/cluvarc/web"
)

// Routes registers the user endpoints; bootstrap decides the prefix.
func (m *Module) Routes(r *web.Router) {
	web.Post(r, "", m.store, web.Status(http.StatusCreated))
	web.Get(r, "/{id}", m.show)
}

type createRequest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in createRequest) Validate() error {
	return validation.Check(
		validation.Field("name", in.Name, validation.Required, validation.MaxLen(100)),
		validation.Field("email", in.Email, validation.Required, validation.Email),
	)
}

type showRequest struct {
	ID int64 `path:"id"`
}

func (m *Module) store(ctx context.Context, in createRequest) (User, error) {
	return m.Create(ctx, in.Name, in.Email)
}

func (m *Module) show(ctx context.Context, in showRequest) (User, error) {
	u, err := m.Find(ctx, in.ID)
	if errors.Is(err, ErrNotFound) {
		return User{}, web.NewError(http.StatusNotFound, "user not found")
	}
	return u, err
}
