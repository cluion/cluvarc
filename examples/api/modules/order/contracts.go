package order

import (
	"context"

	"go.cluion.com/cluvarc/database"
)

// UserReader is the user lookup that order needs; bootstrap passes in the implementation.
// It takes an executor so the lookup can join the caller's transaction.
type UserReader interface {
	Exists(ctx context.Context, q database.Executor, id int64) (bool, error)
}
