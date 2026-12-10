package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/web"
)

// maxTokenName matches the name column.
const maxTokenName = 100

type tokenRow struct {
	ID         int64  `db:"id,pk"`
	UserID     string `db:"user_id"`
	Name       string `db:"name"`
	Roles      string `db:"roles"`
	Hash       string `db:"hash"`
	CreatedAt  int64  `db:"created_at"`
	LastUsedAt int64  `db:"last_used_at"`
	ExpiresAt  int64  `db:"expires_at"`
}

var tokenRows = database.MustTable[tokenRow]("cluvarc_tokens")

// Token describes an API token; its plaintext is returned only by Issue and never stored.
type Token struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	// ExpiresAt is zero for a token that does not expire.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

func (r tokenRow) token() Token {
	return Token{ID: r.ID, Name: r.Name, CreatedAt: fromMilli(r.CreatedAt), LastUsedAt: fromMilli(r.LastUsedAt), ExpiresAt: fromMilli(r.ExpiresAt)}
}

func fromMilli(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// Tokens authenticates API clients that send "Authorization: Bearer <token>".
type Tokens struct {
	db *database.DB
}

// NewTokens creates the API token manager.
func NewTokens(db *database.DB) *Tokens {
	if db == nil {
		panic("auth: NewTokens requires a database")
	}
	return &Tokens{db: db}
}

// Issue creates a token for userID that carries roles and expires after ttl, or never when ttl is 0, and returns it with its plaintext.
// Show the plaintext to the user once; it cannot be recovered.
func (t *Tokens) Issue(ctx context.Context, userID, name string, ttl time.Duration, roles ...string) (Token, string, error) {
	switch {
	case userID == "":
		return Token{}, "", errors.New("auth: Issue with an empty user ID")
	case name == "" || utf8.RuneCountInString(name) > maxTokenName:
		return Token{}, "", fmt.Errorf("auth: token name must have 1 to %d characters", maxTokenName)
	case ttl < 0:
		return Token{}, "", fmt.Errorf("auth: token lifetime %s must not be negative", ttl)
	}
	joined, err := joinRoles(roles)
	if err != nil {
		return Token{}, "", err
	}
	plain := rand.Text()
	now := time.Now()
	row := tokenRow{UserID: userID, Name: name, Roles: joined, Hash: digest(plain), CreatedAt: now.UnixMilli()}
	if ttl > 0 {
		row.ExpiresAt = now.Add(ttl).UnixMilli()
	}
	if err := tokenRows.Insert(ctx, t.db, &row); err != nil {
		return Token{}, "", fmt.Errorf("auth: issue token: %w", err)
	}
	return row.token(), plain, nil
}

// List returns the user's tokens, newest first.
func (t *Tokens) List(ctx context.Context, userID string) ([]Token, error) {
	rows, err := tokenRows.Query(t.db).Where("user_id", userID).OrderBy("id", database.Desc).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: list tokens: %w", err)
	}
	tokens := make([]Token, len(rows))
	for i, r := range rows {
		tokens[i] = r.token()
	}
	return tokens, nil
}

// Revoke deletes the user's token; the error wraps sql.ErrNoRows when the user has no such token.
func (t *Tokens) Revoke(ctx context.Context, userID string, id int64) error {
	n, err := tokenRows.Query(t.db).Where("id", id).Where("user_id", userID).Delete(ctx)
	if err != nil {
		return fmt.Errorf("auth: revoke token: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("auth: revoke token %d: %w", id, sql.ErrNoRows)
	}
	return nil
}

// Prune deletes expired tokens; schedule it, such as daily.
func (t *Tokens) Prune(ctx context.Context) error {
	q := tokenRows.Query(t.db).WhereOp("expires_at", database.Gt, 0).WhereOp("expires_at", database.Le, time.Now().UnixMilli())
	if _, err := q.Delete(ctx); err != nil {
		return fmt.Errorf("auth: prune tokens: %w", err)
	}
	return nil
}

// Middleware identifies the user from a bearer token.
// A bearer token that is missing, unknown or expired gets 401 instead of falling back to a session.
// Other Authorization schemes, such as Basic from a proxy in front of a staging site, are ignored.
func (t *Tokens) Middleware(next web.Handler) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		scheme, plain, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			return next(w, r)
		}
		if plain == "" {
			return invalidToken(w)
		}
		row, ok, err := t.load(r.Context(), plain)
		if err != nil {
			return err
		}
		if !ok {
			return invalidToken(w)
		}
		return next(w, r.WithContext(WithUser(r.Context(), User{ID: row.UserID, TokenID: row.ID, Roles: strings.Fields(row.Roles)})))
	}
}

func invalidToken(w http.ResponseWriter) error {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	return ErrUnauthenticated
}

// load returns the live token for a plaintext and records its use.
func (t *Tokens) load(ctx context.Context, plain string) (tokenRow, bool, error) {
	row, err := tokenRows.Query(t.db).Where("hash", digest(plain)).First(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, fmt.Errorf("auth: load token: %w", err)
	}
	now := time.Now().UnixMilli()
	if row.ExpiresAt != 0 && now >= row.ExpiresAt {
		return row, false, nil
	}
	if now-row.LastUsedAt >= touchInterval.Milliseconds() {
		if _, err := tokenRows.Query(t.db).Where("id", row.ID).Update(ctx, map[string]any{"last_used_at": now}); err != nil {
			return row, false, fmt.Errorf("auth: touch token: %w", err)
		}
	}
	return row, true, nil
}
