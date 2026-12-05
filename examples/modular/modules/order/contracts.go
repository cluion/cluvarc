package order

import "context"

// UserReader is the user lookup that order needs; bootstrap passes in the implementation.
type UserReader interface {
	Exists(ctx context.Context, id int64) (bool, error)
}
