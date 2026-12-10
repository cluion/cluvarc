// Package auth identifies the user behind a request with sessions or API tokens, and authorizes actions with typed policies.
//
// Sessions and Tokens provide middleware that only identifies the user; Required, LoginRedirect and Authorize reject requests.
// A custom way to authenticate, such as OIDC, is middleware that calls WithUser.
package auth

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/web"
)

// ModuleID is the migration module of the session, token and sign-in attempt tables.
const ModuleID cluvarc.ModuleID = "framework.auth"

//go:embed migrations
var migrations embed.FS

// Migrations returns the migrations that create cluvarc_sessions, cluvarc_tokens and cluvarc_auth_attempts for the dialect.
func Migrations(d *database.Dialect) migration.Source {
	return migration.Source{Module: ModuleID, FS: migrations, Dir: "migrations/" + d.Name()}
}

// Errors that become 401 and 403 responses.
// They are shared values: do not change their fields.
// For another message, wrap one, as in &web.Error{Status: http.StatusForbidden, Detail: "only owners may do this", Err: auth.ErrForbidden}; errors.Is still matches it.
var (
	ErrUnauthenticated = web.NewError(http.StatusUnauthorized, "authentication required")
	ErrForbidden       = web.NewError(http.StatusForbidden, "permission denied")
)

// User is the authenticated caller.
type User struct {
	// ID is the application's user ID.
	ID string
	// TokenID is the API token that authenticated the request, or 0 for a session.
	TokenID int64
	// Roles are the roles given to Sessions.Login or Tokens.Issue, such as "admin".
	// They are kept with the session or token, so no request has to look them up; SetRoles changes them.
	Roles []string
}

// HasRole reports whether u has role.
func (u User) HasRole(role string) bool { return slices.Contains(u.Roles, role) }

type userKey struct{}

// WithUser returns a context whose authenticated user is u.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserFrom returns the authenticated user, if there is one.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
	return u, ok
}

// Required rejects requests without an authenticated user with 401.
func Required(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if _, ok := UserFrom(r.Context()); !ok {
			// RFC 9110 requires a challenge with every 401.
			w.Header().Set("WWW-Authenticate", "Bearer")
			return ErrUnauthenticated
		}
		return next(w, r)
	}
}

// LoginRedirect is Required for pages: a request without an authenticated user is redirected with 303 to loginPath, a path on this site such as "/login".
// For GET and HEAD the redirect adds the page as the next query parameter, so the sign-in handler can return there with ReturnTo; other methods, such as a form posted after the session ended, go to loginPath alone.
// It panics if loginPath is not a path on this site.
func LoginRedirect(loginPath string) web.Middleware {
	if !localPath(loginPath) {
		panic(fmt.Sprintf("auth: LoginRedirect needs a path on this site, such as /login, got %q", loginPath))
	}
	sep := "?"
	if strings.Contains(loginPath, "?") {
		sep = "&"
	}
	return func(next web.Handler) web.Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if _, ok := UserFrom(r.Context()); ok {
				return next(w, r)
			}
			target := loginPath
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				target += sep + "next=" + url.QueryEscape(r.URL.RequestURI())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return nil
		}
	}
}

// ReturnTo returns the page that LoginRedirect sent the user from, which its next query parameter holds, or fallback when there is none or it is not a path on this site.
// Redirect there after Login. A form without an action attribute posts to its page's URL, query included, so the sign-in form keeps the parameter.
func ReturnTo(r *http.Request, fallback string) string {
	if next := r.URL.Query().Get("next"); localPath(next) {
		return next
	}
	return fallback
}

// localPath reports whether s is a path on this site, which a redirect cannot turn into another site.
// Browsers read a backslash as a slash and drop tabs and newlines, so "/\evil.example" and "/\t/evil.example" would lead elsewhere.
func localPath(s string) bool {
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") &&
		!strings.ContainsFunc(s, func(c rune) bool { return c == '\\' || c < ' ' || c == 0x7f })
}

// errTokenNotAllowed rejects API tokens where SessionRequired asks for a session.
var errTokenNotAllowed = web.NewError(http.StatusForbidden, "an API token cannot be used for this action")

// SessionRequired is Required for actions a leaked API token must not be able to do, such as managing tokens or deleting the account.
// It rejects requests without a user with 401, and requests authenticated with an API token with 403.
func SessionRequired(next web.Handler) web.Handler {
	return Required(func(w http.ResponseWriter, r *http.Request) error {
		if u, _ := UserFrom(r.Context()); u.TokenID != 0 {
			return errTokenNotAllowed
		}
		return next(w, r)
	})
}

// RequireRole is Required that also rejects users with none of roles, such as "admin", with 403.
// It panics without a role.
func RequireRole(roles ...string) web.Middleware {
	if len(roles) == 0 {
		panic("auth: RequireRole needs a role")
	}
	return func(next web.Handler) web.Handler {
		return Required(func(w http.ResponseWriter, r *http.Request) error {
			if u, _ := UserFrom(r.Context()); !slices.ContainsFunc(roles, u.HasRole) {
				return ErrForbidden
			}
			return next(w, r)
		})
	}
}

// Authorize runs policy for the authenticated user and r.
// It returns ErrUnauthenticated without a user; policy returns ErrForbidden to deny, and other errors pass through.
func Authorize[R any](ctx context.Context, policy func(context.Context, User, R) error, r R) error {
	u, ok := UserFrom(ctx)
	if !ok {
		return ErrUnauthenticated
	}
	return policy(ctx, u, r)
}

// RevokeUser deletes every session and API token of the user; with the ctx of the transaction that deletes the user or changes the password, it takes part in it.
func RevokeUser(ctx context.Context, q database.Executor, userID string) error {
	if _, err := sessionRows.Query(q).Where("user_id", userID).Delete(ctx); err != nil {
		return fmt.Errorf("auth: revoke sessions: %w", err)
	}
	if _, err := tokenRows.Query(q).Where("user_id", userID).Delete(ctx); err != nil {
		return fmt.Errorf("auth: revoke tokens: %w", err)
	}
	return nil
}

// SetRoles replaces the roles of every session and API token of the user.
// Call it with the ctx of the transaction that changes the user's roles; otherwise they keep the old roles until they end.
func SetRoles(ctx context.Context, q database.Executor, userID string, roles ...string) error {
	joined, err := joinRoles(roles)
	if err != nil {
		return err
	}
	set := map[string]any{"roles": joined}
	if _, err := sessionRows.Query(q).Where("user_id", userID).Update(ctx, set); err != nil {
		return fmt.Errorf("auth: set roles of sessions: %w", err)
	}
	if _, err := tokenRows.Query(q).Where("user_id", userID).Update(ctx, set); err != nil {
		return fmt.Errorf("auth: set roles of tokens: %w", err)
	}
	return nil
}

// maxRoles matches the roles column.
const maxRoles = 1024

// joinRoles checks roles and joins them with spaces for the roles column, which strings.Fields splits again.
func joinRoles(roles []string) (string, error) {
	for _, r := range roles {
		if r == "" || strings.ContainsFunc(r, unicode.IsSpace) {
			return "", fmt.Errorf("auth: invalid role %q: a role must not be empty or contain spaces", r)
		}
	}
	joined := strings.Join(roles, " ")
	if len(joined) > maxRoles {
		return "", fmt.Errorf("auth: roles take %d bytes, more than %d", len(joined), maxRoles)
	}
	return joined, nil
}

// digest is how session IDs and tokens are stored, so a leaked table cannot be used to sign in.
func digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
