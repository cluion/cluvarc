package user

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

const defaultPageSize = 20

// Routes registers the user endpoints; bootstrap decides the prefix.
// Anyone may register, and signed-in users can list each other's names.
// Only the owner may see or change an account, and deleting it needs a session rather than an API token.
func (m *Module) Routes(r *web.Router) {
	r.Group("", func(r *web.Router) {
		// Registering hashes a password and creates an account, so limit it per address.
		r.Use(web.RateLimit(10, time.Hour, web.ClientIP))
		web.Post(r, "", m.store, web.Status(http.StatusCreated))
	})
	r.Group("", func(r *web.Router) {
		r.Use(auth.Required)
		web.Get(r, "", m.index)
		web.Get(r, "/{id}", m.show)
		web.Put(r, "/{id}", m.update)
	})
	r.Group("", func(r *web.Router) {
		r.Use(auth.SessionRequired)
		web.Delete(r, "/{id}", m.destroy, web.Status(http.StatusNoContent))
	})
}

// self is the policy for an account's details: only its owner may see or change them.
func self(_ context.Context, actor auth.User, id int64) error {
	if actor.ID != strconv.FormatInt(id, 10) {
		return auth.ErrForbidden
	}
	return nil
}

type createRequest struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (in createRequest) Validate() error {
	return validation.Check(append(userFields(in.Name, in.Email),
		validation.Field("password", in.Password, validation.MinLen(8), validation.MaxLen(256)))...)
}

type updateRequest struct {
	ID    int64  `path:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (in updateRequest) Validate() error { return validation.Check(userFields(in.Name, in.Email)...) }

func userFields(name, email string) []*validation.FieldError {
	return []*validation.FieldError{
		validation.Field("name", name, validation.Required, validation.MaxLen(100)),
		validation.Field("email", email, validation.Required, validation.MaxLen(255), validation.Email),
	}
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
	u, err := m.Create(ctx, in.Name, in.Email, in.Password)
	return u, httpError(err)
}

// profile is what users see of each other; the email stays private.
type profile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (m *Module) index(ctx context.Context, in listRequest) ([]profile, error) {
	limit := in.Limit
	if limit == 0 {
		limit = defaultPageSize
	}
	users, err := m.List(ctx, limit, in.Offset)
	profiles := make([]profile, len(users))
	for i, u := range users {
		profiles[i] = profile{ID: u.ID, Name: u.Name}
	}
	return profiles, err
}

func (m *Module) show(ctx context.Context, in idRequest) (User, error) {
	if err := auth.Authorize(ctx, self, in.ID); err != nil {
		return User{}, err
	}
	u, err := m.Find(ctx, in.ID)
	return u, httpError(err)
}

func (m *Module) update(ctx context.Context, in updateRequest) (User, error) {
	if err := auth.Authorize(ctx, self, in.ID); err != nil {
		return User{}, err
	}
	u, err := m.Update(ctx, User{ID: in.ID, Name: in.Name, Email: in.Email})
	return u, httpError(err)
}

func (m *Module) destroy(ctx context.Context, in idRequest) (struct{}, error) {
	if err := auth.Authorize(ctx, self, in.ID); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, httpError(m.Delete(ctx, in.ID))
}

// httpError turns ErrNotFound into a 404 and ErrEmailTaken into a field error, and leaves other errors to the framework.
func httpError(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return web.NewError(http.StatusNotFound, "user not found")
	case errors.Is(err, ErrEmailTaken):
		return validation.Errors{{Field: "email", Message: "is already registered"}}
	}
	return err
}
