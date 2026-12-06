package order

import "context"

// UserReader is the user lookup that order needs; bootstrap passes in the implementation.
// Called with a ctx that carries a transaction, the lookup takes part in it.
type UserReader interface {
	Exists(ctx context.Context, id int64) (bool, error)
}
