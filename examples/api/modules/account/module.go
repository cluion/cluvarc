// Package account signs users in and out with sessions, lists and signs out their devices, and manages their API tokens.
package account

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/auth"
	"github.com/cluion/cluvarc/validation"
	"github.com/cluion/cluvarc/web"
)

// tokenLifetime is how long an API token stays valid.
const tokenLifetime = 90 * 24 * time.Hour

// Credentials checks an email and password; bootstrap passes in the user module.
type Credentials interface {
	Authenticate(ctx context.Context, email, password string) (id int64, ok bool, err error)
}

// Module is the account module.
type Module struct {
	users    Credentials
	sessions *auth.Sessions
	tokens   *auth.Tokens
	throttle *auth.Throttle
}

// New creates the account module.
func New(users Credentials, sessions *auth.Sessions, tokens *auth.Tokens, throttle *auth.Throttle) *Module {
	return &Module{users: users, sessions: sessions, tokens: tokens, throttle: throttle}
}

func (m *Module) ID() cluvarc.ModuleID { return "account" }

// errInvalidCredentials does not say whether the email or the password was wrong.
var errInvalidCredentials = web.NewError(http.StatusUnauthorized, "invalid email or password")

// Routes registers /session for signing in and out, /sessions for the signed-in devices, and /tokens for API tokens.
// Devices and tokens are managed only with a session, so a leaked token cannot sign the user out or create more tokens.
func (m *Module) Routes(r *web.Router) {
	r.Group("", func(r *web.Router) {
		// Each attempt costs a password hash, so slow down guessing from one address.
		r.Use(web.RateLimit(10, time.Minute, web.ClientIP))
		web.Post(r, "/session", m.login, web.Status(http.StatusNoContent))
	})
	web.Delete(r, "/session", m.logout, web.Status(http.StatusNoContent))
	r.Group("/sessions", func(r *web.Router) {
		r.Use(auth.SessionRequired)
		web.Get(r, "", m.devices)
		web.Delete(r, "/others", m.signOutOthers, web.Status(http.StatusNoContent))
		web.Delete(r, "/{id}", m.signOut, web.Status(http.StatusNoContent))
	})
	r.Group("/tokens", func(r *web.Router) {
		r.Use(auth.SessionRequired)
		web.Post(r, "", m.issue, web.Status(http.StatusCreated))
		web.Get(r, "", m.list)
		web.Delete(r, "/{id}", m.revoke, web.Status(http.StatusNoContent))
	})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (in loginRequest) Validate() error {
	return validation.Check(
		validation.Field("email", in.Email, validation.Required, validation.MaxLen(255)),
		validation.Field("password", in.Password, validation.Required, validation.MaxLen(256)),
	)
}

func (m *Module) login(ctx context.Context, in loginRequest) (struct{}, error) {
	var id int64
	// Guesses at one account count however many addresses they come from.
	ok, err := m.throttle.Attempt(ctx, in.Email, func() (ok bool, err error) {
		id, ok, err = m.users.Authenticate(ctx, in.Email, in.Password)
		return ok, err
	})
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, errInvalidCredentials
	}
	return struct{}{}, m.sessions.Login(ctx, strconv.FormatInt(id, 10))
}

func (m *Module) logout(ctx context.Context, _ struct{}) (struct{}, error) {
	return struct{}{}, m.sessions.Logout(ctx)
}

type issueRequest struct {
	Name string `json:"name"`
}

func (in issueRequest) Validate() error {
	return validation.Check(validation.Field("name", in.Name, validation.Required, validation.MaxLen(100)))
}

// issued is the only response that contains the token's plaintext.
type issued struct {
	auth.Token
	Plaintext string `json:"token"`
}

func (m *Module) issue(ctx context.Context, in issueRequest) (issued, error) {
	u, _ := auth.UserFrom(ctx)
	tok, plain, err := m.tokens.Issue(ctx, u.ID, in.Name, tokenLifetime)
	return issued{Token: tok, Plaintext: plain}, err
}

func (m *Module) list(ctx context.Context, _ struct{}) ([]auth.Token, error) {
	u, _ := auth.UserFrom(ctx)
	return m.tokens.List(ctx, u.ID)
}

type revokeRequest struct {
	ID int64 `path:"id"`
}

func (m *Module) revoke(ctx context.Context, in revokeRequest) (struct{}, error) {
	u, _ := auth.UserFrom(ctx)
	err := m.tokens.Revoke(ctx, u.ID, in.ID)
	if errors.Is(err, sql.ErrNoRows) {
		// Another user's token looks the same as a missing one.
		return struct{}{}, web.NewError(http.StatusNotFound, "token not found")
	}
	return struct{}{}, err
}
