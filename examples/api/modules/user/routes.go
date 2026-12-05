package user

import (
	"context"
	"errors"
	"net/http"

	"go.cluion.com/cluvarc/validation"
	"go.cluion.com/cluvarc/web"
)

const defaultPageSize = 20

// Routes registers the user endpoints; bootstrap decides the prefix.
func (m *Module) Routes(r *web.Router) {
	web.Post(r, "", m.store, web.Status(http.StatusCreated))
	web.Get(r, "", m.index)
	web.Get(r, "/{id}", m.show)
	web.Put(r, "/{id}", m.update)
	web.Delete(r, "/{id}", m.destroy, web.Status(http.StatusNoContent))
}

type createRequest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in createRequest) Validate() error { return validateUser(in.Name, in.Email) }

type updateRequest struct {
	ID    int64  `path:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in updateRequest) Validate() error { return validateUser(in.Name, in.Email) }

func validateUser(name, email string) error {
	return validation.Check(
		validation.Field("name", name, validation.Required, validation.MaxLen(100)),
		validation.Field("email", email, validation.Required, validation.MaxLen(255), validation.Email),
	)
}

type listRequest struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

func (in listRequest) Validate() error {
	return validation.Check(
		validation.Field("limit", in.Limit, validation.Min(0), validation.Max(100)),
		validation.Field("offset", in.Offset, validation.Min(0)),
	)
}

type idRequest struct {
	ID int64 `path:"id"`
}

func (m *Module) store(ctx context.Context, in createRequest) (User, error) {
	return m.Create(ctx, in.Name, in.Email)
}

func (m *Module) index(ctx context.Context, in listRequest) ([]User, error) {
	limit := in.Limit
	if limit == 0 {
		limit = defaultPageSize
	}
	return m.List(ctx, limit, in.Offset)
}

func (m *Module) show(ctx context.Context, in idRequest) (User, error) {
	u, err := m.Find(ctx, in.ID)
	return u, httpError(err)
}

func (m *Module) update(ctx context.Context, in updateRequest) (User, error) {
	u := User{ID: in.ID, Name: in.Name, Email: in.Email}
	return u, httpError(m.Update(ctx, u))
}

func (m *Module) destroy(ctx context.Context, in idRequest) (struct{}, error) {
	return struct{}{}, httpError(m.Delete(ctx, in.ID))
}

// httpError turns ErrNotFound into a 404 and leaves other errors to the framework.
func httpError(err error) error {
	if errors.Is(err, ErrNotFound) {
		return web.NewError(http.StatusNotFound, "user not found")
	}
	return err
}
